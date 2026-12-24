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

package controller

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/michalmedvecky/kurnik/internal/etcdsnapshot"
)

// AnnotationDeleteRetained is on a Cluster whose owner knows that its volumes
// with reclaim policy Retain stay when it is deleted, and agrees.
const AnnotationDeleteRetained = "kurnik.run/allow-delete-with-retained-volumes"

const (
	// maxRetained is how many retained volumes are looked for: enough to
	// name some.
	maxRetained = 100
	// questions is how many clusters are asked at the same time. The answers
	// take memory, and the operator serves the webhooks of all tenants.
	questions = 4
	// maxWaiting is how many deletions of a tenant wait for their turn.
	maxWaiting = 10
)

// RetainedVolumes finds the volumes that a cluster's user wants to keep.
type RetainedVolumes struct {
	Reader client.Reader

	asking chan struct{}
	mu     sync.Mutex
	// tenants has the namespaces whose clusters are asked now: one at a time,
	// so that a tenant with slow clusters does not take every turn.
	tenants map[string]bool
	waiting map[string]int
	// kubeconfigs has the last one of each Cluster, by its name. With a
	// foreground deletion the garbage collector takes the Secret at once, often
	// before anybody could ask the cluster (#263). It is lost with a restart;
	// then a cluster whose Secret is gone counts as one that did not answer.
	kubeconfigs sync.Map
}

// kubeconfigOf is a kubeconfig and the UID of the Cluster it is from.
type kubeconfigOf struct {
	uid   types.UID
	value []byte
}

// keepKubeconfig remembers the kubeconfig of a cluster until forgetKubeconfig.
func (v *RetainedVolumes) keepKubeconfig(c *unstructured.Unstructured, value []byte) {
	if v != nil && len(value) > 0 {
		v.kubeconfigs.Store(client.ObjectKeyFromObject(c), kubeconfigOf{c.GetUID(), value})
	}
}

func (v *RetainedVolumes) forgetKubeconfig(cluster client.ObjectKey) {
	if v != nil {
		v.kubeconfigs.Delete(cluster)
	}
}

// access is what it takes to ask c.
func (v *RetainedVolumes) access(ctx context.Context, c *unstructured.Unstructured) (*rest.Config, error) {
	config, err := workloadConfig(ctx, v.Reader, c)
	if apierrors.IsNotFound(err) {
		if last, ok := v.kubeconfigs.Load(client.ObjectKeyFromObject(c)); ok && last.(kubeconfigOf).uid == c.GetUID() {
			return configFrom(c, last.(kubeconfigOf).value)
		}
	}
	return config, err
}

// NewRetainedVolumes reads the clusters' kubeconfigs with r.
func NewRetainedVolumes(r client.Reader) *RetainedVolumes {
	return &RetainedVolumes{Reader: r, asking: make(chan struct{}, questions), tenants: map[string]bool{},
		waiting: map[string]int{}}
}

var errBusy = errors.New("other clusters are being asked at the moment")

// turn waits until the cluster may be asked.
func (v *RetainedVolumes) turn(ctx context.Context, namespace string) (done func(), err error) {
	v.mu.Lock()
	if v.waiting[namespace] >= maxWaiting {
		v.mu.Unlock()
		return nil, errBusy
	}
	v.waiting[namespace]++
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.waiting[namespace]--; v.waiting[namespace] == 0 {
			delete(v.waiting, namespace)
		}
	}()
	for {
		if done := v.turnNow(namespace); done != nil {
			return done, nil
		}
		select {
		case <-ctx.Done():
			return nil, errBusy
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// turnNow is turn without waiting: nil when it is not the cluster's turn.
func (v *RetainedVolumes) turnNow(namespace string) (done func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.tenants[namespace] {
		return nil
	}
	select {
	case v.asking <- struct{}{}:
	default:
		return nil
	}
	v.tenants[namespace] = true
	return func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		delete(v.tenants, namespace)
		<-v.asking
	}
}

// networkAnswer bounds the question to a node.
const networkAnswer = 3 * time.Second

// NetworkUp returns nil when Cilium has set up the network of c's node. It
// does not wait for its turn: the caller has few workers for all tenants, and
// one tenant's clusters must not take them all.
func (v *RetainedVolumes) NetworkUp(ctx context.Context, c *unstructured.Unstructured, node string) error {
	ctx, cancel := context.WithTimeout(ctx, networkAnswer)
	defer cancel()
	done := v.turnNow(c.GetNamespace())
	if done == nil {
		return errBusy
	}
	defer done()
	config, err := v.access(ctx, c)
	if err != nil {
		return err
	}
	return etcdsnapshot.NodeNetworkUp(ctx, config, node)
}

// Of names the cluster's disks on Proxmox that stay when it is deleted (see
// cleanup), because a PersistentVolume says Retain; "" when there are
// none. The answer is the cluster's own, so an error means that nobody knows.
// Both end in a terminal and are safe to show.
func (v *RetainedVolumes) Of(ctx context.Context, c *unstructured.Unstructured) (string, error) {
	vmid := c.GetAnnotations()[AnnotationControllerVMID]
	if vmid == "" || vmid == "0" {
		return "", nil // never granted: it has no volumes
	}
	if _, restoring := c.GetAnnotations()[AnnotationEtcdRestore]; !initialised(c) && !restoring {
		return "", nil // its API never answered, so nobody made a volume
	}
	done, err := v.turn(ctx, c.GetNamespace())
	if err != nil {
		return "", err
	}
	defer done()
	config, err := workloadConfig(ctx, v.Reader, c)
	if err != nil {
		return "", errors.New(printable(brief(err)))
	}
	taken, err := volumesIn(ctx, v.Reader, c)
	if err != nil {
		return "", errors.New("the RetainedVolumes cannot be read")
	}
	// Volumes of other clusters, which only a hand-written PersistentVolume
	// names, are not deleted with this one.
	mine := func(handle string) bool {
		return strings.HasPrefix(handle[strings.LastIndex(handle, "/")+1:], "vm-"+vmid+"-") || names(taken, handle)
	}
	disks, err := etcdsnapshot.RetainedDisks(ctx, config, csiDriver, mine, maxRetained)
	if err != nil {
		return "", errors.New(printable(brief(err)))
	}
	if len(disks) == 0 {
		return "", nil
	}
	return listed(disks), nil
}
