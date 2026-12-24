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
// there or had no pod to go to. Each look is a note of its own in the CI's
// report, which has no room for it among the test's messages.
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
		since := last
		note := lookAtAddress(address, wl)
		text := fmt.Sprintf("%s has not answered since %s\n%s", address, since.UTC().Format(time.TimeOnly), note)
		if os.Getenv("GITHUB_ACTIONS") == "" {
			fmt.Println(text)
			continue
		}
		fmt.Printf("\n::notice title=silence::%s\n", strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(text[:min(len(text), 3900)]))
	}
}

// lookAtAddress gathers what decides about an address's traffic, all at once.
func lookAtAddress(address string, wl func(...string) (string, error)) string {
	looks := []struct {
		what string
		keep string // Only lines with this, if set.
		args []string
	}{
		{"nodes: name, settled, leaving, Ready, since", "", []string{"get", "nodes", "--no-headers", "-o", `custom-columns=` +
			`N:.metadata.name,S:.metadata.labels.node\.cluster\.x-k8s\.io/kurnik-settled,L:.metadata.labels.node\.cluster\.x-k8s\.io/kurnik-leaving,` +
			`R:.status.conditions[?(@.type=="Ready")].status,T:.status.conditions[?(@.type=="Ready")].lastTransitionTime`}},
		{"pods", "", []string{"get", "pods", "--no-headers", "-o",
			"custom-columns=N:.metadata.name,P:.status.phase,R:.status.conditions[?(@.type==\"Ready\")].status,IP:.status.podIP,NODE:.spec.nodeName"}},
		{"announced by", "", []string{"get", "servicel2statuses", "-A", "--no-headers", "-o",
			"custom-columns=S:.status.serviceName,N:.status.node"}},
	}
	agents, _ := wl("-n", "kube-system", "get", "pods", "-l", "k8s-app=cilium", "--request-timeout=5s",
		"-o", `jsonpath={range .items[*]}{.metadata.name} {.spec.nodeName}{"\n"}{end}`)
	for line := range strings.Lines(agents) {
		pod, node, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		for _, l := range []struct{ what, keep, cmd string }{
			{"knows the nodes", "/", "cilium-dbg node list"},
			{"sends the address to", address, "cilium-dbg service list"},
			{"dropped so far", "rop", "cilium-dbg bpf metrics list"},
		} {
			looks = append(looks, struct {
				what, keep string
				args       []string
			}{node + " " + l.what, l.keep, append([]string{"-n", "kube-system", "exec", pod, "-c", "cilium-agent", "--"}, strings.Fields(l.cmd)...)})
		}
	}
	notes := make([]string, len(looks)+1)
	var wg sync.WaitGroup
	run := func(i int, what, keep string, look func(context.Context) (string, error)) {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out, err := look(ctx)
			notes[i] = "== " + what + "\n"
			for line := range strings.Lines(out + errText(err)) {
				if strings.Contains(line, keep) {
					notes[i] += strings.Join(strings.Fields(line), " ") + "\n"
				}
			}
		})
	}
	for i, l := range looks {
		run(i, l.what, l.keep, func(context.Context) (string, error) {
			return wl(append([]string{"--request-timeout=8s"}, l.args...)...)
		})
	}
	// The router of the tenant's network is Proxmox, in CI a container here.
	run(len(looks), "the router's neighbour", "", func(ctx context.Context) (string, error) {
		out, err := exec.CommandContext(ctx, "sudo", "docker", "exec", "pve", "ip", "neigh", "show", address).CombinedOutput()
		return string(out), err
	})
	wg.Wait()
	return strings.Join(notes, "")
}
