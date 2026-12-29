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
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// The etcd of each hosted control plane (internal/controller/hosted.go) is a
// pod with a volume in the kind node. The management cluster's own snapshot
// does not hold it, so a backup takes a snapshot of each, and restore puts
// the data into the volume's directory before any pod can start: an etcd that
// starts empty would give its cluster a new, empty state.
const (
	memberHostedDir = "hosted/"
	hostedEtcdData  = "/var/lib/etcd" // the volume, in the etcd's pod
	hostedEtcdDir   = "data"          // etcd's data directory in the volume
	hostedEtcdUser  = 65532
	hostedEtcdTLS   = "--endpoints=https://localhost:2379 --cacert=/etc/etcd/pki/ca.crt " +
		"--cert=/etc/etcd/pki/server.crt --key=/etc/etcd/pki/server.key"
)

// hostedDatastore is the etcd of one hosted cluster in a backup.
type hostedDatastore struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	// Dir is its volume's directory in the kind node.
	Dir string `json:"dir"`
	// Missing says why the backup has no snapshot of it.
	Missing string `json:"missing,omitempty"`
}

func (h hostedDatastore) String() string { return h.Namespace + "/" + h.Cluster }

// member is the snapshot's name in the archive. Neither a namespace nor what
// follows it can be mistaken for another cluster's: a namespace has no dot.
func (h hostedDatastore) member() string {
	return memberHostedDir + h.Namespace + "." + h.Cluster + ".db"
}

// hostedMemberRE is a snapshot's name in the archive: names of Kubernetes
// objects, so no slash and no leading dot.
var hostedMemberRE = regexp.MustCompile(`^hosted/[a-z0-9]([-a-z0-9]*[a-z0-9])?\.[a-z0-9]([-a-z0-9.]*[a-z0-9])?\.db$`)

// valid refuses what a damaged or forged manifest could make restore run as
// root in the node.
func (h hostedDatastore) valid() error {
	if !hostedMemberRE.MatchString(h.member()) || path.Clean(h.Dir) != h.Dir ||
		!strings.HasPrefix(h.Dir, localVolumesRoot+"/") {
		return fmt.Errorf("the backup names an unusable datastore: %+v", h)
	}
	return nil
}

// hostedVolumesJSONPath prints claim and directory of every volume in the node.
const hostedVolumesJSONPath = "jsonpath={range .items[*]}{.spec.claimRef.namespace} {.spec.claimRef.name} " +
	"{.spec.hostPath.path}{.spec.local.path}{\"\\n\"}{end}"

// hostedDatastores finds the etcds the operator made: labelled StatefulSets
// named <cluster>-etcd, one per line as "<namespace> <cluster> <name>", with
// the volumes from hostedVolumesJSONPath.
func hostedDatastores(sets, volumes string) []hostedDatastore {
	dirs := map[string]string{}
	for l := range strings.SplitSeq(volumes, "\n") {
		if f := strings.Fields(l); len(f) == 3 {
			dirs[f[0]+"/"+f[1]] = path.Clean(f[2])
		}
	}
	var out []hostedDatastore
	for l := range strings.SplitSeq(sets, "\n") {
		f := strings.Fields(l)
		if len(f) != 3 || f[2] != f[1]+"-etcd" {
			continue
		}
		h := hostedDatastore{Namespace: f[0], Cluster: f[1], Dir: dirs[f[0]+"/data-"+f[2]+"-0"]}
		if h.Dir == "" {
			continue // no volume yet, so no data
		}
		out = append(out, h)
	}
	return out
}

// snapshotHosted saves a snapshot of every hosted cluster's etcd into work.
// One that fails does not stop the backup of the others: it is noted in the
// manifest, and the caller reports it once the archive is saved.
func (k kindCluster) snapshotHosted(work string) ([]hostedDatastore, error) {
	sets, err := k.kubectl("get", "statefulsets", "-A", "-l", "kurnik.run/tenant,cluster.x-k8s.io/cluster-name", "-o",
		"jsonpath={range .items[*]}{.metadata.namespace} {.metadata.labels.cluster\\.x-k8s\\.io/cluster-name} "+
			"{.metadata.name}{\"\\n\"}{end}")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(sets) == "" {
		return nil, nil
	}
	volumes, err := k.kubectl("get", "persistentvolumes", "-o", hostedVolumesJSONPath)
	if err != nil {
		return nil, err
	}
	stores := hostedDatastores(sets, volumes)
	for i := range stores {
		h := &stores[i]
		if err := h.valid(); err != nil {
			return nil, err
		}
		if err := k.snapshotDatastore(*h, filepath.Join(work, filepath.FromSlash(h.member()))); err != nil {
			h.Missing = err.Error()
			fmt.Printf("  WARNING: no snapshot of hosted cluster %s: %v\n", h, err)
		}
	}
	return stores, nil
}

func (k kindCluster) snapshotDatastore(h hostedDatastore, dst string) (err error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	const file = "kurnik-snapshot.db"
	defer func() {
		_, _ = k.exec("rm -f " + shellQuote(h.Dir+"/"+file) + " " + shellQuote(h.Dir+"/"+file+".part"))
		if err != nil {
			_ = os.Remove(dst) // half a snapshot is none
		}
	}()
	if _, err := k.kubectl(append([]string{execArg, "-n", h.Namespace, h.Cluster + "-etcd-0", "--", "etcdctl"},
		append(strings.Fields(hostedEtcdTLS), "snapshot", "save", hostedEtcdData+"/"+file)...)...); err != nil {
		return err
	}
	if err := run("docker", "cp", k.node()+":"+h.Dir+"/"+file, dst); err != nil {
		return err
	}
	st, err := os.Stat(dst)
	if err != nil {
		return err
	}
	fmt.Printf("  hosted cluster %s, %d bytes\n", h, st.Size())
	return nil
}

// missingHosted is the error for the datastores a backup does not have.
func missingHosted(stores []hostedDatastore) error {
	var names []string
	for _, h := range stores {
		if h.Missing != "" {
			names = append(names, h.String())
		}
	}
	if len(names) == 0 {
		return nil
	}
	return fmt.Errorf("the backup has no data of the hosted clusters %s (see the warnings above); "+
		"restored from it, they would not start", strings.Join(names, ", "))
}

// restoreHosted puts the datastores of the backup in work into the new node,
// before its control plane knows of the pods that use them. etcdutl runs from
// the node's own etcd image.
func (k kindCluster) restoreHosted(work string, stores []hostedDatastore) error {
	var restore []hostedDatastore
	for _, h := range stores {
		if h.Missing != "" {
			fmt.Printf("  WARNING: hosted cluster %s has no data in this backup and will not start: %s\n", h, h.Missing)
			continue
		}
		if _, err := os.Stat(filepath.Join(work, filepath.FromSlash(h.member()))); err != nil {
			return fmt.Errorf("the backup lists hosted cluster %s but not its data: %w", h, err)
		}
		restore = append(restore, h)
	}
	if len(restore) == 0 {
		return nil
	}
	manifest, err := k.exec("cat " + nodeManifests + "/etcd.yaml")
	if err != nil {
		return err
	}
	e, err := parseEtcdManifest([]byte(manifest))
	if err != nil {
		return err
	}
	// As the operator starts it.
	const peer = "http://127.0.0.1:2380"
	e.name, e.peerURL, e.initialCluster = "etcd-0", peer, "etcd-0="+peer
	for _, h := range restore {
		if _, err := k.exec("mkdir -p " + nodeWork + " && rm -rf " + nodeWork + "/etcd"); err != nil {
			return err
		}
		if err := run("docker", "cp", filepath.Join(work, filepath.FromSlash(h.member())),
			k.node()+":"+nodeWork+"/snapshot.db"); err != nil {
			return err
		}
		if out, err := k.exec(etcdRestoreScript(e)); err != nil {
			return fmt.Errorf("etcdutl snapshot restore of hosted cluster %s: %w\n%s", h, err, out)
		}
		if out, err := k.exec(placeDatastoreScript(h.Dir)); err != nil {
			return fmt.Errorf("the data of hosted cluster %s: %w\n%s", h, err, out)
		}
		fmt.Printf("  hosted cluster %s restored\n", h)
	}
	return nil
}

// placeDatastoreScript moves the restored data into the volume's directory,
// with the mode the provisioner gives that and the etcd's user as the owner.
func placeDatastoreScript(dir string) string {
	return fmt.Sprintf("set -e; mkdir -p %[1]s; chmod 0777 %[1]s; rm -rf %[1]s/%[2]s; mv %[3]s/etcd %[1]s/%[2]s; "+
		"chown -R %[4]d:%[4]d %[1]s/%[2]s; rm -f %[3]s/snapshot.db", shellQuote(dir), hostedEtcdDir, nodeWork, hostedEtcdUser)
}

// checkHosted refuses a manifest whose datastores do not fit the archive.
func checkHosted(m backupManifest) error {
	listed := map[string]bool{}
	for _, h := range m.Hosted {
		if err := h.valid(); err != nil {
			return err
		}
		listed[h.member()] = h.Missing == ""
		if _, ok := m.SHA256[h.member()]; ok != (h.Missing == "") {
			return fmt.Errorf("the backup's manifest and its data of hosted cluster %s do not agree", h)
		}
	}
	for name := range m.SHA256 {
		if strings.HasPrefix(name, memberHostedDir) && !listed[name] {
			return errors.New(name + " in the backup belongs to no hosted cluster of its manifest")
		}
	}
	return nil
}
