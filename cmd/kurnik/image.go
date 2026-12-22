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
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/michalmedvecky/kurnik/internal/proxmox"
)

// Tags that make a template a node image for one Kubernetes version
// (decision 0020); the class selects templates by them.
const tagNodeImage = "kurnik-node-image"

// nodeOS is an operating system kurnik has node images for (decision 0036).
type nodeOS struct {
	title string // for the template's description
	slug  string // in the names of the upload and the template
	tag   string // the template's third tag; none for Ubuntu
}

const osUbuntu, osFlatcar = "ubuntu", "flatcar"

// nodeOSes are the values of --os and of the class variable nodeOS. Ubuntu's
// templates have no tag of their own: the class releases before v0.4.0 match
// a template whose tags are exactly the two others.
var nodeOSes = map[string]nodeOS{
	osUbuntu:  {title: "Ubuntu 24.04", slug: "ubuntu-2404"},
	osFlatcar: {title: "Flatcar", slug: osFlatcar, tag: "os-flatcar"},
}

// imagePrefix starts the name of every file `kurnik image` uploads.
const imagePrefix = "kurnik-image-"

var reKubeVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

type imageOptions struct {
	environment, tokenFile, file, version, os, node, importStorage string
	vmid                                                           int
	keepUpload                                                     bool
}

func runImage(args []string) error {
	if len(args) == 0 || args[0] != "import" {
		return errors.New(`usage: kurnik image import [options]; run "kurnik image import -h" for the options`)
	}
	o := imageOptions{}
	flags := flag.NewFlagSet("image import", flag.ContinueOnError)
	flags.StringVar(&o.environment, "environment", "", "file with the ProxmoxEnvironment (required)")
	flags.StringVar(&o.tokenFile, "token-file", "", "file with the platform's Proxmox API token (required)")
	flags.StringVar(&o.file, "file", "", "the node image built by image-builder, qcow2 or raw (required)")
	flags.StringVar(&o.version, "kubernetes-version", "", "Kubernetes version of the image, e.g. v1.36.7 (required)")
	flags.StringVar(&o.os, "os", osUbuntu, "operating system of the image: ubuntu or flatcar")
	flags.IntVar(&o.vmid, "vmid", 0, "free VMID for the template, outside the environment's vmidRange (required)")
	flags.StringVar(&o.node, "node", "",
		"Proxmox node to create the template on (default: the first of the environment's)")
	flags.StringVar(&o.importStorage, "import-storage", "",
		"storage on that node with the content type Import (default: the first such storage)")
	flags.BoolVar(&o.keepUpload, "keep-upload", false, "keep the uploaded image on the import storage")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik image import --environment FILE --token-file FILE "+
			"--file IMAGE --kubernetes-version VERSION --vmid N [options]\n\n"+
			"Uploads a node image to Proxmox and turns it into the template that clusters of that\n"+
			"Kubernetes version clone, in the environment's template pool and on its first storage.\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if o.environment == "" || o.tokenFile == "" || o.file == "" || o.version == "" || o.vmid == 0 {
		flags.Usage()
		return errors.New("--environment, --token-file, --file, --kubernetes-version and --vmid are required")
	}
	if !strings.HasPrefix(o.version, "v") {
		o.version = "v" + o.version
	}
	if !reKubeVersion.MatchString(o.version) {
		return fmt.Errorf("--kubernetes-version %q is not of the form v1.36.7", o.version)
	}
	if _, ok := nodeOSes[o.os]; !ok {
		return fmt.Errorf("--os %q is not ubuntu or flatcar", o.os)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	return o.run(ctx)
}

// imageEnv is what `kurnik image` reads from the environment file.
type imageEnv struct {
	url, ca            string
	insecure           bool
	nodes, storage     []string
	templatePool       string
	vmidStart, vmidEnd int
}

func readImageEnv(path string) (imageEnv, error) {
	env, _, err := readEnvironment(path)
	if err != nil {
		return imageEnv{}, err
	}
	e, err := endpointOf(env, path)
	if err != nil {
		return e, err
	}
	spec, _ := env["spec"].(map[string]any)
	e.nodes, e.storage = strings_(spec["nodes"]), strings_(spec["storage"])
	e.templatePool, _ = spec["templatePool"].(string)
	if r, ok := spec["vmidRange"].(map[string]any); ok {
		e.vmidStart, e.vmidEnd = int_(r["start"]), int_(r["end"])
	}
	if e.templatePool == "" || len(e.storage) == 0 {
		return e, fmt.Errorf("%s: spec.templatePool and spec.storage are needed", path)
	}
	return e, nil
}

// endpointOf reads spec.endpoint of an environment read from path: the
// first URL, the CA bundle and insecureSkipVerify.
func endpointOf(env map[string]any, path string) (imageEnv, error) {
	spec, _ := env["spec"].(map[string]any)
	ep, _ := spec["endpoint"].(map[string]any)
	e := imageEnv{}
	urls := strings_(ep["urls"])
	if len(urls) == 0 {
		return e, fmt.Errorf("%s: spec.endpoint.urls is empty", path)
	}
	e.url = strings.TrimRight(urls[0], "/")
	e.ca, _ = ep["caBundle"].(string)
	e.insecure, _ = ep["insecureSkipVerify"].(bool)
	return e, nil
}

func strings_(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func int_(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

func (o imageOptions) run(ctx context.Context) error {
	env, err := readImageEnv(o.environment)
	if err != nil {
		return err
	}
	if o.vmid >= env.vmidStart && o.vmid <= env.vmidEnd {
		return fmt.Errorf("--vmid %d is inside the environment's vmidRange %d-%d, which clusters use; "+
			"choose a VMID outside it", o.vmid, env.vmidStart, env.vmidEnd)
	}
	tokenID, secret, err := readToken(o.tokenFile)
	if err != nil {
		return err
	}
	px, err := proxmox.NewClient(env.url, tokenID, secret, []byte(env.ca), env.insecure, nil)
	if err != nil {
		return err
	}
	node, err := o.target(ctx, px, env)
	if err != nil {
		return err
	}
	importStorage, err := o.findImportStorage(ctx, px, node)
	if err != nil {
		return err
	}
	// The guard of this run allows only what image import does, on files
	// named with this run's own prefix (the VMID is free, so no other run
	// uses it).
	prefix := fmt.Sprintf("%s%d-", imagePrefix, o.vmid)
	px.Guard = &proxmox.Guard{Prefix: prefix, TemplateVMID: o.vmid,
		TemplatePool: env.templatePool, SharedStorage: []string{importStorage}}
	if err := ensureTemplatePool(ctx, px, env.templatePool); err != nil {
		return err
	}
	filename := prefix + nodeOSes[o.os].slug + "-kube-" + o.version + ".qcow2"
	volume := importStorage + ":import/" + filename
	if !o.keepUpload {
		defer o.deleteUpload(ctx, px, node, importStorage, volume)
	}
	if err := o.upload(ctx, px, node, importStorage, filename); err != nil {
		return err
	}
	if err := o.createTemplate(ctx, px, env, node, volume); err != nil {
		return err
	}
	fmt.Printf("\nTemplate %d is the %s node image for Kubernetes %s. Clusters of that version clone it%s.\n",
		o.vmid, nodeOSes[o.os].title, o.version,
		map[bool]string{true: " when their variable nodeOS is " + o.os}[o.os != osUbuntu])
	return nil
}

// target checks that the VMID is free and the version has no template yet,
// and returns the node to work on.
func (o imageOptions) target(ctx context.Context, px *proxmox.Client, env imageEnv) (string, error) {
	res, err := px.Resources(ctx)
	if err != nil {
		return "", err
	}
	tag := "kube-" + o.version
	for _, vm := range res.VMs {
		if vm.VMID == o.vmid {
			return "", fmt.Errorf("VMID %d is in use on node %s; choose a free one", o.vmid, vm.Node)
		}
		if vm.Template && slices.Contains(vm.Tags, tagNodeImage) && slices.Contains(vm.Tags, tag) &&
			slices.Contains(vm.Tags, nodeOSes[osFlatcar].tag) == (o.os == osFlatcar) {
			return "", fmt.Errorf("template %d is already the node image for %s (%s); delete it first to replace it",
				vm.VMID, o.version, nodeOSes[o.os].title)
		}
	}
	if o.node != "" {
		if len(env.nodes) > 0 && !slices.Contains(env.nodes, o.node) {
			return "", fmt.Errorf("--node %s is not one of the environment's nodes (%s)", o.node,
				strings.Join(env.nodes, ", "))
		}
		return o.node, nil
	}
	if len(env.nodes) > 0 {
		return env.nodes[0], nil
	}
	for _, n := range res.Nodes {
		if n.Online {
			return n.Name, nil
		}
	}
	return "", errors.New("no Proxmox node is online; pass --node")
}

func ensureTemplatePool(ctx context.Context, px *proxmox.Client, pool string) error {
	step("Template pool %q", pool)
	err := px.Get(ctx, "/pools/"+url.PathEscape(pool), nil, nil)
	if !proxmox.IsNotFound(err) {
		return err
	}
	q := url.Values{"poolid": {pool}, "comment": {"kurnik node image templates"}}
	if err := px.Post(ctx, "/pools", q, nil); err != nil {
		return err
	}
	fmt.Println("  created")
	return nil
}

// upload sends the image, as qcow2, to the import storage.
func (o imageOptions) upload(ctx context.Context, px *proxmox.Client, node, importStorage, filename string) error {
	file, cleanup, err := toQcow2(o.file)
	if err != nil {
		return err
	}
	defer cleanup()
	step("Uploading %s to %s on %s", filepath.Base(o.file), importStorage, node)
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	upid, err := px.Upload(ctx, node, importStorage, "import", filename, f, fi.Size())
	if err != nil {
		return err
	}
	return px.WaitTask(ctx, upid)
}

// deleteUpload removes the uploaded image, also after a failure or an
// interrupt: it does not use the run's deadline.
func (o imageOptions) deleteUpload(ctx context.Context, px *proxmox.Client, node, importStorage, volume string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	path := "/nodes/" + url.PathEscape(node) + "/storage/" + url.PathEscape(importStorage) + "/content/" +
		url.PathEscape(volume)
	if err := px.Delete(ctx, path, nil, nil); err != nil && !proxmox.IsNotFound(err) {
		fmt.Fprintf(os.Stderr, "  the upload %s stays; delete it in Proxmox: %v\n", volume, err)
	}
}

// toQcow2 is qcow2; tests replace it.
var toQcow2 = qcow2

// createTemplate makes the template from the uploaded volume, without a
// network device (the provider adds the tenant's), and tags it.
func (o imageOptions) createTemplate(ctx context.Context, px *proxmox.Client, env imageEnv, node, volume string) error {
	tag := "kube-" + o.version
	step("Template %d on %s", o.vmid, env.storage[0])
	var task string
	if err := px.Post(ctx, "/nodes/"+url.PathEscape(node)+"/qemu", url.Values{
		"vmid": {strconv.Itoa(o.vmid)}, "name": {"kurnik-" + nodeOSes[o.os].slug + "-" + tag}, "pool": {env.templatePool},
		"memory": {"2048"}, "cores": {"2"}, "cpu": {"host"}, "ostype": {"l26"}, "agent": {"enabled=1"},
		"serial0": {"socket"}, "scsihw": {"virtio-scsi-single"}, "boot": {"order=scsi0"},
		"scsi0":       {env.storage[0] + ":0,import-from=" + volume},
		"description": {"kurnik node image: " + nodeOSes[o.os].title + ", Kubernetes " + o.version},
	}, &task); err != nil {
		return err
	}
	if err := px.WaitTask(ctx, task); err != nil {
		return fmt.Errorf("creating VM %d: %w; if Proxmox shows VM %d, delete it and run again", o.vmid, err, o.vmid)
	}
	if err := o.finishTemplate(ctx, px, node); err != nil {
		return fmt.Errorf("VM %d was created but is not a template: %w; delete VM %d in Proxmox and run again",
			o.vmid, err, o.vmid)
	}
	return nil
}

// finishTemplate tags the VM and makes it a template.
func (o imageOptions) finishTemplate(ctx context.Context, px *proxmox.Client, node string) error {
	tags := []string{tagNodeImage, "kube-" + o.version}
	if t := nodeOSes[o.os].tag; t != "" {
		tags = append(tags, t)
	}
	// Tags after creation: a token with rights on the pool only cannot
	// set them at creation (decision 0020).
	vm := "/nodes/" + url.PathEscape(node) + "/qemu/" + strconv.Itoa(o.vmid)
	if err := px.Put(ctx, vm+"/config", url.Values{"tags": {strings.Join(tags, ";")}}, nil); err != nil {
		return err
	}
	// Clones copy the VM firewall: a node starts closed to inbound traffic
	// until the operator puts it behind its tenant's group (decision 0023).
	if err := px.Put(ctx, vm+"/firewall/options", url.Values{"enable": {"1"}, "policy_in": {"DROP"}}, nil); err != nil {
		return err
	}
	return px.Post(ctx, vm+"/template", nil, nil)
}

// findImportStorage returns --import-storage, or the first storage on node
// that takes the content type import.
func (o imageOptions) findImportStorage(ctx context.Context, px *proxmox.Client, node string) (string, error) {
	var stores []struct {
		Storage string `json:"storage"`
		Content string `json:"content"`
		Active  int    `json:"active"`
	}
	q := url.Values{"content": {"import"}}
	if err := px.Get(ctx, "/nodes/"+url.PathEscape(node)+"/storage", q, &stores); err != nil {
		return "", err
	}
	for _, s := range stores {
		if s.Active == 1 && (o.importStorage == "" || o.importStorage == s.Storage) {
			return s.Storage, nil
		}
	}
	if o.importStorage != "" {
		return "", fmt.Errorf("storage %q on node %s does not take the content type Import, or is not active; "+
			"add Import to its content in Proxmox (Datacenter, Storage)", o.importStorage, node)
	}
	return "", fmt.Errorf("node %s has no active storage with the content type Import; add Import to the "+
		"content of a file storage in Proxmox (Datacenter, Storage), or pass --import-storage", node)
}

// qcow2 returns a qcow2 file of the image: the file itself, or a compressed
// copy made with qemu-img, which is also smaller to upload.
func qcow2(path string) (string, func(), error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	magic := make([]byte, 4)
	_, err = io.ReadFull(f, magic)
	_ = f.Close()
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := exec.LookPath("qemu-img"); err != nil {
		if bytes.Equal(magic, []byte("QFI\xfb")) {
			return path, func() {}, nil
		}
		return "", nil, fmt.Errorf("%s is not qcow2, and qemu-img, which would convert it, is not on PATH", path)
	}
	dir, err := os.MkdirTemp("", "kurnik-image-")
	if err != nil {
		return "", nil, err
	}
	out := filepath.Join(dir, "image.qcow2")
	step("Compressing %s", filepath.Base(path))
	if err := run("qemu-img", "convert", "-O", "qcow2", "-c", path, out); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return out, func() { _ = os.RemoveAll(dir) }, nil
}
