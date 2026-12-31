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
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

// The API server of the management cluster learns of the identity provider from
// an authentication file on the kind node. kubeadm, which made the API server's
// manifest, does not run there again, so kurnik changes the manifest itself, and
// puts the old one back when the API server does not start with the new.
const (
	authenticationDir    = "/etc/kubernetes/kurnik"
	authenticationFile   = authenticationDir + "/authentication.yaml"
	authenticationFlag   = "--authentication-config="
	authenticationVolume = "kurnik-authentication"
	// annotationAuthentication is the file's hash. With it the manifest changes
	// when the file does, so the kubelet starts the API server again.
	annotationAuthentication = "kurnik.run/authentication"
	// execArg runs a command in a container, for docker and for kubectl.
	execArg = "exec"

	apiServerName     = "kube-apiserver"
	apiServerManifest = nodeManifests + "/" + apiServerName + ".yaml"
)

// authenticated is the API server's manifest with the authentication file of the
// given hash, or without any for an empty one. changed is false when it is so
// already.
func authenticated(manifest []byte, hash string) (out []byte, changed bool, err error) {
	var pod corev1.Pod
	if err := yaml.UnmarshalStrict(manifest, &pod); err != nil {
		return nil, false, fmt.Errorf("the API server's manifest: %w", err)
	}
	i := slices.IndexFunc(pod.Spec.Containers, func(c corev1.Container) bool { return c.Name == apiServerName })
	if i < 0 {
		return nil, false, errors.New("the API server's manifest has no container " + apiServerName)
	}
	c := &pod.Spec.Containers[i]
	ours := func(a string) bool { return a == authenticationFlag+authenticationFile }
	for _, a := range c.Command {
		// --authentication-config excludes --oidc-*, and somebody else's file
		// is not for kurnik to replace.
		if strings.HasPrefix(a, "--oidc-") || strings.HasPrefix(a, authenticationFlag) && !ours(a) {
			if hash == "" {
				return manifest, false, nil
			}
			return nil, false, fmt.Errorf("the management cluster's API server has the option %s, which kurnik did not "+
				"set; remove it from %s on the kind node first", strings.SplitN(a, "=", 2)[0], apiServerManifest)
		}
	}
	if pod.Annotations[annotationAuthentication] == hash && slices.ContainsFunc(c.Command, ours) == (hash != "") {
		return manifest, false, nil
	}
	c.Command = slices.DeleteFunc(c.Command, ours)
	c.VolumeMounts = slices.DeleteFunc(c.VolumeMounts,
		func(m corev1.VolumeMount) bool { return m.Name == authenticationVolume })
	pod.Spec.Volumes = slices.DeleteFunc(pod.Spec.Volumes,
		func(v corev1.Volume) bool { return v.Name == authenticationVolume })
	delete(pod.Annotations, annotationAuthentication)
	if hash != "" {
		if pod.Annotations == nil {
			pod.Annotations = map[string]string{}
		}
		pod.Annotations[annotationAuthentication] = hash
		c.Command = append(c.Command, authenticationFlag+authenticationFile)
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: authenticationVolume, MountPath: authenticationDir,
			ReadOnly: true})
		directory := corev1.HostPathDirectory
		pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: authenticationVolume,
			VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: authenticationDir, Type: &directory}}})
	}
	out, err = yaml.Marshal(pod)
	return out, true, err
}

// setAuthentication has the management cluster's API server use the
// authentication file, or none for nil, and waits until it answers again.
func (k kindCluster) setAuthentication(file []byte) error {
	manifest, err := k.exec("cat " + apiServerManifest)
	if err != nil {
		return err
	}
	hash := ""
	if file != nil {
		sum := sha256.Sum256(file)
		hash = hex.EncodeToString(sum[:])
	}
	changed, differs, err := authenticated([]byte(manifest), hash)
	if err != nil {
		return err
	}
	old, err := k.exec("cat " + authenticationFile + " 2>/dev/null || true")
	if err != nil {
		return err
	}
	if !differs {
		// The annotation says what kurnik wrote, not what is there: a run may
		// have stopped halfway, or somebody changed the file.
		switch {
		case file == nil && old != "":
			_, err = k.exec("rm -rf " + authenticationDir)
			return err
		case old != string(file):
			fmt.Println("  putting the API server's sign-in back on the node, where another one was")
			return k.write(authenticationFile, file)
		}
		fmt.Println("  the API server's sign-in stays as it is")
		return nil
	}
	if file != nil {
		if err := k.write(authenticationFile, file); err != nil {
			return err
		}
	}
	fmt.Println("  restarting the management cluster's API server with the new sign-in")
	if err := k.write(apiServerManifest, changed); err != nil {
		if old != "" {
			err = errors.Join(err, k.write(authenticationFile, []byte(old)))
		}
		return err
	}
	fmt.Println("  if this is interrupted and the API server does not answer, kurnik console uninstall repairs it")
	if err := k.waitAPIServer(hash, signInWait); err != nil {
		logs, _ := k.exec("crictl logs --tail 5 $(crictl ps -a -q --name '^" + apiServerName + "$' | head -n1) 2>&1")
		back := fmt.Errorf("the API server did not start with the new sign-in: %w; its last lines:\n%s", err, logs)
		if old != "" {
			back = errors.Join(back, k.write(authenticationFile, []byte(old)))
		}
		if err := k.write(apiServerManifest, []byte(manifest)); err != nil {
			return errors.Join(back, err)
		}
		var before corev1.Pod
		_ = yaml.Unmarshal([]byte(manifest), &before)
		if err := k.waitAPIServer(before.Annotations[annotationAuthentication], signInWait); err != nil {
			return errors.Join(back, fmt.Errorf("nor with the old one, which is in place again: %w", err))
		}
		return fmt.Errorf("%w\nIt runs with the sign-in it had before", back)
	}
	if file == nil {
		if _, err := k.exec("rm -rf " + authenticationDir); err != nil {
			return err
		}
	}
	// The sign-in is as asked, so silent webhooks are no reason to go back.
	if err := k.waitWebhooks(); err != nil {
		fmt.Printf("  WARNING: %v\n", err)
	}
	return nil
}

// waitAPIServer waits until the API server of the manifest with this hash runs
// and is ready.
func (k kindCluster) waitAPIServer(hash string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		out, err := k.kubectl("--request-timeout=5s", "-n", "kube-system", "get", "pod",
			apiServerName+"-"+k.node(), "-o", "json")
		if err == nil {
			if err = apiServerReady([]byte(out), hash); err == nil {
				_, err = k.kubectl("--request-timeout=5s", "get", "--raw", "/readyz")
			}
		}
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not ready after %s: %w", timeout, err)
		}
		time.Sleep(2 * time.Second)
	}
}

// apiServerReady is nil when the API server's pod (JSON) is the one of the
// manifest with this hash, and ready.
func apiServerReady(pod []byte, hash string) error {
	var p corev1.Pod
	if err := json.Unmarshal(pod, &p); err != nil {
		return err
	}
	if p.Annotations[annotationAuthentication] != hash {
		return errors.New("the kubelet has not taken the new manifest yet")
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return nil
		}
	}
	return errors.New("its pod is not ready")
}

// write writes a file of the node, readable by root only. It appears whole:
// the kubelet reads its manifests at any time.
func (k kindCluster) write(path string, content []byte) error {
	const tmp = authenticationDir + "/.new"
	cmd := exec.Command("docker", "exec", "-i", k.node(), "sh", "-c",
		"umask 077 && mkdir -p "+authenticationDir+" && cat > "+tmp+" && mv "+tmp+" "+path)
	cmd.Stdin = bytes.NewReader(content)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("writing %s in node %s: %w: %s", path, k.node(), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// reachesProvider checks from the node, where the API server runs, that the
// provider answers and calls itself what the installation calls it.
func (k kindCluster) reachesProvider(issuer, ca string) error {
	address := strings.TrimRight(issuer, "/") + "/.well-known/openid-configuration"
	args := []string{execArg, "-i", k.node(), "curl", "-sS", "--fail", "--max-time", "15"}
	if ca != "" {
		args = append(args, "--cacert", "/dev/stdin")
	}
	cmd := exec.Command("docker", append(args, address)...)
	cmd.Stdin = strings.NewReader(ca)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("the management cluster does not reach the identity provider at %s: %w: %s; check "+
			"--oidc-issuer-url, --oidc-ca-file and the network", address, err, strings.TrimSpace(stderr.String()))
	}
	return checkIssuer(out, issuer)
}

// checkIssuer compares the issuer in the provider's answer with the setting:
// tokens carry the provider's own spelling, and a difference refuses them all.
func checkIssuer(answer []byte, issuer string) error {
	var d struct {
		Issuer string `json:"issuer"`
	}
	if err := json.Unmarshal(answer, &d); err != nil {
		return fmt.Errorf("the identity provider's answer cannot be read: %w", err)
	}
	if d.Issuer != issuer {
		return fmt.Errorf("the identity provider calls itself %q, and --oidc-issuer-url is %q; they must be the same, "+
			"the last slash included", d.Issuer, issuer)
	}
	return nil
}
