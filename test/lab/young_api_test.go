//go:build lab

package lab

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Spike for issue #274, never merged: when is the API of a new cluster silent?
func TestYoungAPI(t *testing.T) {
	l := newLab(t)
	l.must(fmt.Sprintf(`apiVersion: kurnik.run/v1alpha1
kind: Tenant
metadata: {name: %[1]s}
spec:
  environmentName: %[2]s
  quota: {vcpus: 12, memoryGiB: 24, diskGiB: 210, clusters: 1}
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
	l.must("", "wait", "tenant/"+l.tenant, "--for=condition=Ready", "--timeout=5m")
	for round := range 6 {
		name := fmt.Sprintf("young-%d", round)
		l.must(l.clusterFile(name, 1), "apply", "-f", "-")
		kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
		l.eventually("kubeconfig", 10*time.Minute, func() string {
			v := l.jsonpath("-n", l.ns, "get", "secret", name+"-kubeconfig", "-o", "go-template={{.data.value | base64decode}}")
			if !strings.Contains(v, "apiVersion") {
				return "no kubeconfig yet"
			}
			return writeFile(kubeconfig, v)
		})
		endpoint := l.jsonpath("-n", l.ns, "get", "cluster", name, "-o", "jsonpath={.spec.controlPlaneEndpoint.host}")
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			c, was, since := apiConnections(), "", time.Now()
			for {
				select {
				case <-stop:
					fmt.Printf("YOUNG %s %s %s for %s, end\n", time.Now().UTC().Format("15:04:05.000"), name, was, time.Since(since).Round(100*time.Millisecond))
					return
				case <-time.After(200 * time.Millisecond):
				}
				is := "200"
				if r, err := c.Get("https://" + endpoint + ":6443/readyz"); err != nil {
					is = "error " + err.Error()[strings.LastIndex(err.Error(), "6443")+4:]
				} else {
					_ = r.Body.Close()
					is = r.Status[:3]
				}
				if is != was {
					fmt.Printf("YOUNG %s %s: %s for %s, now %s\n", time.Now().UTC().Format("15:04:05.000"), name, was, time.Since(since).Round(100*time.Millisecond), is)
					was, since = is, time.Now()
				}
			}
		}()
		l.eventually("two nodes Ready", 20*time.Minute, func() string {
			out, _ := exec.Command("kubectl", "--kubeconfig", kubeconfig, "get", "nodes", "--no-headers").CombinedOutput()
			if n := strings.Count(string(out), " Ready "); n < 2 {
				return fmt.Sprintf("%d nodes Ready", n)
			}
			return ""
		})
		fmt.Printf("YOUNG %s %s: two nodes Ready\n", time.Now().UTC().Format("15:04:05.000"), name)
		time.Sleep(4 * time.Minute)
		close(stop)
		<-done
		out, err := exec.Command("bash", "../nested/young.sh").CombinedOutput()
		fmt.Printf("GUEST %s %v\n%s\nGUEST end\n", name, err, out)
		if os.Getenv("KURNIK_LAB_YOUNG_KEEP") != "" {
			return
		}
		l.must("", "-n", l.ns, "delete", "cluster", name, "--wait=true", "--timeout=10m")
	}
}
