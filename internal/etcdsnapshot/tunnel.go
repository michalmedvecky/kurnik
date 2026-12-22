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
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/moby/spdystream/spdy"
	corev1 "k8s.io/api/core/v1"
)

// A port-forward speaks SPDY 3.1 with two streams: one for the data and one
// on which the kubelet says what went wrong. The usual library is not used to
// read what the server sends: it queues whole frames of up to 16 MiB, unpacks
// compressed headers, and panics when an answer to a ping comes twice, which
// would end the operator. Here nothing is kept but a few bytes, and the frames
// are read by whoever reads the tunnel, so there is no goroutine either.

const (
	etcdPort = "2379"

	// The streams opened here. A client's streams have odd numbers.
	problems = 1
	data     = 3

	// Types of control frames; a frame's first bit tells them from data.
	synReply  = 2
	rstStream = 3
	ping      = 6
	control   = 1 << 31
	version   = 3 << 16
	lastFrame = 1 << 24 // the flag FIN

	// maxSaid is how much is kept of what the port-forward says went wrong.
	maxSaid = 200
	// maxFrame is the most that Write puts into one frame.
	maxFrame = 32 << 10
)

// tunnel is a connection to etcd's port in a pod, through a port-forward that
// has a connection to the API server of its own. As with any connection, one
// goroutine may read it while another one writes.
type tunnel struct {
	raw  io.ReadWriteCloser
	r    *bufio.Reader
	stop func() bool

	// left is what remains to be read of a frame of the data stream.
	left int
	// ended is what Read returns once the data stream has ended.
	ended   error
	replied map[uint32]bool

	writing sync.Mutex

	saying sync.Mutex // for text
	text   []byte
}

// openTunnel opens the streams as kubectl port-forward does. The tunnel ends
// with ctx.
func openTunnel(ctx context.Context, raw io.ReadWriteCloser) (*tunnel, error) {
	t := &tunnel{raw: raw, r: bufio.NewReader(raw), replied: map[uint32]bool{},
		stop: context.AfterFunc(ctx, func() { _ = raw.Close() })}
	watch := time.AfterFunc(answerIn, func() { _ = raw.Close() })
	defer watch.Stop()
	if err := t.open(); err != nil {
		_ = t.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("the API server does not open the port-forward: %w", err)
	}
	return t, nil
}

func (t *tunnel) open() error {
	// The library writes the headers, which are compressed with a dictionary.
	framer, err := spdy.NewFramer(t.raw, strings.NewReader(""))
	if err != nil {
		return err
	}
	for _, s := range []struct {
		id   uint32
		kind string
	}{{problems, corev1.StreamTypeError}, {data, corev1.StreamTypeData}} {
		h := http.Header{}
		h.Set(corev1.StreamType, s.kind)
		h.Set(corev1.PortHeader, etcdPort)
		h.Set(corev1.PortForwardRequestIDHeader, "0")
		if err := framer.WriteFrame(&spdy.SynStreamFrame{StreamId: spdy.StreamId(s.id), Headers: h}); err != nil {
			return err
		}
		for !t.replied[s.id] {
			if err := t.next(); err != nil {
				return err
			}
			if t.left > 0 || t.ended != nil {
				return errors.New("it ended the stream at once")
			}
		}
		if s.id == problems { // nothing is written to it
			if err := t.send(problems, lastFrame, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// next reads one frame, but of a data frame of the data stream only the head.
func (t *tunnel) next() error {
	var head [8]byte
	if _, err := io.ReadFull(t.r, head[:]); err != nil {
		return err
	}
	first, second := binary.BigEndian.Uint32(head[:4]), binary.BigEndian.Uint32(head[4:])
	size, last := int(second&0xffffff), second&lastFrame != 0
	if first&control == 0 {
		return t.nextData(first, size, last)
	}
	// Each of the frames that matter begins with a number of four bytes.
	var number uint32
	if size >= 4 {
		var b [4]byte
		if _, err := io.ReadFull(t.r, b[:]); err != nil {
			return err
		}
		number, size = binary.BigEndian.Uint32(b[:]), size-4
	}
	if _, err := io.CopyN(io.Discard, t.r, int64(size)); err != nil {
		return err
	}
	switch first & 0xffff {
	case synReply:
		if number == problems || number == data {
			t.replied[number] = true
		}
	case rstStream:
		if number == data {
			t.ended = errors.New("the port-forward was broken off")
		}
	case ping:
		if number%2 == 0 { // the server's own, which wants an answer
			return t.write(binary.BigEndian.AppendUint32(frameHead(control|version|ping, 4), number))
		}
	}
	return nil
}

func (t *tunnel) nextData(stream uint32, size int, last bool) error {
	if stream == data {
		t.left = size
		if last && t.ended == nil {
			t.ended = io.EOF
		}
		return nil
	}
	if stream == problems {
		t.saying.Lock()
		b := make([]byte, min(size, maxSaid-len(t.text)))
		t.saying.Unlock()
		if _, err := io.ReadFull(t.r, b); err != nil {
			return err
		}
		t.saying.Lock()
		t.text = append(t.text, b...)
		t.saying.Unlock()
		size -= len(b)
	}
	_, err := io.CopyN(io.Discard, t.r, int64(size))
	return err
}

func (t *tunnel) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for t.left == 0 {
		if t.ended != nil {
			return 0, t.ended
		}
		if err := t.next(); err != nil {
			return 0, err
		}
	}
	n, err := t.r.Read(p[:min(len(p), t.left)])
	t.left -= n
	return n, err
}

func (t *tunnel) Write(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		piece := p[n:min(len(p), n+maxFrame)]
		if err := t.send(data, 0, piece); err != nil {
			return n, err
		}
		n += len(piece)
	}
	return n, nil
}

// send writes a data frame.
func (t *tunnel) send(stream, flags uint32, b []byte) error {
	return t.write(append(frameHead(stream, flags|uint32(len(b))), b...))
}

func frameHead(first, second uint32) []byte {
	return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, first), second)
}

func (t *tunnel) write(b []byte) error {
	t.writing.Lock()
	defer t.writing.Unlock()
	_, err := t.raw.Write(b)
	return err
}

// said is what the port-forward says went wrong, or "".
func (t *tunnel) said() string {
	t.saying.Lock()
	defer t.saying.Unlock()
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) && r != unicode.ReplacementChar {
			return r
		}
		return -1
	}, string(t.text))
}

func (t *tunnel) Close() error {
	t.stop()
	return t.raw.Close()
}

// The rest of a net.Conn, which nothing here needs: whoever waits for a tunnel
// ends with its context instead of a deadline.

func (*tunnel) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (*tunnel) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (*tunnel) SetDeadline(time.Time) error      { return nil }
func (*tunnel) SetReadDeadline(time.Time) error  { return nil }
func (*tunnel) SetWriteDeadline(time.Time) error { return nil }
