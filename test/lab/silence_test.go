//go:build lab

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

package lab

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// explainSilences looks into the cluster whenever address has not answered for
// 3 seconds, until stop is closed. Afterwards the state is gone, and only a
// silence itself shows whether the traffic went to the wrong node, was dropped
// there or had no pod to go to.
func explainSilences(address string, wl func(...string) (string, error), stop <-chan struct{}) {
	client, last, looked := newConnections(), time.Now(), false
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		if resp, err := client.Get("http://" + address); err == nil {
			_ = resp.Body.Close()
			last, looked = time.Now(), false
			continue
		}
		if looked || time.Since(last) < 3*time.Second {
			continue
		}
		looked = true
		note("silence", fmt.Sprintf("%s has not answered since %s\n%s",
			address, last.UTC().Format(time.TimeOnly), lookAtAddress(address, wl)))
		// Spike: whole answers go to the job's log, now and 10 s later.
		for range 2 {
			fmt.Printf("\nSPIKE %s %s\n%s\n", time.Now().UTC().Format(time.TimeOnly), address, lookAtAddress(address, wl))
			time.Sleep(10 * time.Second)
		}
	}
}

// note prints a text that the CI's report shows whole, as a note of its own.
// Of the tests' messages it shows only the beginnings of some lines.
func note(title, text string) {
	if os.Getenv("GITHUB_ACTIONS") == "" {
		fmt.Printf("%s: %s\n", title, text)
		return
	}
	text = head(text, 3900) // GitHub shows about 4 KB.
	fmt.Printf("\n::notice title=%s::%s\n", title, strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(text))
}

// look is one question about an address, and what of the answer matters.
type look struct {
	what string
	keep func(output string) string
	args []string
}

// lookAtAddress gathers what decides about an address's traffic, all at once.
func lookAtAddress(address string, wl func(...string) (string, error)) string {
	looks := []look{
		{"nodes: name, settled, leaving, Ready, since", all, []string{"get", "nodes", "--no-headers", "-o", `custom-columns=` +
			`N:.metadata.name,S:.metadata.labels.node\.cluster\.x-k8s\.io/kurnik-settled,` +
			`L:.metadata.labels.node\.cluster\.x-k8s\.io/kurnik-leaving,` +
			`R:.status.conditions[?(@.type=="Ready")].status,T:.status.conditions[?(@.type=="Ready")].lastTransitionTime`}},
		{"announced by", all, []string{"get", "servicel2statuses", "-A", "--no-headers", "-o",
			"custom-columns=S:.status.serviceName,N:.status.node"}},
		{"pods", all, []string{"get", "pods", "--no-headers", "-o", `custom-columns=N:.metadata.name,P:.status.phase,` +
			`R:.status.conditions[?(@.type=="Ready")].status,IP:.status.podIP,NODE:.spec.nodeName`}},
	}
	agents, _ := wl("-n", "kube-system", "get", "pods", "-l", "k8s-app=cilium", "--request-timeout=5s",
		"-o", `jsonpath={range .items[*]}{.metadata.name} {.spec.nodeName}{"\n"}{end}`)
	var last []look
	for line := range strings.Lines(agents) {
		pod, node, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		agent := []string{"-n", "kube-system", "exec", pod, "-c", "cilium-agent", "--", "timeout", "8", "cilium-dbg"}
		looks = append(looks,
			look{node + " sends it to", func(out string) string { return serviceOf(out, address) }, append(agent[:10:10], "service", "list")},
			look{node + " dropped so far", drops, append(agent[:10:10], "bpf", "metrics", "list")})
		last = append(last, look{node + " ipcache", func(o string) string {
			var k strings.Builder
			for l := range strings.Lines(o) {
				if strings.Contains(l, "10.244.") || strings.Contains(l, "198.51.100.") {
					k.WriteString(l)
				}
			}
			return k.String()
		}, append(agent[:10:10], "bpf", "ipcache", "list")},
			look{node + " status", all, append(agent[:10:10], "status", "--verbose")},
			look{node + " service map", func(o string) string { return o }, append(agent[:10:10], "bpf", "lb", "list")},
			look{node + " conntrack", func(o string) string {
				var k strings.Builder
				for l := range strings.Lines(o) {
					if strings.Contains(l, address) {
						k.WriteString(l)
					}
				}
				return k.String()
			}, append(agent[:10:10], "bpf", "ct", "list", "global")})
		last = append(last, look{node + " knows the nodes", all, append(agent[:10:10], "node", "list")})
	}
	looks = append(looks, last...)

	notes := make([]string, len(looks)+1)
	var wg sync.WaitGroup
	// The router of the tenant's network is Proxmox, in CI a container here.
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "sudo", "-n", "docker", "exec", "pve", "ip", "neigh", "show", address).CombinedOutput()
		notes[0] = section("the router's neighbour", all, string(out), err)
	})
	for i, l := range looks {
		wg.Go(func() {
			out, err := wl(append([]string{"--request-timeout=8s"}, l.args...)...)
			notes[i+1] = section(l.what, l.keep, out, err)
		})
	}
	wg.Wait()
	return strings.Join(notes, "")
}

// section is an answer under its heading; an error is shown whole, so that a
// failed question does not look like an empty answer.
func section(what string, keep func(string) string, out string, err error) string {
	if err == nil {
		out = keep(out)
	} else {
		out = head(out, 300) + "\n" + err.Error()
	}
	text := "== " + what + "\n"
	for line := range strings.Lines(out) {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			text += line + "\n"
		}
	}
	return text
}

func all(out string) string { return out }

// serviceOf keeps an address's entry of "cilium-dbg service list": its line,
// and those after it with the other backends, which begin with no number.
func serviceOf(out, address string) string {
	var kept strings.Builder
	in := false
	for line := range strings.Lines(out) {
		if line[0] >= '0' && line[0] <= '9' {
			in = strings.Contains(line, address+":")
		}
		if in {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

// drops keeps the reasons for dropped packets of "cilium-dbg bpf metrics
// list", which also counts what went through.
func drops(out string) string {
	var kept strings.Builder
	for line := range strings.Lines(out) {
		if !strings.HasPrefix(line, "Success") && !strings.HasPrefix(line, "Interface") && !strings.HasPrefix(line, "REASON") {
			kept.WriteString(line)
		}
	}
	return kept.String()
}
