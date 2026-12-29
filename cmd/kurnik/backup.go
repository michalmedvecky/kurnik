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
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

// Paths inside the kind node.
const (
	nodePKI       = "/etc/kubernetes/pki"
	nodeManifests = "/etc/kubernetes/manifests"
	nodeEtcdData  = "/var/lib/etcd"
	// nodeWork is where backup and restore put files in the node. It is
	// under /var/lib so that the etcd image run by restore sees it.
	nodeWork = "/var/lib/kurnik-backup"
)

// controlPlaneManifests are the static pods restore stops while it swaps
// etcd's data.
var controlPlaneManifests = []string{"kube-apiserver.yaml", "kube-controller-manager.yaml",
	"kube-scheduler.yaml", "etcd.yaml"}

// inventoryGroups are the API groups whose objects restore checks by UID:
// kurnik's own and Cluster API's (core, bootstrap, control plane,
// infrastructure, add-ons, ...).
var inventoryGroups = []string{".kurnik.run", ".cluster.x-k8s.io"}

type backupOptions struct {
	config         string
	kindName       string
	to             string
	recipients     multiFlag
	recipientFiles multiFlag
	keep           int
	s3             siteS3
}

// multiFlag is a flag that may be given more than once.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func s3Flags(f *flag.FlagSet, s *siteS3) {
	f.StringVar(&s.endpoint, "s3-endpoint", "", "for s3:// locations: the store's host[:port]")
	f.StringVar(&s.region, "s3-region", "", "for s3:// locations: the region (default us-east-1)")
	f.StringVar(&s.credentialsFile, "s3-credentials-file", "",
		"for s3:// locations: file with one line access-key:secret-key")
	f.StringVar(&s.caFile, "s3-ca-file", "",
		"for s3:// locations: PEM file with the CA that signed the store's certificate, if it is not a public one")
	f.BoolVar(&s.insecure, "s3-insecure", false, "for s3:// locations: plain HTTP (testing only)")
}

func runBackup(args []string) error {
	o := backupOptions{}
	flags := flag.NewFlagSet(cmdBackup, flag.ContinueOnError)
	flags.StringVar(&o.config, "config", "", "JSON file with the options below (to, keep, recipientsFile, "+
		"kindCluster, s3: endpoint, region, credentialsFile, caFile, insecure); options given on the command line win")
	flags.StringVar(&o.kindName, "kind-cluster", "kurnik", "name of the local kind cluster")
	flags.StringVar(&o.to, "to", "", "where the archive goes: s3://bucket[/prefix] or a directory (required)")
	flags.Var(&o.recipients, "recipient", "age public key (age1...) to encrypt to; may be repeated")
	flags.Var(&o.recipientFiles, "recipients-file", "file with age public keys, one per line; may be repeated")
	flags.IntVar(&o.keep, "keep", 0, "keep only the newest N archives of this installation there (0: keep all)")
	s3Flags(flags, &o.s3)
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik backup --to LOCATION --recipient KEY [options]\n\n"+
			"Saves the management cluster: an etcd snapshot, the cluster's CA and an inventory of the\n"+
			"kurnik and Cluster API objects, in one archive encrypted with age. The archive holds every\n"+
			"tenant's Proxmox token; keep the age private key away from the management cluster.\n"+
			"See docs/backup.md.\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if o.config != "" {
		set := map[string]bool{}
		flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
		if err := o.loadConfig(set); err != nil {
			return err
		}
	}
	if o.to == "" {
		return errors.New("--to is required: s3://bucket[/prefix] or a directory off this host")
	}
	if o.keep < 0 {
		return errors.New("--keep must be 0 or more")
	}
	return o.run()
}

// backupConfig is the file --config reads; the appliance's setup wizard
// writes it and the kurnik-backup timer uses it.
type backupConfig struct {
	To             string          `json:"to"`
	Keep           int             `json:"keep,omitempty"`
	RecipientsFile string          `json:"recipientsFile"`
	KindCluster    string          `json:"kindCluster,omitempty"`
	S3             *backupS3Config `json:"s3,omitempty"`
}

type backupS3Config struct {
	Endpoint        string `json:"endpoint"`
	Region          string `json:"region,omitempty"`
	CredentialsFile string `json:"credentialsFile"`
	CAFile          string `json:"caFile,omitempty"`
	Insecure        bool   `json:"insecure,omitempty"`
}

// loadConfig fills the options not set on the command line from --config.
func (o *backupOptions) loadConfig(set map[string]bool) error {
	b, err := os.ReadFile(o.config)
	if err != nil {
		return err
	}
	var c backupConfig
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return fmt.Errorf("%s: %w", o.config, err)
	}
	if !set["to"] {
		o.to = c.To
		// The wizard accepted this directory because it was on a network
		// share. After an upgrade or a failed mount it is a plain folder on
		// the appliance's own disk: refuse rather than keep backups that do
		// not survive the appliance.
		if err := requireNetworkShare(c.To); err != nil {
			return fmt.Errorf("%s: %w", o.config, err)
		}
	}
	if !set["keep"] {
		o.keep = c.Keep
	}
	if !set["kind-cluster"] && c.KindCluster != "" {
		o.kindName = c.KindCluster
	}
	if !set["recipients-file"] && !set["recipient"] && c.RecipientsFile != "" {
		o.recipientFiles = multiFlag{c.RecipientsFile}
	}
	if c.S3 != nil {
		if !set["s3-endpoint"] {
			o.s3.endpoint = c.S3.Endpoint
		}
		if !set["s3-region"] {
			o.s3.region = c.S3.Region
		}
		if !set["s3-credentials-file"] {
			o.s3.credentialsFile = c.S3.CredentialsFile
		}
		if !set["s3-ca-file"] {
			o.s3.caFile = c.S3.CAFile
		}
		if !set["s3-insecure"] {
			o.s3.insecure = c.S3.Insecure
		}
	}
	return nil
}

// requireNetworkShare refuses a directory location that is not on a
// mounted network share; s3:// locations, and an empty one (refused later),
// pass.
func requireNetworkShare(to string) error {
	if to == "" || strings.HasPrefix(to, "s3://") {
		return nil
	}
	network, err := isNetworkFS(to)
	if err != nil {
		return fmt.Errorf("%s: %w; mount the backup share, then run again "+
			"(on the appliance: systemctl start kurnik-backup.service)", to, err)
	}
	if !network {
		return fmt.Errorf("%s is not on a network share (is the share mounted?); backups there would not "+
			"survive the appliance: mount the share, then run again "+
			"(on the appliance: systemctl start kurnik-backup.service)", to)
	}
	return nil
}

func (o backupOptions) run() error {
	recipients, err := readRecipients(o.recipients, o.recipientFiles)
	if err != nil {
		return err
	}
	if len(recipients) == 0 {
		return errors.New("a backup is always encrypted: give --recipient age1... or --recipients-file " +
			"(make a key pair with age-keygen, away from this host)")
	}
	store, err := openStore(o.to, o.s3)
	if err != nil {
		return err
	}
	if err := needTools("docker", "kind", "kubectl"); err != nil {
		return err
	}
	k := kindCluster(o.kindName)
	if err := k.mustExist(); err != nil {
		return err
	}

	work, err := os.MkdirTemp("", "kurnik-backup-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()

	m := backupManifest{KurnikVersion: version, Created: time.Now().UTC(), KindCluster: o.kindName}
	step("Management cluster (kind %q)", o.kindName)
	if m.InstallationID, err = k.installationID(); err != nil {
		return err
	}
	if m.NodeImage, err = k.nodeImage(); err != nil {
		return err
	}
	if m.HostedPorts, err = k.publishesHosted(); err != nil {
		return err
	}
	if m.KubernetesVersion, err = k.serverVersion(); err != nil {
		return err
	}
	if m.Images, err = k.podImages(); err != nil {
		return err
	}
	if m.UnreadyPods, err = k.unreadyPods(); err != nil {
		return err
	}
	if len(m.UnreadyPods) > 0 {
		fmt.Printf("  not running and ready now, restore will not wait for them: %s\n",
			strings.Join(m.UnreadyPods, ", "))
	}
	inv, err := k.inventory()
	if err != nil {
		return err
	}
	fmt.Printf("  installation %s, Kubernetes %s, %d kurnik and Cluster API objects\n",
		noneIfEmpty(m.InstallationID), m.KubernetesVersion, len(inv))
	b, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(work, memberInventory), b, 0o600); err != nil {
		return err
	}

	step("etcd snapshot and the cluster's CA")
	if err := k.snapshot(filepath.Join(work, filepath.FromSlash(memberSnapshot))); err != nil {
		return err
	}
	if err := k.copyPKI(filepath.Join(work, "pki")); err != nil {
		return err
	}
	if m.Hosted, err = k.snapshotHosted(work); err != nil {
		return fmt.Errorf("the datastores of hosted clusters: %w", err)
	}

	step("Encrypted archive to %s", store)
	var buf bytes.Buffer
	if err := writeArchive(&buf, work, m, recipients); err != nil {
		return err
	}
	name := archiveName(m)
	if err := store.put(name, buf.Bytes()); err != nil {
		return fmt.Errorf("could not write %s to %s: %w", name, store, err)
	}
	fmt.Printf("  %s (%d bytes)\n", name, buf.Len())
	if err := missingHosted(m.Hosted); err != nil {
		// Before --keep deletes archives that may still have that data.
		return fmt.Errorf("the archive is saved, old ones are kept: %w", err)
	}
	if o.keep > 0 {
		names, err := store.list()
		if err != nil {
			return fmt.Errorf("the archive is saved, but the old ones could not be listed: %w", err)
		}
		for _, old := range expired(names, archivePrefix(m), o.keep) {
			if err := store.remove(old); err != nil {
				return fmt.Errorf("the archive is saved, but %s could not be deleted: %w", old, err)
			}
			fmt.Printf("  deleted %s (--keep %d)\n", old, o.keep)
		}
	}
	return nil
}

type restoreOptions struct {
	kindName string
	from     string
	identity string
	pkiDir   string
	yes      bool
	// hosted publishes the ports of hosted clusters, also when the backed-up
	// cluster did not.
	hosted  bool
	timeout time.Duration
	s3      siteS3
}

func runRestore(args []string) error {
	o := restoreOptions{}
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.StringVar(&o.from, "from", "", "an archive (file or s3://bucket/prefix/name), or a directory or "+
		"s3://bucket/prefix/ to take the newest archive there (required)")
	flags.StringVar(&o.identity, "identity", "", "file with the age private key (required)")
	flags.StringVar(&o.pkiDir, "pki-dir", "", "directory that keeps the restored cluster's CA, mounted into "+
		"its node (default ~/.kurnik/<kind cluster>/pki)")
	flags.BoolVar(&o.hosted, "hosted", false,
		"publish the ports kurnik init --hosted needs, when the backed-up cluster was made without them")
	flags.BoolVar(&o.yes, "yes", false, "the old management cluster is switched off for good; restore")
	flags.DurationVar(&o.timeout, "timeout", 15*time.Minute, "how long to wait for the restored cluster")
	s3Flags(flags, &o.s3)
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik restore --from ARCHIVE --identity KEYFILE --yes [options]\n\n"+
			"Makes the management cluster again from a kurnik backup: a new kind cluster with the old CA,\n"+
			"the etcd snapshot restored into it, then a check of every kurnik and Cluster API object.\n"+
			"Never run it while the old management cluster still runs: two would fight over the same\n"+
			"Proxmox objects. See docs/backup.md.\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if o.from == "" || o.identity == "" {
		return errors.New("--from and --identity are required")
	}
	return o.run()
}

// openArchive reads the archive --from names.
func (o restoreOptions) openArchive() (string, []byte, error) {
	loc, name := o.from, ""
	if strings.HasPrefix(loc, "s3://") {
		if strings.HasSuffix(loc, ".tar.gz.age") {
			loc, name = path.Split(loc)
		}
	} else if st, err := os.Stat(loc); err == nil && !st.IsDir() {
		loc, name = filepath.Split(loc)
		if loc == "" {
			loc = "."
		}
	}
	store, err := openStore(loc, o.s3)
	if err != nil {
		return "", nil, err
	}
	if name == "" {
		names, err := store.list()
		if err != nil {
			return "", nil, fmt.Errorf("cannot list %s: %w", store, err)
		}
		if name, err = newestArchive(names); err != nil {
			return "", nil, fmt.Errorf("%s: %w", store, err)
		}
	}
	b, err := store.get(name)
	if err != nil {
		return "", nil, fmt.Errorf("cannot read %s from %s: %w", name, store, err)
	}
	return name, b, nil
}

func (o restoreOptions) run() error {
	identities, err := readIdentities(o.identity)
	if err != nil {
		return err
	}
	if err := needTools("docker", "kind", "kubectl"); err != nil {
		return err
	}
	name, b, err := o.openArchive()
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "kurnik-restore-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	m, err := readArchive(bytes.NewReader(b), work, identities)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	// The same name: the node's name is in the snapshot, with every pod
	// bound to it.
	o.kindName = m.KindCluster
	ago := time.Since(m.Created).Round(time.Minute)
	step("Backup %s", name)
	sum := sha256.Sum256(b)
	fmt.Printf("  SHA-256 %s\n", hex.EncodeToString(sum[:]))
	fmt.Printf("  installation %s, taken %s (%s ago) by kurnik %s, Kubernetes %s\n", noneIfEmpty(m.InstallationID),
		m.Created.Format(time.RFC3339), ago, m.KurnikVersion, m.KubernetesVersion)
	if m.KurnikVersion != version {
		return fmt.Errorf("the backup was taken by kurnik %s; restore it with that version (this is %s), "+
			"then upgrade", m.KurnikVersion, version)
	}
	if !o.yes {
		fmt.Printf("\n  Before restoring, make sure that:\n" +
			"  - the old management cluster is switched off for good (its VM stopped, or its kind cluster\n" +
			"    deleted): two management clusters would fight over the same Proxmox objects;\n" +
			"  - this host reaches the Proxmox API and the tenant networks, as the old one did;\n" +
			"  - the archive is one you took: compare its SHA-256 above with your backup's log.\n" +
			"  Proxmox may have changed since the backup: VMs made after it are unknown to the restored\n" +
			"  cluster, and a tenant token rotated after it no longer works (docs/backup.md).\n\n" +
			"  Run again with --yes to restore.\n")
		return nil
	}
	k := kindCluster(o.kindName)
	if out, _ := output("kind", "get", "clusters"); containsLine(out, o.kindName) {
		return fmt.Errorf("a kind cluster %q exists already; restore makes a new one. Delete it first "+
			"(kind delete cluster --name %s) if it is not needed", o.kindName, o.kindName)
	}
	if o.pkiDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		o.pkiDir = filepath.Join(home, ".kurnik", o.kindName, "pki")
	}
	if err := placePKI(filepath.Join(work, "pki"), o.pkiDir); err != nil {
		return err
	}

	step("New kind cluster %q with the backed-up CA", o.kindName)
	images := localImages(m.Images)
	if err := createKindFrom(o.kindName, m.NodeImage, o.pkiDir, o.hosted || m.HostedPorts); err != nil {
		return err
	}
	for _, img := range images {
		if err := run("kind", "load", "docker-image", flagName, o.kindName, img); err != nil {
			return err
		}
	}

	if len(m.Hosted) > 0 {
		step("Datastores of hosted clusters")
		if err := k.restoreHosted(work, m.Hosted); err != nil {
			return restoreStopped(err, o)
		}
	}
	step("etcd from the snapshot")
	if err := k.restoreSnapshot(filepath.Join(work, filepath.FromSlash(memberSnapshot)), o.timeout); err != nil {
		return restoreStopped(err, o)
	}

	step("Controllers of the restored cluster")
	// From here the objects are back: what fails is reported with the rest,
	// not instead of it.
	notReady := k.remakeVolumes(m.Hosted)
	if notReady == nil {
		notReady = k.remakeBucket(o.timeout)
	}
	if err := k.waitReady(o.timeout, m.UnreadyPods); err != nil {
		notReady = errors.Join(notReady, err)
	}
	if err := k.signInRestored(); err != nil {
		notReady = errors.Join(notReady, fmt.Errorf("sign-in to the web console: %w", err))
	}
	if notReady != nil {
		fmt.Printf("  WARNING: %v\n", notReady)
	}
	var want []inventoryItem
	ib, err := os.ReadFile(filepath.Join(work, memberInventory))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(ib, &want); err != nil {
		return err
	}
	have, err := k.inventory()
	if err != nil {
		return err
	}
	if missing := missingItems(want, have); len(missing) > 0 {
		var s []string
		for _, i := range missing {
			s = append(s, i.String())
		}
		return fmt.Errorf("%d of %d objects of the backup are missing after the restore: %s",
			len(missing), len(want), strings.Join(s, ", "))
	}
	fmt.Printf("  all %d kurnik and Cluster API objects are back with their UIDs\n", len(want))
	if notReady != nil {
		return fmt.Errorf("the objects are restored, but the cluster is not ready: %w; look at "+
			"kubectl --context kind-%s get pods -A", notReady, o.kindName)
	}
	fmt.Printf("\nThe management cluster is restored (kubectl context kind-%s). It keeps its CA in %s;\n"+
		"keep that directory as long as the cluster runs. Check the tenants and clusters with\n"+
		"kubectl get tenants,clusters -A, and take a new backup.\n", o.kindName, o.pkiDir)
	return nil
}

// restoreStopped says how to start over.
func restoreStopped(err error, o restoreOptions) error {
	return fmt.Errorf("%w\n\nThe restore stopped halfway. To try again: kind delete cluster --name %s; "+
		"sudo rm -rf %s", err, o.kindName, shellQuote(o.pkiDir))
}

// placePKI writes the backed-up CA into dir, which must be empty or new.
func placePKI(from, dir string) error {
	if es, err := os.ReadDir(dir); err == nil && len(es) > 0 {
		return fmt.Errorf("%s is not empty; it may hold the CA of another cluster. Move it away or give "+
			"--pki-dir", dir)
	}
	for _, f := range pkiFiles {
		b, err := os.ReadFile(filepath.Join(from, filepath.FromSlash(f)))
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			return err
		}
	}
	return os.Chmod(dir, 0o700)
}

// restoreKindConfig is the kind configuration of kurnik init with the
// CA directory mounted where kubeadm looks for it.
func restoreKindConfig(pkiDir string, hosted bool) []byte {
	return fmt.Appendf(kindConfig(hosted), "  extraMounts:\n  - hostPath: %q\n    containerPath: %s\n",
		pkiDir, nodePKI)
}

func createKindFrom(name, image, pkiDir string, hosted bool) error {
	cfg, err := os.CreateTemp("", "kind-*.yaml")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(cfg.Name()) }()
	if _, err := cfg.Write(restoreKindConfig(pkiDir, hosted)); err != nil {
		return err
	}
	_ = cfg.Close()
	return run("kind", kindCreateArgs(name, image, cfg.Name())...)
}

// localImages picks the images present in the local Docker: restore loads
// them into the new node, so an offline host or a development build works.
// Others are pulled as usual.
func localImages(images []string) []string {
	var out []string
	for _, img := range images {
		if exec.Command("docker", "image", "inspect", img).Run() == nil {
			out = append(out, img)
		}
	}
	return out
}

func needTools(tools ...string) error {
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s is not on PATH; install it first", tool)
		}
	}
	return nil
}

func noneIfEmpty(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// kindCluster reaches a kind management cluster: kubectl through its
// context, the node through docker.
type kindCluster string

func (k kindCluster) context() string { return "kind-" + string(k) }
func (k kindCluster) node() string    { return string(k) + "-control-plane" }

func (k kindCluster) kubectl(args ...string) (string, error) {
	cmd := exec.Command("kubectl", append([]string{flagContext, k.context()}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("kubectl %s: %w: %s", strings.Join(args, " "), err,
			strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// exec runs a shell command in the node.
func (k kindCluster) exec(script string) (string, error) {
	cmd := exec.Command("docker", "exec", k.node(), "sh", "-c", script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("in node %s: %s: %w: %s", k.node(), script, err,
			strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func (k kindCluster) mustExist() error {
	out, _ := output("kind", "get", "clusters")
	if !containsLine(out, string(k)) {
		return fmt.Errorf("there is no kind cluster %q here; give --kind-cluster", string(k))
	}
	return nil
}

func (k kindCluster) installationID() (string, error) {
	out, err := k.kubectl("get", "configmap", "-n", "kurnik-system", "kurnik-installation",
		"--ignore-not-found", "-o", "jsonpath={.data.id}")
	return strings.TrimSpace(out), err
}

func (k kindCluster) nodeImage() (string, error) {
	out, err := output("docker", "inspect", "--format", "{{.Config.Image}}", k.node())
	if err != nil {
		return "", fmt.Errorf("cannot inspect the node container %s: %w", k.node(), err)
	}
	return strings.TrimSpace(out), nil
}

func (k kindCluster) serverVersion() (string, error) {
	out, err := k.kubectl("version", "-o", "json")
	if err != nil {
		return "", err
	}
	var v struct {
		ServerVersion struct {
			GitVersion string `json:"gitVersion"`
		} `json:"serverVersion"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return "", err
	}
	return v.ServerVersion.GitVersion, nil
}

// podImages lists the images of every pod, for restore to load those it
// finds locally.
func (k kindCluster) podImages() ([]string, error) {
	out, err := k.kubectl("get", "pods", "-A", "-o",
		"jsonpath={range .items[*]}{range .spec.initContainers[*]}{.image}{\"\\n\"}{end}"+
			"{range .spec.containers[*]}{.image}{\"\\n\"}{end}{end}")
	if err != nil {
		return nil, err
	}
	var imgs []string
	for l := range strings.SplitSeq(out, "\n") {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(imgs, l) {
			imgs = append(imgs, l)
		}
	}
	slices.Sort(imgs)
	return imgs, nil
}

// unreadyPods lists the pods that are not finished and not running and
// ready.
func (k kindCluster) unreadyPods() ([]string, error) {
	pods, err := k.kubectl("get", "pods", "-A", "-o", podStateJSONPath)
	if err != nil {
		return nil, err
	}
	// Containers count as live here: only readiness matters.
	var ids []string
	for l := range strings.SplitSeq(pods, "\n") {
		if f := strings.Split(l, "\t"); len(f) == 4 {
			for id := range strings.SplitSeq(strings.TrimSuffix(f[3], ","), ",") {
				_, short, _ := strings.Cut(id, "://")
				ids = append(ids, short)
			}
		}
	}
	return podsNotBack(pods, strings.Join(ids, "\n")), nil
}

// inventoryLeavesOut is the list of what is in the store of backups. The
// operator keeps it equal to the store, so after a restore it may rightly
// differ: the bundled store starts empty, a site's own has newer snapshots.
const inventoryLeavesOut = "etcdsnapshots.kurnik.run"

// inventoryResources picks, from `kubectl api-resources -o name`, the
// resources of inventoryGroups without inventoryLeavesOut.
func inventoryResources(apiResources string) []string {
	var out []string
	for r := range strings.SplitSeq(apiResources, "\n") {
		r = strings.TrimSpace(r)
		for _, g := range inventoryGroups {
			if strings.HasSuffix(r, g) && r != inventoryLeavesOut {
				out = append(out, r)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

// inventory lists the objects of inventoryGroups with their UIDs.
func (k kindCluster) inventory() ([]inventoryItem, error) {
	out, err := k.kubectl("api-resources", "--verbs=list", "-o", "name")
	if err != nil {
		return nil, err
	}
	resources := inventoryResources(out)
	if len(resources) == 0 {
		return []inventoryItem{}, nil
	}
	out, err = k.kubectl("get", strings.Join(resources, ","), "-A", "-o",
		"jsonpath={range .items[*]}{.kind}{\"\\t\"}{.apiVersion}{\"\\t\"}{.metadata.namespace}{\"\\t\"}"+
			"{.metadata.name}{\"\\t\"}{.metadata.uid}{\"\\n\"}{end}")
	if err != nil {
		return nil, err
	}
	return parseInventory(out), nil
}

func parseInventory(out string) []inventoryItem {
	items := []inventoryItem{}
	for l := range strings.SplitSeq(out, "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 5 || f[3] == "" {
			continue
		}
		group, _, _ := strings.Cut(f[1], "/")
		items = append(items, inventoryItem{Resource: f[0] + "." + group, Namespace: f[2], Name: f[3], UID: f[4]})
	}
	slices.SortFunc(items, func(a, b inventoryItem) int {
		return strings.Compare(a.String(), b.String())
	})
	return items
}

// etcdPod is what restore needs from the node's etcd static pod.
type etcdPod struct {
	image, name, initialCluster, peerURL string
}

// parseEtcdManifest reads the etcd static pod manifest that kubeadm wrote.
func parseEtcdManifest(b []byte) (etcdPod, error) {
	var pod struct {
		Spec struct {
			Containers []struct {
				Image   string   `json:"image"`
				Command []string `json:"command"`
			} `json:"containers"`
		} `json:"spec"`
	}
	var e etcdPod
	if err := yaml.Unmarshal(b, &pod); err != nil {
		return e, err
	}
	if len(pod.Spec.Containers) != 1 {
		return e, errors.New("the etcd manifest does not have one container")
	}
	c := pod.Spec.Containers[0]
	e.image = c.Image
	for _, a := range c.Command {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			continue
		}
		switch k {
		case flagName:
			e.name = v
		case "--initial-cluster":
			e.initialCluster = v
		case "--initial-advertise-peer-urls":
			e.peerURL = v
		}
	}
	if e.image == "" || e.name == "" || e.initialCluster == "" || e.peerURL == "" {
		return e, fmt.Errorf("the etcd manifest lacks image, --name, --initial-cluster or "+
			"--initial-advertise-peer-urls: %+v", e)
	}
	return e, nil
}

const etcdctlTLS = "--endpoints=https://127.0.0.1:2379 --cacert=" + nodePKI + "/etcd/ca.crt " +
	"--cert=" + nodePKI + "/etcd/healthcheck-client.crt --key=" + nodePKI + "/etcd/healthcheck-client.key"

// snapshot saves an etcd snapshot through the etcd pod and copies it out.
func (k kindCluster) snapshot(dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	inNode := nodeEtcdData + "/kurnik-snapshot.db"
	_, err := k.kubectl(append([]string{execArg, "-n", "kube-system", "etcd-" + k.node(), "--", "etcdctl"},
		append(strings.Fields(etcdctlTLS), "snapshot", "save", inNode)...)...)
	if err != nil {
		return fmt.Errorf("etcd snapshot: %w", err)
	}
	defer func() { _, _ = k.exec("rm -f " + inNode) }()
	if err := run("docker", "cp", k.node()+":"+inNode, dst); err != nil {
		return err
	}
	st, err := os.Stat(dst)
	if err != nil {
		return err
	}
	fmt.Printf("  etcd snapshot, %d bytes\n", st.Size())
	return nil
}

// copyPKI copies the CA material out of the node.
func (k kindCluster) copyPKI(dir string) error {
	for _, f := range pkiFiles {
		dst := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		out, err := k.exec("cat " + nodePKI + "/" + f)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte(out), 0o600); err != nil {
			return err
		}
	}
	fmt.Printf("  CA: %s\n", strings.Join(pkiFiles, ", "))
	return nil
}

// restoreSnapshot stops the control plane, replaces etcd's data with the
// snapshot, restored by etcdutl from the node's own etcd image (no
// network needed), and starts the control plane and the kubelet again.
// The revision is bumped and marked compacted, so that every watch that
// survived (the kubelet's, kube-proxy's) relists instead of missing
// events (etcd's guidance for restoring under Kubernetes).
func (k kindCluster) restoreSnapshot(snapshot string, timeout time.Duration) (err error) {
	manifest, err := k.exec("cat " + nodeManifests + "/etcd.yaml")
	if err != nil {
		return err
	}
	e, err := parseEtcdManifest([]byte(manifest))
	if err != nil {
		return err
	}
	stopped := nodeWork + "/manifests"
	if _, err := k.exec("mkdir -p " + stopped + " && rm -rf " + nodeWork + "/etcd"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			// Put back whatever is still stopped, so the node is not left
			// without its control plane.
			for _, f := range controlPlaneManifests {
				_, _ = k.exec("test -e " + stopped + "/" + f + " && mv " + stopped + "/" + f + " " + nodeManifests + "/")
			}
		}
	}()
	for _, f := range controlPlaneManifests {
		if _, err := k.exec("mv " + nodeManifests + "/" + f + " " + stopped + "/"); err != nil {
			return err
		}
	}
	fmt.Println("  control plane stopped")
	if err := k.waitNoContainers([]string{"etcd", "kube-apiserver"}, 3*time.Minute); err != nil {
		return err
	}
	if err := run("docker", "cp", snapshot, k.node()+":"+nodeWork+"/snapshot.db"); err != nil {
		return err
	}
	if out, err := k.exec(etcdRestoreScript(e)); err != nil {
		return fmt.Errorf("etcdutl snapshot restore: %w\n%s", err, out)
	}
	swap := fmt.Sprintf("rm -rf %[1]s/member && mv %[2]s/etcd/member %[1]s/member && rm -rf %[2]s/etcd %[2]s/snapshot.db",
		nodeEtcdData, nodeWork)
	if _, err := k.exec(swap); err != nil {
		return err
	}
	fmt.Println("  snapshot restored into", nodeEtcdData)
	for _, f := range controlPlaneManifests {
		if _, err := k.exec("mv " + stopped + "/" + f + " " + nodeManifests + "/"); err != nil {
			return err
		}
	}
	if _, err := k.exec("systemctl restart kubelet"); err != nil {
		return err
	}
	fmt.Println("  control plane and kubelet started")
	deadline := time.Now().Add(timeout)
	for {
		if _, err := k.kubectl("get", "--raw", "/readyz"); err == nil {
			return nil
		} else if time.Now().After(deadline) {
			return fmt.Errorf("the API server is not ready %s after the restore: %w", timeout, err)
		}
		time.Sleep(5 * time.Second)
	}
}

// etcdRestoreScript runs etcdutl from the node's etcd image through
// containerd, with the snapshotter the node's containerd uses. A container
// left by an earlier attempt is removed first.
func etcdRestoreScript(e etcdPod) string {
	return fmt.Sprintf("ctr -n k8s.io task kill -s KILL kurnik-etcd-restore >/dev/null 2>&1; "+
		"ctr -n k8s.io container rm kurnik-etcd-restore >/dev/null 2>&1; "+
		"sn=$(sed -n 's/^ *snapshotter *= *\"\\(.*\\)\"/\\1/p' /etc/containerd/config.toml | head -n1); "+
		"ctr -n k8s.io run --rm --snapshotter \"${sn:-overlayfs}\" "+
		"--mount type=bind,src=%[1]s,dst=%[1]s,options=rbind:rw "+
		"%[2]s kurnik-etcd-restore etcdutl snapshot restore %[1]s/snapshot.db --name %[3]s "+
		"--initial-cluster %[4]s --initial-advertise-peer-urls %[5]s --data-dir %[1]s/etcd "+
		"--bump-revision 1000000000 --mark-compacted",
		nodeWork, shellQuote(e.image), shellQuote(e.name), shellQuote(e.initialCluster), shellQuote(e.peerURL))
}

func (k kindCluster) waitNoContainers(names []string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		running := false
		for _, n := range names {
			out, err := k.exec("crictl ps -q --name '^" + n + "$'")
			if err != nil {
				return err
			}
			if strings.TrimSpace(out) != "" {
				running = true
			}
		}
		if !running {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s still run %s after their manifests were moved away", strings.Join(names, ", "),
				timeout)
		}
		time.Sleep(2 * time.Second)
	}
}

// localVolumesJSONPath prints the directory of every volume kept in the kind
// node, by kind's default StorageClass (hostPath or local, by its version).
const localVolumesJSONPath = "jsonpath={range .items[*]}{.spec.hostPath.path}{.spec.local.path}{\"\\n\"}{end}"

// localVolumesRoot is where kind's local-path provisioner keeps volumes.
const localVolumesRoot = "/var/local-path-provisioner"

// remakeVolumes makes the directories of the volumes that lived in the old
// node. Their data is gone, but the snapshot has them bound, so the
// provisioner does not make them again, and the kubelet makes a missing one
// for root only: a pod that runs as another user cannot write there.
func (k kindCluster) remakeVolumes(hosted []hostedDatastore) error {
	var out string
	err := retry(time.Minute, func() (err error) {
		// The API server has only just answered for the first time.
		out, err = k.kubectl("get", "persistentvolumes", "-o", localVolumesJSONPath)
		return err
	})
	if err != nil {
		return err
	}
	dirs := localVolumeDirs(out, hosted)
	if len(dirs) == 0 {
		return nil
	}
	// The mode the provisioner gives them.
	args := strings.Join(dirs, " ")
	if _, err := k.exec("mkdir -p " + args + " && chmod 0777 " + args); err != nil {
		return err
	}
	fmt.Printf("  %d volumes of the management cluster start empty: backups do not hold their data\n", len(dirs))
	return nil
}

// retry runs f until it succeeds or the time is over, and returns its last
// error.
func retry(timeout time.Duration, f func() error) error {
	deadline := time.Now().Add(timeout)
	for {
		err := f()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(2 * time.Second)
	}
}

// localVolumeDirs returns the shell-quoted directories below
// localVolumesRoot from localVolumesJSONPath's output, without those of hosted
// clusters: they have their data back, or must not start without it.
func localVolumeDirs(out string, hosted []hostedDatastore) []string {
	var dirs []string
	for l := range strings.SplitSeq(out, "\n") {
		if d := path.Clean(strings.TrimSpace(l)); strings.HasPrefix(d, localVolumesRoot+"/") &&
			!slices.ContainsFunc(hosted, func(h hostedDatastore) bool { return h.Dir == d }) {
			dirs = append(dirs, shellQuote(d))
		}
	}
	return dirs
}

// bucketRestoreWait is how long restore tries to make the bucket: the new
// node pulls SeaweedFS's image first, and the pod may have crashed a few
// times before its volume was made.
const bucketRestoreWait = 8 * time.Minute

// remakeBucket makes Mimir's bucket again in the bundled object store,
// which starts empty; Mimir does not run without it. It does nothing
// without the bundled store.
func (k kindCluster) remakeBucket(timeout time.Duration) error {
	var out string
	err := retry(time.Minute, func() (err error) {
		out, err = k.kubectl("get", "deployment", "-A", "--field-selector", "metadata.name=seaweedfs",
			"-o", "jsonpath={.items[*].metadata.namespace}")
		return err
	})
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(out), monitoringNS) {
		return nil
	}
	fmt.Println("  waiting for managed monitoring's object store, to make its bucket again")
	if err := createBuckets(k.context(), min(timeout, bucketRestoreWait)); err != nil {
		return fmt.Errorf("%w; managed monitoring does not run without it: run kurnik init again once the store runs", err)
	}
	fmt.Println("  managed monitoring starts with an empty object store: earlier metrics, the tenants' own alert\n" +
		"  rules and the backups of clusters' etcd in it are gone")
	return nil
}

// waitReady waits for the node, for every pod to run again in the new
// node, and for every Deployment. The restored objects still carry the
// old status, so a pod counts only once its containers are ones the new
// node runs.
func (k kindCluster) waitReady(timeout time.Duration, skip []string) error {
	t := fmt.Sprintf("--timeout=%ds", int(timeout.Seconds()))
	if _, err := k.kubectl("wait", "--for=condition=Ready", "node", k.node(), t); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		pods, err := k.kubectl("get", "pods", "-A", "-o", podStateJSONPath)
		if err != nil {
			return err
		}
		ids, err := k.exec("crictl ps -q --no-trunc")
		if err != nil {
			return err
		}
		waiting := slices.DeleteFunc(podsNotBack(pods, ids), func(p string) bool { return slices.Contains(skip, p) })
		if len(waiting) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d pods that ran at backup time do not run again %s after the restore: %s",
				len(waiting), timeout, strings.Join(waiting, ", "))
		}
		time.Sleep(5 * time.Second)
	}
	if _, err := k.kubectl("wait", "--for=condition=Available", "deployment", "--all", "-A", t); err != nil {
		return fmt.Errorf("not every Deployment became available after the restore: %w", err)
	}
	fmt.Println("  node and Deployments ready")
	return nil
}

// podStateJSONPath prints, per pod: namespace/name, phase, the ready
// flags and the container IDs of its containers.
const podStateJSONPath = "jsonpath={range .items[*]}{.metadata.namespace}/{.metadata.name}{\"\\t\"}" +
	"{.status.phase}{\"\\t\"}{range .status.containerStatuses[*]}{.ready},{end}{\"\\t\"}" +
	"{range .status.containerStatuses[*]}{.containerID},{end}{\"\\n\"}{end}"

// podsNotBack lists the pods that are not finished and not yet ready with
// containers from running (crictl ps -q --no-trunc of the node).
func podsNotBack(pods, running string) []string {
	live := map[string]bool{}
	for id := range strings.SplitSeq(running, "\n") {
		if id = strings.TrimSpace(id); id != "" {
			live[id] = true
		}
	}
	var waiting []string
	for l := range strings.SplitSeq(pods, "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 4 || f[0] == "" {
			continue
		}
		if f[1] == "Succeeded" || f[1] == "Failed" {
			continue
		}
		back := f[1] == "Running" && f[2] != "" && !strings.Contains(f[2], "false")
		for id := range strings.SplitSeq(strings.TrimSuffix(f[3], ","), ",") {
			_, short, _ := strings.Cut(id, "://")
			if !live[short] {
				back = false
			}
		}
		if !back {
			waiting = append(waiting, f[0])
		}
	}
	return waiting
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
