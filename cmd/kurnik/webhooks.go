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

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// webhookServices are the Services behind the admission and conversion
// webhooks, one "namespace name port" a line; "" for the default port.
const (
	admissionServices = `{range .items[*].webhooks[*]}{.clientConfig.service.namespace} ` +
		`{.clientConfig.service.name} {.clientConfig.service.port}{"\n"}{end}`
	conversionServices = `{range .items[*]}{.spec.conversion.webhook.clientConfig.service.namespace} ` +
		`{.spec.conversion.webhook.clientConfig.service.name} ` +
		`{.spec.conversion.webhook.clientConfig.service.port}{"\n"}{end}`
)

// settleWait is how long webhooks may take to answer again, settleRetry the
// time between two rounds, settleRounds how many good ones in a row it takes.
var settleWait, settleRetry = 4 * time.Minute, 5 * time.Second

const settleRounds = 4

// waitWebhooks waits until every webhook of the management cluster answers in
// settleRounds rounds in a row. A restart of the API server makes controllers
// lose their lease and exit; until they are back, their webhooks refuse
// requests (issue 297). The API server's proxy asks them, because the
// readiness that it has stored can be from before the restart. It reaches only
// Services with pods behind them: a webhook of another kind stays silent.
func (k kindCluster) waitWebhooks() error {
	deadline := time.Now().Add(settleWait)
	for rounds, told := 0, false; ; {
		silent, err := k.silentWebhooks()
		if err == nil && len(silent) == 0 {
			if rounds++; rounds == settleRounds {
				return nil
			}
		} else {
			rounds = 0
			if time.Now().After(deadline) {
				if err == nil {
					err = errors.New("no answer from " + strings.Join(silent, ", "))
				}
				return fmt.Errorf("after %s not every webhook answers, so requests may be refused: %w; look at "+
					"kubectl --context %s get pods -A", settleWait, err, k.context())
			}
			if !told {
				fmt.Println("  waiting for the controllers' webhooks to answer again")
				told = true
			}
		}
		time.Sleep(settleRetry)
	}
}

// silentWebhooks names the webhook Services that do not answer.
func (k kindCluster) silentWebhooks() ([]string, error) {
	hooks, err := k.kubectl("--request-timeout=10s", "get",
		"validatingwebhookconfigurations,mutatingwebhookconfigurations", "-o", "jsonpath="+admissionServices)
	if err != nil {
		return nil, err
	}
	crds, err := k.kubectl("--request-timeout=10s", "get", "crds", "-o", "jsonpath="+conversionServices)
	if err != nil {
		return nil, err
	}
	var silent []string
	for _, path := range servicePaths(hooks + "\n" + crds) {
		_, err := k.kubectl("--request-timeout=10s", "get", "--raw", path)
		if err != nil && !answered(err.Error()) {
			silent = append(silent, path)
		}
	}
	return silent, nil
}

// servicePaths are the API server's proxy paths of the Services in lines of
// "namespace name port".
func servicePaths(lines string) []string {
	var paths []string
	for l := range strings.SplitSeq(lines, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 { // a webhook with a URL, or a CRD without one
			continue
		}
		port := "443"
		if len(f) > 2 {
			port = f[2]
		}
		paths = append(paths, fmt.Sprintf("/api/v1/namespaces/%s/services/https:%s:%s/proxy/", f[0], f[1], port))
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

// answered tells an error that the Service itself gave, such as 404, from the
// API server's word that it did not reach it, or no word at all. A webhook
// whose Service does not exist is not one to wait for.
func answered(message string) bool {
	return strings.Contains(message, "Error from server (") &&
		!strings.Contains(message, "Error from server (ServiceUnavailable)") &&
		!strings.Contains(message, "Error from server (Timeout)")
}
