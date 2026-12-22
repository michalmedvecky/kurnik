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
	"fmt"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/yaml"

	kurnikv1 "github.com/michalmedvecky/kurnik/api/v1alpha1"
	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// Annotations on a token Secret (contract "Proxmox privileges per
// component", section 6, "Life of a token").
const (
	// AnnotationTokenCreationTime is when the Secret's token was created
	// (RFC 3339). A Secret without it counts from its own creation.
	AnnotationTokenCreationTime = "kurnik.run/token-creation-time"
	// AnnotationPreviousToken names the token the Secret's token replaces,
	// while its consumers still move to the new one.
	AnnotationPreviousToken = "kurnik.run/previous-token"
)

// ConditionTokensRotated is true while every token is younger than the
// tenant's tokenMaxAgeDays and no rotation is waiting on a consumer.
const ConditionTokensRotated = "TokensRotated"

const (
	defaultTokenMaxAgeDays = 90
	// tokenSwitchGrace is how long a previous token stays after its Secret
	// was rewritten, at least. CAPMOX builds its Proxmox client from the
	// Secret on every reconcile (spike S3a, item 4); a reconcile that read
	// the old Secret just before the switch may still run with it.
	tokenSwitchGrace = 15 * time.Minute
	// tokenRotationPoll is how often a tenant with a rotation under way is
	// looked at again: the copies' Deployments roll out in minutes. A
	// rotation still waiting after the grace time is looked at less often,
	// as each look calls Proxmox.
	tokenRotationPoll     = time.Minute
	tokenRotationSlowPoll = 5 * time.Minute
)

// tokenMaxAge is the tenant's tokenMaxAgeDays as a duration.
func tokenMaxAge(t *kurnikv1.Tenant) time.Duration {
	d := t.Spec.TokenMaxAgeDays
	if d <= 0 {
		d = defaultTokenMaxAgeDays
	}
	return time.Duration(d) * 24 * time.Hour
}

// rotateAt is when a token created at created is replaced: at nine tenths
// of the maximum age, so that the switch and the removal of the old token
// end well before the token reaches it, even when a consumer is slow.
func rotateAt(created time.Time, maxAge time.Duration) time.Time {
	return created.Add(maxAge / 10 * 9)
}

// tokenCreated reads when a token Secret's token was created.
func tokenCreated(s *corev1.Secret) time.Time {
	if v := s.Annotations[AnnotationTokenCreationTime]; v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return t
		}
	}
	return s.CreationTimestamp.Time
}

// tokenNameOf returns the part of a token ID after "!".
func tokenNameOf(id string) string {
	_, name, _ := strings.Cut(id, "!")
	return name
}

// tokenState is what one component's Secret says about its tokens.
type tokenState struct {
	secret  *corev1.Secret // nil when there is none
	want    proxmox.TokenWant
	created time.Time
	// waiting says, for people, why the previous token is still kept.
	waiting string
}

// readTokens reads each component's Secret and decides, per component,
// whether to rotate and whether the previous token can go.
func (r *TenantReconciler) readTokens(ctx context.Context, t *kurnikv1.Tenant, ns string, now time.Time) (map[string]*tokenState, error) {
	out := map[string]*tokenState{}
	for _, comp := range proxmox.Components {
		st := &tokenState{}
		out[comp] = st
		// Past the cache: a stale copy from before a switch would name the
		// old token as current, and the new one, already in use, would
		// look like an orphan. The write in writeTokenSecret is safe the
		// other way: a stale copy fails it with a conflict.
		var s corev1.Secret
		err := uncached(r.APIReader, r.Client).Get(ctx, client.ObjectKey{Namespace: ns, Name: SecretName(comp)}, &s)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(s.Data["secret"]) == 0 || tokenNameOf(string(s.Data["token"])) == "" {
			continue
		}
		st.secret = &s
		st.created = tokenCreated(&s)
		st.want.Current = tokenNameOf(string(s.Data["token"]))
		if prev := s.Annotations[AnnotationPreviousToken]; prev != "" && prev != st.want.Current {
			waiting, err := r.previousInUse(ctx, ns, comp, &s, st.created, now)
			if err != nil {
				return nil, err
			}
			if waiting != "" {
				st.want.Previous = prev
				st.waiting = waiting
			}
			// Not rotated again while the previous token is kept.
			continue
		}
		st.want.Rotate = !now.Before(rotateAt(st.created, tokenMaxAge(t)))
	}
	return out, nil
}

// previousInUse returns why a component's previous token may still be in
// use, or "" once every consumer runs with the Secret's current token.
//
// CAPMOX reads the Secret on every reconcile, so for it the grace time is
// enough. The CSI and cloud controllers read a copy per cluster
// (<cluster>-proxmox-<component>, cluster_addons.go) in a Deployment whose
// pod template carries the copy's hash: they use the new token once the
// copy holds it and the Deployment has rolled out.
func (r *TenantReconciler) previousInUse(ctx context.Context, ns, comp string, s *corev1.Secret, switched, now time.Time) (string, error) {
	if left := switched.Add(tokenSwitchGrace).Sub(now); left > 0 {
		return fmt.Sprintf("kept %s longer for requests that started with it", left.Round(time.Second)), nil
	}
	if comp == proxmox.ComponentCAPMOX {
		return "", nil
	}
	clusters := &unstructured.UnstructuredList{}
	clusters.SetGroupVersionKind(gvkCluster)
	if err := r.List(ctx, clusters, client.InNamespace(ns)); err != nil {
		if meta.IsNoMatchError(err) {
			return "", nil
		}
		return "", err
	}
	id := string(s.Data["token"])
	for _, c := range clusters.Items {
		name := c.GetName() + "-proxmox-" + comp
		var cp corev1.Secret
		if err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &cp); err != nil {
			if apierrors.IsNotFound(err) {
				continue // no controller runs for this cluster
			}
			return "", err
		}
		if got := copiedTokenID(cp.Data["config.yaml"]); got != id {
			return fmt.Sprintf("cluster %s: the %s controller's configuration still names %s", c.GetName(), comp, got), nil
		}
		var dep appsv1.Deployment
		if err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &dep); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return "", err
		}
		if !rolledOut(&dep, hash(cp.Data["config.yaml"])) {
			return fmt.Sprintf("cluster %s: the %s controller has not restarted with the new token yet", c.GetName(), comp), nil
		}
	}
	return "", nil
}

// copiedTokenID reads the token ID out of a controller's config file.
func copiedTokenID(conf []byte) string {
	var c struct {
		Clusters []struct {
			TokenID string `json:"token_id"`
		} `json:"clusters"`
	}
	if yaml.Unmarshal(conf, &c) != nil || len(c.Clusters) == 0 {
		return ""
	}
	return c.Clusters[0].TokenID
}

// rolledOut is true when every pod of the Deployment runs the template with
// the given config hash, and no older pod is left. It relies on the
// Recreate strategy the cluster controller sets (cluster_addons.go): with
// a rolling update, a terminating old pod is not counted in the status.
func rolledOut(d *appsv1.Deployment, configHash string) bool {
	if d.Spec.Template.Annotations["kurnik.run/config-hash"] != configHash {
		return false
	}
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	st := d.Status
	return st.ObservedGeneration >= d.Generation && st.UpdatedReplicas == want &&
		st.Replicas == want && st.AvailableReplicas == want
}

// tokenWants is what EnsureTenant is asked for.
func tokenWants(states map[string]*tokenState) map[string]proxmox.TokenWant {
	out := make(map[string]proxmox.TokenWant, len(states))
	for comp, st := range states {
		out[comp] = st.want
	}
	return out
}

// writeTokens writes the Secrets of new tokens and drops the previous
// token from a Secret once it is gone. It returns the tenant's token status
// and the time of the next look: soon during a rotation, else the next
// rotation.
func (r *TenantReconciler) writeTokens(ctx context.Context, t *kurnikv1.Tenant, ns string, env *kurnikv1.ProxmoxEnvironment,
	states map[string]*tokenState, st *proxmox.TenantState, now time.Time) ([]kurnikv1.TenantToken, time.Duration, error) {
	var status []kurnikv1.TenantToken
	next := 10 * time.Minute
	for _, comp := range proxmox.Components {
		cur := states[comp]
		live := st.Tokens[comp]
		previous := ""
		if len(live) > 1 {
			previous = live[1]
		}
		var id string
		created := cur.created
		if tok, ok := st.NewTokens[comp]; ok {
			if err := r.writeTokenSecret(ctx, t, ns, comp, tok, env, now, previous); err != nil {
				return nil, 0, err
			}
			id, created = tok.ID, now
			if previous != "" {
				cur.waiting = fmt.Sprintf("kept %s longer for requests that started with it", tokenSwitchGrace)
			}
			logf.FromContext(ctx).Info("token created", "tenant", t.Name, "component", comp, "token", tok.Name, "replaces", previous)
		} else if cur.secret != nil {
			id = string(cur.secret.Data["token"])
			// A new CA or address of the environment does not wait for the
			// token's next rotation.
			before := cur.secret.DeepCopy()
			if setEndpoint(cur.secret, env) {
				if err := r.Patch(ctx, cur.secret, client.MergeFrom(before)); err != nil {
					return nil, 0, err
				}
			}
			if cur.secret.Annotations[AnnotationPreviousToken] != previous {
				if err := r.setPreviousToken(ctx, cur.secret, previous); err != nil {
					return nil, 0, err
				}
				if previous == "" {
					logf.FromContext(ctx).Info("previous token removed", "tenant", t.Name, "component", comp)
				}
			}
		}
		switch {
		case previous != "" && now.Sub(created) < tokenSwitchGrace+tokenRotationSlowPoll:
			next = min(next, tokenRotationPoll)
		case previous != "":
			next = min(next, tokenRotationSlowPoll)
		default:
			next = min(next, max(time.Second, rotateAt(created, tokenMaxAge(t)).Sub(now)))
		}
		status = append(status, kurnikv1.TenantToken{Component: comp, ID: id,
			CreationTime: metav1.NewTime(created), Previous: previous})
	}
	return status, next, nil
}

// setPreviousToken writes or removes the previous-token annotation.
func (r *TenantReconciler) setPreviousToken(ctx context.Context, s *corev1.Secret, previous string) error {
	patch := client.MergeFrom(s.DeepCopy())
	if previous == "" {
		delete(s.Annotations, AnnotationPreviousToken)
	} else {
		if s.Annotations == nil {
			s.Annotations = map[string]string{}
		}
		s.Annotations[AnnotationPreviousToken] = previous
	}
	return r.Patch(ctx, s, patch)
}

// tokensCondition reports the rotation: who it waits for, or a token that
// went past its maximum age because of it.
func tokensCondition(t *kurnikv1.Tenant, states map[string]*tokenState, tokens []kurnikv1.TenantToken, now time.Time) {
	maxAge := tokenMaxAge(t)
	var waiting, old []string
	for _, tok := range tokens {
		st := states[tok.Component]
		if tok.Previous == "" || st == nil || st.waiting == "" {
			continue
		}
		line := fmt.Sprintf("%s replaces %s: %s", tokenNameOf(tok.ID), tok.Previous, st.waiting)
		waiting = append(waiting, line)
		// The previous token was made at least one rotation before the
		// current one (or earlier, for a tenant older than rotation).
		if now.Sub(tok.CreationTime.Time) > maxAge/10 {
			old = append(old, line)
		}
	}
	switch {
	case len(old) > 0:
		setCond(&t.Status.Conditions, t.Generation, ConditionTokensRotated, false, "TokenTooOld",
			fmt.Sprintf("past tokenMaxAgeDays (%d) and still kept: %s", int(maxAge.Hours()/24), strings.Join(old, "; ")))
	case len(waiting) > 0:
		setCond(&t.Status.Conditions, t.Generation, ConditionTokensRotated, false, "Rotating", strings.Join(waiting, "; "))
	default:
		setCond(&t.Status.Conditions, t.Generation, ConditionTokensRotated, true, "UpToDate",
			fmt.Sprintf("every token is replaced before it is %d days old", int(maxAge.Hours()/24)))
	}
}

// saveReplacements writes the Secrets of the tokens EnsureTenant created
// before it failed, except a rotation's: while the previous token still
// works, a new one that may lack its grants is not handed out.
func (r *TenantReconciler) saveReplacements(ctx context.Context, t *kurnikv1.Tenant, ns string,
	env *kurnikv1.ProxmoxEnvironment, states map[string]*tokenState, st *proxmox.TenantState, now time.Time) error {
	for comp, tok := range st.NewTokens {
		if w := states[comp].want; w.Rotate && slices.Contains(st.Tokens[comp], w.Current) {
			continue
		}
		if err := r.writeTokenSecret(ctx, t, ns, comp, tok, env, now, ""); err != nil {
			return fmt.Errorf("saving the new %s token of tenant %s: %w", comp, t.Name, err)
		}
		logf.FromContext(ctx).Info("token created", "tenant", t.Name, "component", comp, "token", tok.Name)
	}
	return nil
}
