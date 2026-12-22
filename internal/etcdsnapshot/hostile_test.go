/*
Copyright 2026 The kurnik authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package etcdsnapshot

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/streaming/pkg/httpstream"
)

// peakHeap runs f and returns by how much the heap grew at most, in MiB.
func peakHeap(f func()) int64 {
	stop, out := make(chan struct{}), make(chan uint64)
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	go func() {
		var most uint64
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			most = max(most, m.HeapAlloc)
			select {
			case <-stop:
				out <- most
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	f()
	close(stop)
	return (int64(<-out) - int64(before.HeapAlloc)) >> 20
}

// The API server is the tenant's. Whatever it sends, the operator neither
// runs out of memory nor hangs, and says little of it.
func TestHostileAPIServer(t *testing.T) {
	ca, _, _ := newCA(t, t.TempDir())
	defer func() {
		// Nothing goes on after Take has returned.
		time.Sleep(200 * time.Millisecond)
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		if strings.Contains(string(stacks), "openTunnel") || strings.Contains(string(stacks), "etcdsnapshot.(*tunnel)") {
			t.Errorf("left running:\n%s", stacks)
		}
	}()
	const much = 400 // MiB that a server tries to send
	mib := make([]byte, 1<<20)
	flood := func(w io.Writer) {
		for range much {
			if _, err := w.Write(mib); err != nil {
				return
			}
		}
	}
	forwards := func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/portforward") }
	// frames answers the port-forward and then sends whatever it wants.
	frames := func(send func(w io.Writer)) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if !forwards(r) {
				return false
			}
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return true
			}
			defer func() { _ = conn.Close() }()
			_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: SPDY/3.1\r\n\r\n")
			go func() { _, _ = io.Copy(io.Discard, buf.Reader) }()
			send(buf)
			_ = buf.Flush()
			return true
		}
	}
	head := func(first, second uint32) []byte {
		return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, first), second)
	}
	// opened answers both streams, with headers that nobody reads.
	opened := slices.Concat(head(0x80030002, 4), []byte{0, 0, 0, 1}, head(0x80030002, 6), []byte{0, 0, 0, 3, 9, 9})
	for name, serve := range map[string]func(http.ResponseWriter, *http.Request) bool{
		"a list without end": func(w http.ResponseWriter, r *http.Request) bool { flood(w); return true },
		"a packed list": func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			flood(z)
			_ = z.Close()
			return true
		},
		"a list of many empty pods": func(w http.ResponseWriter, _ *http.Request) bool {
			_, _ = io.WriteString(w, `{"items":[{}`+strings.Repeat(",{}", (maxPodList-20)/3)+`]}`)
			return true
		},
		"a long refusal": func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(http.StatusForbidden)
			flood(w)
			return true
		},
		"long headers": func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("X-Much", strings.Repeat("a", 50<<20))
			return true
		},
		"a refused port-forward": func(w http.ResponseWriter, r *http.Request) bool {
			if forwards(r) {
				w.WriteHeader(http.StatusForbidden)
				flood(w)
			}
			return forwards(r)
		},
		"an error without end": func(w http.ResponseWriter, r *http.Request) bool {
			if forwards(r) {
				upgrade(w, r, func(kind string, s httpstream.Stream) {
					if kind == corev1.StreamTypeError {
						for range much * 32 {
							if _, err := s.Write(mib[:32<<10]); err != nil {
								return
							}
						}
						_ = s.Reset()
					}
				})
			}
			return forwards(r)
		},
		"large frames": frames(func(w io.Writer) { _, _ = w.Write(head(1, 16<<20-1)); flood(w) }),
		"frames of no stream": frames(func(w io.Writer) {
			for range 100 {
				_, _ = w.Write(head(5, 1<<20))
				_, _ = w.Write(mib)
			}
		}),
		// These once made the library panic, or read a frame where there is none.
		"answers to a ping, again and again": frames(func(w io.Writer) {
			_, _ = w.Write(opened)
			for i := range 100_000 {
				_, _ = w.Write(append(head(0x80030006, 4), 0, 0, 0, byte(i%8)))
			}
		}),
		"a frame hidden in a ping": frames(func(w io.Writer) {
			_, _ = w.Write(opened)
			for range 100 {
				_, _ = w.Write(append(append(head(0x80030006, 12), 0, 0, 0, 1), head(3, 16<<20-1)...))
			}
			flood(w)
		}),
		"frames too short": frames(func(w io.Writer) {
			for kind := range uint32(20) {
				_, _ = w.Write(head(0x80030000|kind, 3))
				_, _ = w.Write(mib[:3])
			}
			_, _ = w.Write(opened)
			for kind := range uint32(20) {
				_, _ = w.Write(head(0x80030000|kind, 0))
			}
		}),
		"data without end": frames(func(w io.Writer) {
			_, _ = w.Write(opened)
			for range much / 10 {
				_, _ = w.Write(head(3, 10<<20))
				for range 10 {
					_, _ = w.Write(mib)
				}
			}
		}),
		"streams of its own": frames(func(w io.Writer) {
			for range 1000 {
				_, _ = w.Write(head(0x80030001, 100))
				_, _ = w.Write(mib[:100])
			}
		}),
	} {
		t.Run(name, func(t *testing.T) {
			cluster := workloadCluster(t, "", serve)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			var err error
			// The server of the test is in the same heap, hence the room.
			if grew := peakHeap(func() { _, err = Take(ctx, cluster, ca, 1<<30, io.Discard) }); grew > 100 {
				t.Errorf("the heap grew by %d MiB", grew)
			}
			if err == nil || len(err.Error()) > 1000 {
				t.Errorf("error %.1200v", err)
			}
		})
	}
}

// A redirect would make the operator ask a service that only it can reach.
func TestRedirectsAreNotFollowed(t *testing.T) {
	ca, _, _ := newCA(t, t.TempDir())
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the internal service was asked: %s %s", r.Method, r.URL)
		_, _ = io.WriteString(w, "internal")
	}))
	defer internal.Close()
	for _, only := range []string{"/pods", "/portforward"} {
		for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
			cluster := workloadCluster(t, "", func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.HasSuffix(r.URL.Path, only) {
					return false
				}
				http.Redirect(w, r, internal.URL+"/shutdown", code)
				return true
			})
			if _, err := Take(t.Context(), cluster, ca, 1<<20, io.Discard); err == nil || !strings.Contains(err.Error(), fmt.Sprint(code)) {
				t.Errorf("%s, status %d: %v", only, code, err)
			}
		}
	}
}

// What the port-forward says went wrong helps the cluster's owner. A little of
// it is enough.
func TestPortForwardSaysWhy(t *testing.T) {
	ca, _, _ := newCA(t, t.TempDir())
	_, err := Take(t.Context(), workloadCluster(t, freeAddress(t), nil), ca, 1<<20, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cannot reach etcd") || len(err.Error()) > 1000 {
		t.Errorf("%v", err)
	}
}

// A server that takes the request and never answers must not hold the
// operator, nor keep the connection.
func TestTakeEndsWithContext(t *testing.T) {
	ca, _, _ := newCA(t, t.TempDir())
	for name, silent := range map[string]func(w http.ResponseWriter, r *http.Request){
		"before the upgrade": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"after the upgrade": func(w http.ResponseWriter, _ *http.Request) {
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: SPDY/3.1\r\n\r\n")
			_ = buf.Flush()
			untilClosed(conn, buf.Reader)
		},
		"after the streams are open": func(w http.ResponseWriter, r *http.Request) { upgrade(w, r, func(string, httpstream.Stream) {}) },
	} {
		t.Run(name, func(t *testing.T) {
			asked, left := make(chan struct{}, 1), make(chan struct{}, 1)
			cluster := workloadCluster(t, "", func(w http.ResponseWriter, r *http.Request) bool {
				if !strings.HasSuffix(r.URL.Path, "/portforward") {
					return false
				}
				asked <- struct{}{}
				silent(w, r)
				left <- struct{}{}
				return true
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{}, 1)
			go func() {
				if _, err := Take(ctx, cluster, ca, 1<<20, io.Discard); err == nil {
					t.Error("no error")
				}
				done <- struct{}{}
			}()
			wait := func(what string, c <-chan struct{}) {
				t.Helper()
				select {
				case <-c:
				case <-time.After(5 * time.Second):
					t.Fatal(what)
				}
			}
			wait("no port-forward was asked for", asked)
			time.Sleep(300 * time.Millisecond)
			cancel()
			wait("still waiting after the context ended", done)
			wait("the connection was left open", left)
		})
	}
}

func untilClosed(conn net.Conn, r *bufio.Reader) {
	_, _ = io.Copy(io.Discard, r)
	_ = conn.Close()
}
