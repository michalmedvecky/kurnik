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
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	// Two releases made from the newest one for this test: the first has a
	// chart that does not exist, the second is its fix.
	moveBroken = "standard-v0.98.0"
	moveFixed  = "standard-v0.99.0"
	moveName   = "mover"
)

// moveWorkers is how many workers the cluster has: two, between which addresses
// go to and fro, unless the control plane takes the room.
func moveWorkers(t *testing.T) int {
	if controlPlanes(t) > 1 {
		return 1
	}
	return 2
}

// moveStart is the release the cluster starts on, and its file: the oldest the
// newest one takes, or the first one that does for Flatcar nodes or for several
// control-plane nodes.
// Those before standard-v0.4.0 have no variable nodeOS.
func (l *lab) moveStart() (release, file string) {
	file = l.clusterFile(moveName, moveWorkers(l.t))
	release = "standard-v0.2.0"
	if nodeOS() == "flatcar" {
		release = "standard-v0.4.0"
	} else {
		if controlPlanes(l.t) > 1 {
			// The first with kubeadm timeouts that nodes on a slow machine
			// meet when they join (issue #108).
			release = "standard-v0.3.0"
		}
		file = strings.Replace(file, "    - {name: nodeOS, value: "+nodeOS()+"}\n", "", 1)
	}
	return release, strings.Replace(file, newestClass, release, 1)
}

// TestClassMove moves a running cluster to a newer class release (decision
// 0038), as its owner. The first release it is sent to has a broken chart:
// the nodes must stay as they are. It is then sent on to the fixed one. An
// application and the API are asked all the while, and the add-on provider and
// the operator are restarted on the way.
func TestClassMove(t *testing.T) {
	if os.Getenv("KURNIK_LAB_MOVE") != "1" {
		t.Skip("set KURNIK_LAB_MOVE=1; the test installs class releases of its own")
	}
	l := newLab(t)
	keep := os.Getenv("KURNIK_LAB_KEEP") != ""
	from, file := l.moveStart()
	for _, r := range []struct{ name, movesFrom, badChart string }{
		{moveBroken, from, "metrics-server"},
		{moveFixed, from + "," + moveBroken, ""},
	} {
		class, addons := l.testRelease(r.name, r.movesFrom, r.badChart)
		if !keep {
			t.Cleanup(func() {
				_, _ = l.kubectl(class, "-n", "kurnik-system", "delete", "--ignore-not-found", "-f", "-")
				_, _ = l.kubectl(addons, "-n", "kurnik-system", "delete", "--ignore-not-found", "-f", "-")
			})
		}
		// Where kurnik init puts them.
		l.must(addons, "-n", "kurnik-system", "apply", "-f", "-")
		l.must(class, "-n", "kurnik-system", "apply", "-f", "-")
	}
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 24, memoryGiB: 48, diskGiB: 400, clusters: 2}
  owners: ["group:%[5]s"]
  network:
    subnets:
    - cidr: %[3]s.0/24
      gateway: %[3]s.1
      addresses: [%[3]s.20-%[3]s.99]
      loadBalancerAddresses: [%[3]s.200-%[3]s.219]
    snat: true
  storage: [%[4]s]
`, l.tenant, l.environment, l.subnet, l.storage, l.owners), "apply", "-f", "-")
	if !keep {
		t.Cleanup(l.deleteTenant)
	}
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	l.must(file, "apply", "-f", "-")
	wl := l.workload(moveName)

	// A workload with a volume, and one with two replicas behind an address.
	work := filepath.Join(t.TempDir(), "work.yaml")
	if msg := writeFile(work, smokeYAML+"---\n"+rollYAML); msg != "" {
		t.Fatal(msg)
	}
	l.eventually("the API takes the workload", 25*time.Minute, func() string {
		if out, err := wl("apply", "-f", work); err != nil {
			return out
		}
		return ""
	})
	address := map[string]string{}
	for _, svc := range []string{"smoke", "roll"} {
		l.eventually("service "+svc+" answers", 25*time.Minute, func() string {
			a, _ := wl("get", "svc", svc, "-o", "jsonpath={.status.loadBalancer.ingress[0].ip}")
			if a == "" {
				return "no address"
			}
			address[svc] = a
			if out, err := wl("rollout", "status", "deploy/"+svc, "--timeout=5s"); err != nil {
				return out
			}
			_, err := httpGet("http://" + a)
			return errText(err)
		})
	}
	marker := ""
	l.eventually("add-ons and machines settled", 15*time.Minute, func() string {
		if m, all, err := l.machines(moveName); err != nil || !all || len(m) != controlPlanes(t)+moveWorkers(t) {
			return fmt.Sprintf("machines %v (%v)", m, err)
		}
		if out := l.chartsNotReady(from, 5); out != "" {
			return out
		}
		return l.notSettled()
	})
	oldMachines, _, err := l.machines(moveName)
	if err != nil {
		t.Fatal(err)
	}
	cilium := func() string {
		uid, _ := wl("-n", "kube-system", "get", "daemonset", "cilium", "-o", "jsonpath={.metadata.uid}")
		return uid
	}
	ciliumBefore := cilium()

	stop, app, api := make(chan struct{}), make(chan []silence), make(chan time.Duration)
	go func() { app <- silencesOf(newConnections(), "http://"+address["roll"], stop) }()
	announced := make(chan string)
	go func() { announced <- announcements(wl, stop) }()
	go explainSilences(address["roll"], wl, stop)
	endpoint := l.jsonpath("-n", l.ns, "get", "cluster", moveName, "-o", "jsonpath={.spec.controlPlaneEndpoint.host}")
	go func() { api <- longestAPISilence("https://"+endpoint+":6443/readyz", stop) }()

	// The tenant's status says which release the cluster is behind.
	l.eventually("the status names the newest release", time.Minute, func() string {
		if lag := l.classLag(); lag != from+" "+moveFixed {
			return "it says " + lag
		}
		return ""
	})

	// 1. A release that does not take the cluster refuses it.
	if out, err := l.moveTo("standard-v0.3.1"); err == nil || !refusesMove(out, "[ClassChange]") {
		t.Errorf("a move to a release that does not take it was not refused: %v %s", err, out)
	}

	// 2. To the broken release: the condition names the chart, no node goes.
	shown := l.startMove(moveBroken)
	l.eventually("the condition names the broken chart", 10*time.Minute, func() string {
		cond := l.moveCondition()
		if !strings.Contains(cond, "metrics-server") || !strings.HasPrefix(cond, "UpdatingAddons") {
			return "the condition: " + cond // which is empty at first
		}
		return ""
	})
	if out, err := l.moveTo(from); err == nil || !refusesMove(out, "cannot go back") {
		t.Errorf("a move back after the add-ons changed was not refused: %v %s\n%s", err, out, l.moveState())
	}
	// The provider puts its finalizers back on what it finds when it starts.
	l.must("", "-n", "caaph-system", "rollout", "restart", "deploy/caaph-controller-manager")
	l.must("", "-n", "caaph-system", "rollout", "status", "deploy/caaph-controller-manager", "--timeout=5m")
	time.Sleep(time.Minute)
	if now, _, err := l.machines(moveName); err != nil || !slices.Equal(now, oldMachines) {
		t.Errorf("machines %v (%v) while a chart is broken; want them unchanged: %v", now, err, oldMachines)
	}

	// 3. On to the fixed release: add-ons, control plane, workers.
	start := time.Now()
	shownFixed := l.startMove(moveFixed)
	restarted, last := false, ""
	l.eventually("the cluster has moved", 40*time.Minute, func() string {
		cond := l.moveCondition()
		if cond != last {
			t.Logf("%s: %s", time.Since(start).Round(time.Second), cond)
			last = cond
		}
		parts := l.machineParts()
		if oldWorker := slices.ContainsFunc(oldMachines, func(m string) bool { return parts[m] == "worker" }); !oldWorker {
			for _, m := range oldMachines {
				if parts[m] == "control-plane" {
					t.Errorf("the old worker is gone before the old control plane %s", m)
				}
			}
		}
		if strings.HasPrefix(cond, "ReplacingControlPlane") && !restarted {
			restarted = true
			l.must("", "-n", "kurnik-system", "rollout", "restart", "deploy/kurnik-controller-manager")
		}
		if state := l.moveState(); state != moveFixed+" " {
			return cond + " " + state
		}
		return ""
	})
	t.Logf("the move from %s to %s took %s", from, moveFixed, time.Since(start).Round(time.Second))
	shown() // It ended when the page had another move to show.
	shownFixed()
	if !restarted {
		t.Error("the operator was not restarted: the phase ReplacingControlPlane was not seen")
	}

	// 4. All of it is new, and nothing was uninstalled on the way.
	if lag := l.classLag(); lag != moveFixed+" " {
		t.Errorf("the tenant's status says %q after the move, want class %s and no newer one", lag, moveFixed)
	}
	now, all, err := l.machines(moveName)
	if err != nil || !all || len(now) != controlPlanes(t)+moveWorkers(t) {
		t.Errorf("machines after the move: %v, all Running: %v (%v)", now, all, err)
	}
	for _, m := range now {
		if slices.Contains(oldMachines, m) {
			t.Errorf("machine %s was not replaced", m)
		}
	}
	if out := l.chartsNotReady(moveFixed, 8); out != "" {
		t.Errorf("add-ons after the move: %s", out)
	}
	// The platform's sign-in settings came along, and the limit with them.
	if issuer := l.jsonpath("-n", "kurnik-system", "get", "configmap", "kurnik-installation",
		"-o", "jsonpath={.data.oidcIssuerURL}"); issuer != "" {
		if v := l.oidcVariable(moveName); !strings.Contains(v, issuer) || !strings.Contains(v, `"maxTokenLifetimeMinutes":1440`) {
			t.Errorf("variable oidc after the move: %s", v)
		}
		if mark := l.oidcMark(moveName); mark != "platform" {
			t.Errorf("the move took the mark of the platform's provider away: %q", mark)
		}
		l.signInChecks(moveName, issuer, func(_ string, args ...string) (string, error) { return wl(args...) })
	}
	if after := cilium(); ciliumBefore == "" || after != ciliumBefore {
		t.Errorf("Cilium's DaemonSet was made anew: %q, was %q", after, ciliumBefore)
	}
	// One of the two announces the addresses, never both.
	if out, err := wl("get", "ciliuml2announcementpolicies", "-o", "name"); err != nil || strings.TrimSpace(out) != "" {
		t.Errorf("Cilium still announces addresses: %v %s", err, out)
	}
	if out, err := wl("get", "servicel2statuses", "-A", "-o", "jsonpath={.items[*].status.serviceName}"); err != nil ||
		!strings.Contains(out, "roll") {
		t.Errorf("MetalLB does not announce service roll: %v %s", err, out)
	}
	close(stop)
	appSilent, apiSilent, history := <-app, <-api, <-announced
	measured(t, "during the move the application was silent: %s; the API for at most %s", silences(appSilent), apiSilent.Round(100*time.Millisecond))
	for _, s := range appSilent {
		if s.lasted() > maxSilence {
			t.Errorf("the application did not answer for %s from %s on; want at most %s. Who announced its address:\n%s", s.lasted().Round(time.Second),
				s.from.UTC().Format(time.TimeOnly), maxSilence, linesAround(history, s))
		}
	}
	if os.Getenv("GITHUB_REF_NAME") == "claude/spike-move-silence" {
		l.spikeRolls(address["roll"], wl)
		return
	}
	l.classPruneCheck(from)

	// 5. Not about the move: a worker that restarts, on the cluster that has two.
	if moveWorkers(t) == 2 {
		l.workerRestartCheck(address["roll"], wl)
	}

	// 6. Not about the move: this is the cluster that can lose any one node.
	if controlPlanes(t) == 3 {
		l.nodeFailureCheck(moveName, address["roll"], address["smoke"], marker, wl)
	}
}

// classPruneCheck removes the old releases once the cluster has left its own
// (issue #101): the cluster goes on, and nobody can use a removed one.
func (l *lab) classPruneCheck(old string) {
	t := l.t
	prune := func(args ...string) string {
		out, err := exec.CommandContext(t.Context(), "kurnik",
			append([]string{"class", "prune", "--context", l.context}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("kurnik class prune %v: %v %s", args, err, out)
		}
		return string(out)
	}
	left := func() string {
		return l.jsonpath("get", "clusterclasses,kubeadmcontrolplanetemplates,kubeadmconfigtemplates,"+
			"proxmoxclustertemplates,proxmoxmachinetemplates", "-n", "kurnik-system", "-o", "jsonpath={.items[*].metadata.name}") +
			" " + l.jsonpath("get", "helmchartproxies", "-A", "-o", "jsonpath={.items[*].metadata.name}")
	}
	if out := prune(); !strings.Contains(out, old+" can go") || !strings.Contains(left(), old) {
		t.Errorf("without --yes: %s", out)
	}
	out := prune("--yes")
	if now := left(); strings.Contains(now, old) || !strings.Contains(now, newestClass) || !strings.Contains(now, moveFixed) {
		t.Errorf("left after the removal: %s\n%s", now, out)
	}
	file := strings.Replace(l.clusterFile("late", 1), newestClass, old, 1)
	if out, err := l.kubectl(file, "apply", "--dry-run=server", "-f", "-"); err == nil || !strings.Contains(out, "[ClassNotFound]") {
		t.Errorf("a cluster of the removed release: %v %s", err, out)
	}
	if out := l.chartsNotReady(moveFixed, 8); out != "" {
		t.Errorf("add-ons after the removal: %s", out)
	}
	if state := l.moveState(); state != moveFixed+" " {
		t.Errorf("the cluster after the removal: %s", state)
	}
}

// testRelease makes a class release and its add-on set from the newest one.
// Its nodes differ, so that a move replaces them.
func (l *lab) testRelease(name, movesFrom, badChart string) (class, addons string) {
	read := func(path string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			l.t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), newestClass, name)
	}
	change := func(s, old, repl string) string {
		if !strings.Contains(s, old) {
			l.t.Fatalf("release %s has no %q to change", newestClass, old)
		}
		return strings.ReplaceAll(s, old, repl)
	}
	class = change(read("classes/standard/"+newestClass+".yaml"), "    kurnik.run/moves-from: ",
		"    kurnik.run/moves-from: "+movesFrom+",")
	class = change(class, "    kurnik.run/release: "+strings.TrimPrefix(newestClass, "standard-")+"\n",
		"    kurnik.run/release: "+strings.TrimPrefix(name, "standard-")+"\n")
	// A command of the control plane's nodes and of the workers' before they join.
	class = change(class, ` > /etc/default/kubelet"`, ` > /etc/default/kubelet; echo `+name+`"`)
	addons = read("addons/" + newestClass + "/addons.yaml")
	if badChart != "" {
		addons = change(addons, "  chartName: "+badChart+"\n", "  chartName: "+badChart+"-does-not-exist\n")
	}
	return class, addons
}

// startMove sends the cluster to another class, in the web console when there
// is one. The function it returns waits until the console shows the move no
// more.
func (l *lab) startMove(class string) (finished func()) {
	l.t.Helper()
	if console() != "" {
		return l.inConsole(moveName, "move", class)
	}
	if out, err := l.moveTo(class); err != nil {
		l.t.Fatalf("the move to %s was refused: %s", class, out)
	}
	return func() {}
}

// moveTo sets the cluster's class as an owner of the tenant.
func (l *lab) moveTo(class string) (string, error) {
	return l.kubectl("", "--as", "e2e-owner", "--as-group", l.owners, "-n", l.ns, "patch", "cluster", moveName, "--type=merge",
		"-p", `{"spec":{"topology":{"classRef":{"name":"`+class+`"}}}}`)
}

// refusesMove tells whether a refusal says why. Cluster API may refuse a class
// first that lacks one of the cluster's variables: its webhook comes before
// kurnik's.
func refusesMove(out, why string) bool {
	return strings.Contains(out, why) || strings.Contains(out, "variable is not defined")
}

// moveState returns the cluster's class and the state of its move, if any.
func (l *lab) moveState() string {
	out, err := l.kubectl("", "-n", l.ns, "get", "cluster", moveName, "-o",
		`jsonpath={.spec.topology.classRef.name} {.metadata.annotations.kurnik\.run/class-move}`)
	if err != nil {
		return err.Error() + " " + out
	}
	return out
}

// classLag returns "<class> <newer class>" of the cluster in the Tenant.
func (l *lab) classLag() string {
	out, err := l.kubectl("", "get", "tenant", l.tenant, "-o",
		`jsonpath={range .status.clusters[?(@.name=="`+moveName+`")]}{.class} {.newerClass}{end}`)
	if err != nil {
		return err.Error() + " " + out
	}
	return out
}

// moveCondition returns "<reason>: <message>" of the condition ClassMove.
func (l *lab) moveCondition() string {
	return l.jsonpath("-n", l.ns, "get", "cluster", moveName,
		"-o", `jsonpath={range .status.conditions[?(@.type=="ClassMove")]}{.reason}: {.message}{end}`)
}

// machineParts tells for each machine whether it is a worker.
func (l *lab) machineParts() map[string]string {
	parts := map[string]string{}
	out := l.jsonpath("-n", l.ns, "get", "machines", "-l", "cluster.x-k8s.io/cluster-name="+moveName, "-o",
		`go-template={{range .items}}{{.metadata.name}} {{if index .metadata.labels "cluster.x-k8s.io/deployment-name"}}worker{{else}}control-plane{{end}}{{"\n"}}{{end}}`)
	for line := range strings.SplitSeq(out, "\n") {
		if name, part, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			parts[name] = part
		}
	}
	return parts
}

// announcements collects what MetalLB's speakers say about addresses and about
// each other until stop is closed. Those of old nodes are gone at the end.
func announcements(wl func(...string) (string, error), stop <-chan struct{}) string {
	seen := map[string]bool{}
	var lines []string
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			slices.Sort(lines)
			return strings.Join(lines, "\n")
		case <-tick.C:
			// It fails before MetalLB is there and while the API is away.
			out, _ := wl("-n", "metallb-system", "logs", "-l", "app.kubernetes.io/component=speaker", "--prefix", "--timestamps",
				"--since=2m", "--tail=-1", "--request-timeout=8s")
			for line := range strings.Lines(out) {
				pod, rest, _ := strings.Cut(line, " ")
				if !strings.Contains(rest, "serviceAnnounced") && !strings.Contains(rest, "serviceWithdrawn") &&
					!strings.Contains(rest, "node event") && !strings.Contains(rest, "startup") {
					continue
				}
				if line = strings.TrimSpace(rest) + " " + pod; !seen[line] {
					seen[line] = true
					lines = append(lines, line)
				}
			}
		}
	}
}

// linesAround returns the lines that begin with a time near s.
func linesAround(log string, s silence) string {
	var near []string
	for line := range strings.Lines(log) {
		at, _, _ := strings.Cut(line, " ")
		if ts, err := time.Parse(time.RFC3339Nano, at); err == nil && ts.After(s.from.Add(-15*time.Second)) && ts.Before(s.to.Add(5*time.Second)) {
			near = append(near, line)
		}
	}
	return strings.Join(near, "")
}

// chartsNotReady says which charts of a release are not deployed, or whether
// records of another release are left. least is how many the release has at
// least; the first had five.
func (l *lab) chartsNotReady(release string, least int) string {
	var records struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct{ Type, Status, Message string } `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	out, err := l.kubectl("", "-n", l.ns, "get", "helmreleaseproxies", "-l", "cluster.x-k8s.io/cluster-name="+moveName, "-o", "json")
	if err != nil {
		return out
	}
	if err := json.Unmarshal([]byte(out), &records); err != nil {
		return err.Error()
	}
	var bad []string
	if len(records.Items) < least {
		bad = append(bad, fmt.Sprintf("only %d charts", len(records.Items)))
	}
	for _, r := range records.Items {
		ready := false
		for _, c := range r.Status.Conditions {
			ready = ready || (c.Type == "Ready" && c.Status == "True")
		}
		if chart := r.Metadata.Labels["helmreleaseproxy.addons.cluster.x-k8s.io/helmchartproxy-name"]; !ready || !strings.HasPrefix(chart, release+"-") {
			bad = append(bad, r.Metadata.Name)
		}
	}
	return strings.Join(bad, ", ")
}

// notSettled asks the webhook whether the cluster could move now.
func (l *lab) notSettled() string {
	out, err := l.kubectl("", "-n", l.ns, "patch", "cluster", moveName, "--type=merge", "--dry-run=server",
		"-p", `{"spec":{"topology":{"classRef":{"name":"`+moveBroken+`"}}}}`)
	if err != nil {
		return out
	}
	return ""
}

// longestAPISilence is longestSilence for a workload cluster's API, whose
// certificate the runner does not know.
func longestAPISilence(url string, stop <-chan struct{}) time.Duration {
	return longestSilenceOf(apiConnections(), url, stop)
}

// apiConnections is newConnections for an API server, whose certificate it
// does not check.
func apiConnections() http.Client {
	return http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // only whether it answers
}

// spikeRolls replaces the worker again and again, each time with a hand-over
// of the application's address.
func (l *lab) spikeRolls(address string, wl func(...string) (string, error)) {
	end, disk := time.Now().Add(75*time.Minute), 60
	for i := 0; time.Now().Before(end); i++ {
		disk++
		var vars []map[string]any
		if err := json.Unmarshal([]byte(l.jsonpath("-n", l.ns, "get", "cluster", moveName, "-o", "jsonpath={.spec.topology.variables}")), &vars); err != nil {
			l.t.Fatal(err)
		}
		found := false
		for _, v := range vars {
			if v["name"] == "workerSize" {
				v["value"].(map[string]any)["diskGiB"], found = disk, true
			}
		}
		if !found {
			vars = append(vars, map[string]any{"name": "workerSize", "value": map[string]any{"vcpus": 2, "memoryGiB": 2, "diskGiB": disk}})
		}
		b, _ := json.Marshal(map[string]any{"spec": map[string]any{"topology": map[string]any{"variables": vars}}})
		before, _, _ := l.machines(moveName)
		stop, app := make(chan struct{}), make(chan []silence)
		go func() { app <- silencesOf(newConnections(), "http://"+address, stop) }()
		go explainSilences(address, wl, stop)
		announced := make(chan string)
		go func() { announced <- announcements(wl, stop) }()
		l.must("", "-n", l.ns, "patch", "cluster", moveName, "--type=merge", "-p", string(b))
		l.eventually(fmt.Sprintf("roll %d", i), 25*time.Minute, func() string {
			now, all, err := l.machines(moveName)
			fresh := slices.ContainsFunc(now, func(m string) bool { return !slices.Contains(before, m) })
			if err != nil || !all || !fresh || len(now) != len(before) {
				return fmt.Sprintf("%v %v", now, err)
			}
			return ""
		})
		time.Sleep(20 * time.Second)
		close(stop)
		silent, history := <-app, <-announced
		measured(l.t, "roll %d: the application was silent: %s", i, silences(silent))
		for _, s := range silent {
			if s.lasted() > 3*time.Second {
				fmt.Printf("SPIKE roll %d silent %s from %s\n%s\n", i, s.lasted(), s.from.UTC().Format(time.TimeOnly), linesAround(history, s))
			}
		}
	}
}
