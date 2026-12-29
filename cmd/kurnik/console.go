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
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// The console runs as a local container: Headlamp with the console plugin
// (console/Dockerfile), signed in with a copy of the user's own kubeconfig.
// Whoever reaches it acts with that kubeconfig's rights, so it listens on the
// loopback address only and, against the machine's other users, answers only
// below a random path: the address that kurnik console prints is the key. A
// cookie would not do: browsers send it to every port of 127.0.0.1, also to
// one that another user listens on.
const (
	consoleContainerPath = "/headlamp/kubeconfig"
	consoleListenAddr    = "127.0.0.1"
	// consoleBaseURLEnv sets Headlamp's -base-url. The flag itself would
	// show the path to every user in the list of processes.
	consoleBaseURLEnv = "HEADLAMP_CONFIG_BASE_URL"
)

type consoleOptions struct {
	kubeconfig string
	contexts   []string
	port       int
	image      string
	name       string
	stop       bool
	// dir holds the kubeconfig copy the container reads; tests change it.
	dir string
}

// stringList is a flag that may be given more than once.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func runConsole(args []string) error {
	if len(args) > 0 && args[0] == "install" {
		return runConsoleInstall(args[1:])
	}
	if len(args) > 0 && args[0] == "uninstall" {
		return runConsoleUninstall(args[1:])
	}
	o := consoleOptions{}
	var contexts stringList
	flags := flag.NewFlagSet("console", flag.ContinueOnError)
	flags.StringVar(&o.kubeconfig, "kubeconfig", "",
		"kubeconfig to sign in with (default: $KUBECONFIG, then ~/.kube/config)")
	flags.Var(&contexts, "context",
		"context of the kubeconfig to show; repeat for several (default: the current context)")
	flags.IntVar(&o.port, "port", 4466, "port on 127.0.0.1 the console listens on")
	flags.StringVar(&o.image, "image", defaultConsoleImage(),
		"image of Headlamp with the console plugin (built from console/Dockerfile)")
	flags.StringVar(&o.name, "name", "kurnik-console", "name of the console's container")
	flags.BoolVar(&o.stop, "stop", false, "stop and remove the console's container")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik console [--context NAME]... [options]\n\n"+
			"Starts the kurnik web console (Headlamp with the kurnik plugin) in a local container,\n"+
			"signed in with your kubeconfig, and prints its address on 127.0.0.1. Whoever knows the\n"+
			"address acts with your kubeconfig: keep it to yourself. Run it again after the\n"+
			"management cluster or your kubeconfig changed, or to get a new address: it replaces\n"+
			"the running console.\n\n"+
			"kurnik console install puts it into the management cluster instead, where people sign in\n"+
			"with your identity provider; kurnik console uninstall removes that one.\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if runtime.GOOS != "linux" {
		// Host networking reaches this machine's loopback address only on
		// Linux; elsewhere Docker runs containers in a VM.
		return errors.New("kurnik console runs on Linux only, where kind and kurnik init run")
	}
	if o.port < 1 || o.port > 65535 {
		return errors.New("--port must be between 1 and 65535")
	}
	o.contexts = contexts
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	o.dir = filepath.Join(dir, "kurnik", "console")
	return o.run()
}

// Replaced in tests.
var (
	consoleRun    = run
	consoleOutput = output
	consoleReady  = waitForConsole
	// procNetTCP lists the sockets of this machine with their owners.
	procNetTCP  = "/proc/net/tcp"
	consoleLogs = func(name string) string {
		b, _ := exec.Command("docker", "logs", "--tail", "20", name).CombinedOutput()
		return string(b)
	}
)

func (o consoleOptions) run() error {
	if o.stop {
		if err := o.removeContainer(); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(o.dir, "kubeconfig"))
		fmt.Println("The console is stopped.")
		return nil
	}
	kc, contexts, err := o.consoleKubeconfig()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(o.dir, 0o700); err != nil {
		return err
	}
	file := filepath.Join(o.dir, "kubeconfig")
	if err := clientcmd.WriteToFile(*kc, file); err != nil {
		return err
	}
	// WriteToFile keeps the mode of a file that exists; make sure.
	if err := os.Chmod(file, 0o600); err != nil {
		return err
	}
	if err := o.removeContainer(); err != nil {
		return err
	}
	port := strconv.Itoa(o.port)
	path := "/" + randomHex(16)
	// Docker reads the value from this process's environment, which only
	// this user and root can see; its command line is public.
	if err := os.Setenv(consoleBaseURLEnv, path); err != nil {
		return err
	}
	// Host networking lets Headlamp reach an API server on the loopback
	// address, as kind's is. The container runs as the calling user, so it
	// can read the kubeconfig copy, which only that user may read. Docker
	// does not start it again: a console that stops frees its port to other
	// users, and a path sent there must be good for nothing.
	args := []string{"run", "--detach", flagName, o.name,
		"--network=host", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--env", "HOME=/tmp", "--env", consoleBaseURLEnv,
		"--volume", file + ":" + consoleContainerPath + ":ro",
		o.image,
		"-kubeconfig", consoleContainerPath, "-listen-addr", consoleListenAddr, "-port", port}
	if err := consoleRun("docker", args...); err != nil {
		return fmt.Errorf("%w\nIs the image there? Build it from the repository: docker build -t %s console/",
			err, o.image)
	}
	if err := consoleReady(o.port, path, 60*time.Second); err != nil {
		// One that starts late would answer at a path nobody was given.
		logs := consoleLogs(o.name)
		return errors.Join(fmt.Errorf("the console does not answer on %s:%s: %w\nIts last log lines:\n%s",
			consoleListenAddr, port, err, logs), o.removeContainer())
	}
	url := "http://" + consoleListenAddr + ":" + port + path
	fmt.Printf("The console is at %s/ showing %s.\n", url, strings.Join(contexts, ", "))
	fmt.Println("Whoever knows this address acts with your kubeconfig: keep it to yourself.")
	fmt.Println("From another machine: ssh -L " + port + ":127.0.0.1:" + port +
		" <this host>, then open the same address.")
	fmt.Println("Stop it with: kurnik console --stop")
	return nil
}

// removeContainer removes the console's container if there is one.
func (o consoleOptions) removeContainer() error {
	out, err := consoleOutput("docker", "ps", "--all", "--quiet", "--filter", "name=^/"+o.name+"$")
	if err != nil {
		return fmt.Errorf("asking Docker for the console's container: %w; is Docker running?", err)
	}
	if strings.TrimSpace(out) == "" {
		return nil
	}
	return consoleRun("docker", "rm", "--force", o.name)
}

// consoleKubeconfig loads the user's kubeconfig and returns a copy that
// holds only the chosen contexts, with every file it names read into it,
// so the container needs nothing else from this machine.
func (o consoleOptions) consoleKubeconfig() (*clientcmdapi.Config, []string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = o.kubeconfig
	cfg, err := rules.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("reading the kubeconfig: %w", err)
	}
	contexts := slices.Clone(o.contexts)
	if len(contexts) == 0 {
		if cfg.CurrentContext == "" {
			return nil, nil, errors.New("the kubeconfig has no current context; choose one with --context")
		}
		contexts = []string{cfg.CurrentContext}
	}
	out := clientcmdapi.NewConfig()
	for _, name := range contexts {
		c, ok := cfg.Contexts[name]
		if !ok {
			return nil, nil, fmt.Errorf("the kubeconfig has no context %q; kubectl config get-contexts lists them", name)
		}
		cl, ok := cfg.Clusters[c.Cluster]
		if !ok {
			return nil, nil, fmt.Errorf("context %q names cluster %q, which the kubeconfig does not hold", name, c.Cluster)
		}
		user, ok := cfg.AuthInfos[c.AuthInfo]
		if !ok {
			return nil, nil, fmt.Errorf("context %q names user %q, which the kubeconfig does not hold", name, c.AuthInfo)
		}
		if user.Exec != nil || user.AuthProvider != nil {
			return nil, nil, fmt.Errorf("context %q signs in with a credential plugin, which the console's "+
				"container cannot run; use a context with a token or a client certificate", name)
		}
		if user.Username != "" || user.Password != "" {
			return nil, nil, fmt.Errorf("context %q signs in with a user name and password; "+
				"use a context with a token or a client certificate", name)
		}
		user = user.DeepCopy()
		if user.TokenFile != "" {
			b, err := os.ReadFile(user.TokenFile)
			if err != nil {
				return nil, nil, fmt.Errorf("context %q: reading its token: %w", name, err)
			}
			user.Token, user.TokenFile = strings.TrimSpace(string(b)), ""
		}
		out.Clusters[c.Cluster] = cl.DeepCopy()
		out.AuthInfos[c.AuthInfo] = user
		ctx := c.DeepCopy()
		// Headlamp shows each context as a cluster: the console's own
		// namespace choice does not apply.
		ctx.Namespace = ""
		out.Contexts[name] = ctx
	}
	out.CurrentContext = contexts[0]
	if err := clientcmdapi.FlattenConfig(out); err != nil {
		return nil, nil, fmt.Errorf("reading the files the kubeconfig names: %w", err)
	}
	return out, contexts, nil
}

// ownConsolePort is nil once a process of this user listens on
// consoleListenAddr:port. The error is foreign when another user's process
// takes the connections there.
func ownConsolePort(port int) (foreign bool, err error) {
	b, err := os.ReadFile(procNetTCP)
	if err != nil {
		return false, err
	}
	// Columns: number, local address, remote address, state, queues, timer,
	// retransmits, uid. Addresses are little-endian, 0A is LISTEN.
	const loopback, everywhere, listen = "0100007F", "00000000", "0A"
	other := ""
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) < 8 || f[3] != listen {
			continue
		}
		addr, p, _ := strings.Cut(f[1], ":")
		if p != fmt.Sprintf("%04X", port) || (addr != loopback && addr != everywhere) {
			continue
		}
		if f[7] != strconv.Itoa(os.Getuid()) {
			other = f[7]
		} else if addr == loopback {
			// The exact address gets the connections.
			return false, nil
		}
	}
	if other != "" {
		return true, fmt.Errorf("port %d is taken by a process of another user (uid %s); choose another with --port",
			port, other)
	}
	return false, fmt.Errorf("nothing listens on %s:%d", consoleListenAddr, port)
}

// waitForConsole waits until Headlamp answers at the port, below path. It
// sends the path only to a process of this user: whoever else holds the port
// would learn it.
func waitForConsole(port int, path string, timeout time.Duration) error {
	url := "http://" + net.JoinHostPort(consoleListenAddr, strconv.Itoa(port)) + path
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(timeout)
	for {
		foreign, err := ownConsolePort(port)
		if foreign {
			return err
		}
		var resp *http.Response
		if err == nil {
			resp, err = client.Get(url + "/config")
		}
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Second)
	}
}
