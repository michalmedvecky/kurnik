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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
	"k8s.io/streaming/pkg/httpstream"
	"k8s.io/streaming/pkg/httpstream/spdy"
)

// The API server belongs to the tenant, who can put any program in its place,
// and this process also serves the webhooks of all tenants. So client-go is
// not used here: its client and its port-forward follow redirects, which would
// let a tenant send requests from inside the management cluster, and keep
// whole answers of any size in memory. The port-forward is in tunnel.go.

const (
	// maxPodList bounds the list of etcd pods. One takes about 10 KiB.
	maxPodList = 512 << 10
	// maxMembers is how many etcd pods are asked at most. etcd advises
	// against more than seven members.
	maxMembers = 9
)

// apiServer is the API server of a tenant's cluster.
type apiServer struct {
	url       *url.URL
	transport http.RoundTripper
}

func newAPIServer(config *rest.Config) (*apiServer, error) {
	u, err := url.Parse(config.Host)
	if err != nil {
		return nil, err
	}
	conf, err := rest.TLSConfigFor(config)
	if err != nil {
		return nil, err
	}
	// Used without an http.Client, a transport follows no redirect. With a
	// TLS configuration of its own it speaks HTTP/1.1, which upgrades need.
	transport, err := rest.HTTPWrappersForConfig(config, &http.Transport{TLSClientConfig: conf,
		DialContext: (&net.Dialer{Timeout: answerIn}).DialContext, TLSHandshakeTimeout: answerIn, ResponseHeaderTimeout: answerIn,
		MaxResponseHeaderBytes: maxHeaders, DisableCompression: true, DisableKeepAlives: true})
	return &apiServer{url: u, transport: transport}, err
}

const (
	headerAccept = "Accept"
	typeJSON     = "application/json"
)

// ask sends a request and wants the given status. What the server says besides
// is not repeated: it is shown to whoever may read the Cluster.
func (a *apiServer) ask(ctx context.Context, method string, query url.Values, want int, header http.Header, path ...string) (*http.Response, error) {
	return a.send(ctx, method, query, nil, want, header, path...)
}

// send is ask with a body.
func (a *apiServer) send(ctx context.Context, method string, query url.Values, body io.Reader, want int, header http.Header,
	path ...string) (*http.Response, error) {
	u := a.url.JoinPath(path...)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	for name, value := range header {
		req.Header.Set(name, value[0])
	}
	resp, err := a.transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != want {
		_ = resp.Body.Close()
		return nil, statusError(resp.StatusCode)
	}
	return resp, nil
}

// statusError is an answer with another status than the wanted one.
type statusError int

func (e statusError) Error() string {
	return fmt.Sprintf("the API server answers with status %d", int(e))
}

// list reads a list of at most most bytes into into.
func (a *apiServer) list(ctx context.Context, query url.Values, accept string, most int64, into any, path string) error {
	ctx, cancel := context.WithTimeout(ctx, answerIn)
	defer cancel()
	resp, err := a.ask(ctx, http.MethodGet, query, http.StatusOK, http.Header{headerAccept: {accept}}, path)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, most+1))
	if err != nil {
		return err
	}
	if int64(len(b)) > most {
		return fmt.Errorf("the list is larger than %d KiB", most>>10)
	}
	if err := json.Unmarshal(b, into); err != nil {
		return errors.New("the answer is not the list that was asked for")
	}
	return nil
}

// pod has what matters here of a Pod.
type pod struct {
	Metadata struct {
		Name              string  `json:"name"`
		DeletionTimestamp *string `json:"deletionTimestamp"`
	} `json:"metadata"`
	Status struct {
		Conditions []struct {
			Type   corev1.PodConditionType `json:"type"`
			Status corev1.ConditionStatus  `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

// etcdPods returns the names of the etcd pods that are ready, in order.
func (a *apiServer) etcdPods(ctx context.Context) ([]string, error) {
	var list struct {
		Items []pod `json:"items"`
	}
	if err := a.list(ctx, url.Values{"labelSelector": {"component=etcd,tier=control-plane"}}, typeJSON, maxPodList, &list,
		"api/v1/namespaces/kube-system/pods"); err != nil {
		return nil, err
	}
	return readyPods(list.Items), nil
}

func readyPods(pods []pod) []string {
	var names []string
	for _, p := range pods {
		ready := false
		for _, c := range p.Status.Conditions {
			ready = ready || (c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue)
		}
		// The name becomes part of a path.
		if ready && p.Metadata.DeletionTimestamp == nil && len(validation.IsDNS1123Subdomain(p.Metadata.Name)) == 0 {
			names = append(names, p.Metadata.Name)
		}
	}
	slices.Sort(names)
	return names[:min(len(names), maxMembers)]
}

// forward opens a port-forward to a pod's etcd. It ends with ctx.
func (a *apiServer) forward(ctx context.Context, pod string) (*tunnel, error) {
	resp, err := a.ask(ctx, http.MethodPost, nil, http.StatusSwitchingProtocols, http.Header{
		httpstream.HeaderConnection:      {httpstream.HeaderUpgrade},
		httpstream.HeaderUpgrade:         {spdy.HeaderSpdy31},
		httpstream.HeaderProtocolVersion: {"portforward.k8s.io"},
	}, "api/v1/namespaces/kube-system/pods", pod, "portforward")
	if err != nil {
		return nil, err
	}
	raw, ok := resp.Body.(io.ReadWriteCloser)
	if !ok || !strings.EqualFold(resp.Header.Get(httpstream.HeaderUpgrade), spdy.HeaderSpdy31) {
		_ = resp.Body.Close()
		return nil, errors.New("the API server does not speak the port-forward protocol")
	}
	return openTunnel(ctx, raw)
}
