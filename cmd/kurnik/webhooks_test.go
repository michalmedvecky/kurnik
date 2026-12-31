package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestServicePaths(t *testing.T) {
	got := servicePaths("capi-system capi-webhook-service 443\n  \nkurnik-system hook 9443\n" +
		"capi-system capi-webhook-service \n")
	want := []string{"/api/v1/namespaces/capi-system/services/https:capi-webhook-service:443/proxy/",
		"/api/v1/namespaces/kurnik-system/services/https:hook:9443/proxy/"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The messages are kubectl's, from an API server of 1.36; the command in front
// is what kindCluster.kubectl adds.
func TestAnswered(t *testing.T) {
	const command = "kubectl --request-timeout=10s get --raw /x: exit status 1: "
	for message, want := range map[string]bool{
		`Error from server (InternalError): an error on the server ("...") has prevented the request from succeeding`:                  true,
		`Error from server (NotFound): the server could not find the requested resource`:                                               true,
		`Error from server (NotFound): services "hook" not found`:                                                                      true,
		`Error from server (ServiceUnavailable): no endpoints available for service "https:hook:443"`:                                  false,
		`Error from server (ServiceUnavailable): error trying to reach service: dial tcp 192.0.2.2:19443: connect: connection refused`: false,
		`The connection to the server 127.0.0.1:16443 was refused - did you specify the right host or port?`:                           false,
		`Unable to connect to the server: net/http: request canceled (Client.Timeout exceeded while awaiting headers)`:                 false,
	} {
		if got := answered(command + message); got != want {
			t.Errorf("%s: %t", message, got)
		}
	}
}

// fakeWebhooks puts a kubectl on PATH that knows one webhook, whose Service
// does not answer the first silent times. It returns the file counting them.
func fakeWebhooks(t *testing.T, silent int) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
*validatingwebhookconfigurations*) echo "capi-system hook 443" ;;
*--raw*) echo x >>%q
  [ $(wc -l <%q) -gt %d ] || { echo "Error from server (ServiceUnavailable): no endpoints available" >&2; exit 1; }
  echo "Error from server (NotFound): the server could not find the requested resource" >&2; exit 1 ;;
esac
`, calls, calls, silent)
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

func TestWaitWebhooks(t *testing.T) {
	wait, retry := settleWait, settleRetry
	t.Cleanup(func() { settleWait, settleRetry = wait, retry })
	settleWait, settleRetry = 30*time.Second, time.Millisecond

	for silent, want := range map[int]int{0: settleRounds, 3: 3 + settleRounds} {
		calls := fakeWebhooks(t, silent)
		if err := kindCluster("k").waitWebhooks(); err != nil {
			t.Errorf("silent %d times: %v", silent, err)
		}
		if got := countCalls(t, calls); got != want {
			t.Errorf("silent %d times: asked %d times, want %d", silent, got, want)
		}
	}

	settleWait = 50 * time.Millisecond
	fakeWebhooks(t, 1000000)
	if err := kindCluster("k").waitWebhooks(); err == nil || !strings.Contains(err.Error(), "capi-system/services/https:hook") {
		t.Errorf("a webhook that never answers: %v", err)
	}
}
