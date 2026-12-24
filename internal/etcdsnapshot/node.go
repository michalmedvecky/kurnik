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
	"context"
	"errors"
	"net/http"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
)

// ciliumHealthPort is where Cilium's agent on each node answers the agents of
// the others.
const ciliumHealthPort = "4240"

// NodeNetworkUp returns nil when Cilium's health port on the node answers. The
// agent opens it only after its first load of its programs onto the node's
// network devices (runServer in Cilium's pkg/health; also when that load
// failed), and nothing in the API tells that: the node is Ready and the agent
// healthy before.
func NodeNetworkUp(ctx context.Context, config *rest.Config, node string) error {
	if len(validation.IsDNS1123Subdomain(node)) > 0 {
		return errors.New("the node has no valid name") // It becomes part of a path.
	}
	a, err := newAPIServer(config)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, answerIn)
	defer cancel()
	resp, err := a.ask(ctx, http.MethodGet, nil, http.StatusOK, nil,
		"api/v1/nodes", "http:"+node+":"+ciliumHealthPort, "proxy/hello")
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
