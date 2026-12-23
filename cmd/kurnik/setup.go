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

// kurnik setup: the appliance's web wizard (proposal 0002, issue #132).
// It asks for a setup code shown on the VM console, a short-lived
// administrator token, reads the Proxmox cluster, writes environment.yaml
// and runs `kurnik init` with the token on standard input. The token lives
// only in this process's memory. When the administrator has deleted the
// token, setup marks itself done and exits; it never serves again.

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

//go:embed setup.html
var setupPage []byte

const (
	setupCodeFile = "code"
	setupCertFile = "tls.crt"
	setupKeyFile  = "tls.key"
	setupDoneFile = "setup-done"
	setupEnvFile  = "environment.yaml"
	setupLogFile  = "install.log"
	// setupVersionFile holds the kurnik version that setup last installed.
	// An appliance whose OS disk was replaced by a newer one finds an older
	// version there and serves the wizard again, to upgrade (issue #133).
	setupVersionFile = "installed-version"
	setupCodeTTL     = time.Hour
	// setupFreeFails is how many wrong codes an address may send at one a
	// second before its delay starts to grow.
	setupFreeFails  = 5
	setupMaxSources = 1 << 16
	setupSessionTTL = 12 * time.Hour
	setupMaxLines   = 20000 // the browser shows no more; install.log has all
	setupCookie     = "kurnik-setup"
	// setupUser is the user the wizard suggests making for the token.
	setupUser = "kurnik-setup@pve"
	// setupHeader must be on every POST: a cross-site form cannot set it.
	setupHeader = "X-Kurnik-Setup"
)

// setupWords make the setup code: six of 64 words, 36 bits. Wrong codes
// slow down the address they come from (setupServer.login).
var setupWords = strings.Fields(`acorn amber aspen basil birch bramble brook cedar clover comet coral
cricket daisy dune ember fern finch fjord flint fox garnet glade grove hazel heron holly iris ivy
juniper kestrel lark lilac linden maple meadow moss nettle oak orchid otter pebble pine plover
quartz raven reed robin rowan sage sorrel spruce stone thistle thyme tulip umber violet willow
wren yarrow alder briar cobalt delta`)

type setupServer struct {
	stateDir  string
	issueFile string
	initArgs  []string
	now       func() time.Time
	// runInit runs `kurnik init` with args, the token line on stdin and
	// its output to out. Tests replace it.
	runInit func(ctx context.Context, args []string, stdin string, out io.Writer) error
	// runBackup runs `kurnik backup` with args. Tests replace it.
	runBackup func(ctx context.Context, args []string, out io.Writer) error
	// uuid returns the SMBIOS UUID of this VM.
	uuid func() (string, error)
	// address is where administrators and tenant VMs reach this machine.
	address string
	// exit is called once setup is done.
	exit func()
	// upgrade is set when kurnik was installed by another version: the
	// wizard then runs init again with the environment it has.
	upgrade          bool
	installedVersion string
	version          string

	mu       sync.Mutex
	code     string
	codeMade time.Time
	// sources counts wrong codes by the address they came from.
	sources  map[string]setupSource
	sessions map[string]time.Time
	px       *setupProxmox
	install  setupInstall

	// backupMu serialises the backup step.
	backupMu sync.Mutex
	// finishMu serialises finish; exitOnce ends setup once.
	finishMu sync.Mutex
	exitOnce sync.Once
}

type setupInstall struct {
	state string // "", running, succeeded, failed
	lines []string
	err   string
}

func runSetup(args []string) error {
	s := &setupServer{now: time.Now, runInit: execInit, uuid: readSMBIOSUUID, sessions: map[string]time.Time{},
		version: version,
		runBackup: func(ctx context.Context, args []string, out io.Writer) error {
			return execInit(ctx, args, "", out)
		}}
	listen := ""
	flags := flag.NewFlagSet("setup", flag.ContinueOnError)
	flags.StringVar(&listen, "listen", ":443", "address to serve the wizard on, over HTTPS")
	flags.StringVar(&s.stateDir, "state-dir", "/var/lib/kurnik-appliance",
		"directory with the setup code, the TLS certificate and key, and what setup writes")
	flags.StringVar(&s.issueFile, "issue-file", defaultIssueFile(),
		"file for the console banner (URL, certificate fingerprint, setup code); deleted when setup is done")
	flags.StringVar(&s.address, "address", "", "address shown in the banner and given to kurnik init "+
		"as --monitoring-address (default: this machine's address towards the network)")
	var operatorImage, capmoxImage string
	var loadImages bool
	// The appliance image sets these in /etc/kurnik/appliance.env and has
	// the images in the local Docker already.
	flags.StringVar(&operatorImage, "operator-image", os.Getenv("KURNIK_OPERATOR_IMAGE"),
		"passed to kurnik init (default $KURNIK_OPERATOR_IMAGE)")
	flags.StringVar(&capmoxImage, "capmox-image", os.Getenv("KURNIK_CAPMOX_IMAGE"),
		"passed to kurnik init (default $KURNIK_CAPMOX_IMAGE)")
	flags.BoolVar(&loadImages, "load-images", os.Getenv("KURNIK_OPERATOR_IMAGE") != "",
		"passed to kurnik init (default: on when $KURNIK_OPERATOR_IMAGE is set)")
	flags.Usage = func() {
		_, _ = fmt.Fprint(flags.Output(), "Usage: kurnik setup [options]\n\n"+
			"Serves the appliance's install wizard until kurnik is installed and the\n"+
			"administrator token is deleted.\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if operatorImage != "" {
		s.initArgs = append(s.initArgs, "--operator-image", operatorImage)
	}
	if capmoxImage != "" {
		s.initArgs = append(s.initArgs, "--capmox-image", capmoxImage)
	}
	if loadImages {
		s.initArgs = append(s.initArgs, "--load-images")
	}
	if needed, err := s.decide(); err != nil || !needed {
		return err
	}
	if err := os.MkdirAll(s.stateDir, 0o700); err != nil {
		return err
	}
	if s.address == "" {
		s.address = outboundAddress()
	}
	cert, fp, err := s.certificate()
	if err != nil {
		return err
	}
	if err := s.loadCode(); err != nil {
		return err
	}
	fmt.Printf("kurnik setup on https://%s/ (certificate SHA-256 %s); the setup code is in %s\n",
		hostPort(s.address, listen), fp, filepath.Join(s.stateDir, setupCodeFile))

	srv := &http.Server{Addr: listen, Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}}
	done := make(chan struct{})
	s.exit = func() { close(done) }
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServeTLS("", "") }()
	select {
	case err := <-errc:
		return err
	case <-done:
		time.Sleep(2 * time.Second) // let the last answer reach the browser
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		fmt.Println("kurnik setup: done; the administrator token is deleted and setup will not run again")
		return nil
	}
}

func (s *setupServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; "+
			"style-src 'unsafe-inline'; frame-ancestors 'none'")
		_, _ = w.Write(setupPage)
	})
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("GET /api/state", s.authed(s.state))
	mux.HandleFunc("POST /api/proxmox/certificate", s.authed(s.certificateOf))
	mux.HandleFunc("POST /api/proxmox", s.authed(s.connect))
	mux.HandleFunc("GET /api/discover", s.authed(s.discover))
	mux.HandleFunc("POST /api/install", s.authed(s.startInstall))
	mux.HandleFunc("GET /api/install", s.authed(s.installLog))
	mux.HandleFunc("POST /api/backup", s.authed(s.backup))
	mux.HandleFunc("POST /api/finish", s.authed(s.finish))
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost && r.Header.Get(setupHeader) != "1" {
			jsonError(w, http.StatusForbidden, "request without the "+setupHeader+" header")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		h.ServeHTTP(w, r)
	})
}

// --- setup code and sessions ---

// loadCode reads the code the appliance's first boot may have made, or
// makes one; a code older than setupCodeTTL is replaced.
func (s *setupServer) loadCode() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.stateDir, setupCodeFile)
	if fi, err := os.Stat(path); err == nil && s.now().Sub(fi.ModTime()) < setupCodeTTL {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if c := strings.TrimSpace(string(b)); c != "" {
			s.code, s.codeMade = c, fi.ModTime()
			return s.writeIssue()
		}
	}
	return s.newCodeLocked()
}

func (s *setupServer) newCodeLocked() error {
	words := make([]string, 6)
	for i := range words {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(setupWords))))
		if err != nil {
			return err
		}
		words[i] = setupWords[n.Int64()]
	}
	s.code, s.codeMade = strings.Join(words, "-"), s.now()
	if err := os.WriteFile(filepath.Join(s.stateDir, setupCodeFile), []byte(s.code+"\n"), 0o600); err != nil {
		return err
	}
	return s.writeIssue()
}

// writeIssue writes the console banner, when the appliance asked for one.
func (s *setupServer) writeIssue() error {
	if s.issueFile == "" {
		return nil
	}
	_, fp, err := s.certificate()
	if err != nil {
		return err
	}
	addr := s.address
	if addr == "" {
		addr = "<no address: set one with sudo kurnik-appliance-network>"
	}
	banner := fmt.Sprintf("kurnik appliance\n\n  Open https://%s/ to set it up.\n"+
		"  Certificate SHA-256: %s\n  Setup code: %s (valid until %s UTC)\n\n",
		addr, fp, s.code, s.codeMade.Add(setupCodeTTL).UTC().Format("15:04"))
	if err := os.WriteFile(s.issueFile, []byte(banner), 0o644); err != nil { //nolint:gosec // the console banner is public
		return err
	}
	reloadGetty()
	return nil
}

// defaultIssueFile is the banner drop-in when the system reads /etc/issue.d.
func defaultIssueFile() string {
	if fi, err := os.Stat("/etc/issue.d"); err == nil && fi.IsDir() {
		return "/etc/issue.d/50-kurnik-setup.issue"
	}
	return ""
}

// reloadGetty makes the consoles show the new banner; best effort.
func reloadGetty() {
	if p, err := exec.LookPath("agetty"); err == nil {
		_ = exec.Command(p, "--reload").Run()
	}
}

func (s *setupServer) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "send {\"code\": \"...\"}")
		return
	}
	source := sourceOf(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if wait := s.sources[source].nextTry.Sub(s.now()); wait > 0 {
		jsonError(w, http.StatusTooManyRequests,
			fmt.Sprintf("too many tries; wait %d s", int(wait.Round(time.Second).Seconds())+1))
		return
	}
	if s.now().Sub(s.codeMade) >= setupCodeTTL {
		if err := s.newCodeLocked(); err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		jsonError(w, http.StatusUnauthorized, "the setup code expired; the VM console shows a new one")
		return
	}
	given := strings.ToLower(strings.Join(strings.FieldsFunc(req.Code, func(r rune) bool {
		return r == ' ' || r == '-'
	}), "-"))
	if subtle.ConstantTimeCompare([]byte(given), []byte(s.code)) != 1 {
		s.wrongCodeLocked(source)
		jsonError(w, http.StatusUnauthorized, "wrong setup code; the VM console shows the right one")
		return
	}
	// Single use: the next sign-in needs a new code from the console.
	if err := s.newCodeLocked(); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	delete(s.sources, source)
	// One session at a time: a new sign-in ends the others.
	id := randomHex(32)
	s.sessions = map[string]time.Time{id: s.now().Add(setupSessionTTL)}
	http.SetCookie(w, &http.Cookie{Name: setupCookie, Value: id, Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(setupSessionTTL.Seconds())})
	writeJSON(w, map[string]any{"ok": true})
}

// setupSource is what one address has done wrong at sign-in.
type setupSource struct {
	fails   int
	nextTry time.Time // no try from this address is looked at before this
}

// sourceOf names the address a request came from. An IPv6 host has a whole
// /64 to choose addresses from, so that counts as one.
func sourceOf(r *http.Request) string {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	addr := ap.Addr().Unmap().WithZone("")
	if addr.Is6() {
		if p, err := addr.Prefix(64); err == nil {
			return p.String()
		}
	}
	return addr.String()
}

// wrongCodeLocked delays the next try from source: a second each for the
// first setupFreeFails wrong codes, then doubling up to about a minute.
// Nothing here touches the code or other addresses, or anyone who reaches
// the wizard could keep the administrator out. Guessing stays hopeless
// even for someone with addresses without end: at a thousand tries a second
// an hour finds one code of 36 bits in 20000, and then there is a new code.
func (s *setupServer) wrongCodeLocked(source string) {
	now := s.now()
	if _, known := s.sources[source]; !known && len(s.sources) >= setupMaxSources {
		// Forget the addresses that may try again anyway; if none may,
		// any one.
		for k, v := range s.sources {
			if !v.nextTry.After(now) {
				delete(s.sources, k)
			}
		}
		for k := range s.sources {
			if len(s.sources) < setupMaxSources {
				break
			}
			delete(s.sources, k)
		}
	}
	if s.sources == nil {
		s.sources = map[string]setupSource{}
	}
	v := s.sources[source]
	v.nextTry = now.Add(time.Second << min(v.fails/setupFreeFails, 6))
	v.fails++
	s.sources[source] = v
}

func (s *setupServer) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(setupCookie)
		s.mu.Lock()
		ok := err == nil && s.sessions[c.Value].After(s.now())
		s.mu.Unlock()
		if !ok {
			jsonError(w, http.StatusUnauthorized, "sign in with the setup code from the VM console")
			return
		}
		h(w, r)
	}
}

// --- the steps ---

func (s *setupServer) state(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := map[string]any{"connected": s.px != nil, "install": s.install.state, "address": s.address,
		"upgrade": s.upgrade, keyVersion: s.version, "installedVersion": orUnknown(s.installedVersion),
		cmdBackup: s.backupState()}
	if s.upgrade {
		if urls := s.environmentURLs(); len(urls) > 0 {
			st["endpoint"] = urls[0]
		}
	}
	if s.px != nil {
		st["proxmox"] = s.px.summary()
	}
	writeJSON(w, st)
}

// certificateOf shows the certificate Proxmox presents, before any token
// is sent: the administrator confirms its fingerprint, and the token then
// goes only to that certificate.
func (s *setupServer) certificateOf(w http.ResponseWriter, r *http.Request) {
	var req setupConnectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	u, err := endpointURL(req.URL)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	fp, verified, err := presentedCertificate(r.Context(), u, strings.TrimSpace(req.CABundle))
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{keyURL: u, "fingerprint": fp, "verified": verified})
}

func (s *setupServer) connect(w http.ResponseWriter, r *http.Request) {
	var req setupConnectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	st := s.install.state
	s.mu.Unlock()
	if st == stateRunning || st == stateSucceeded {
		jsonError(w, http.StatusConflict, "kurnik init has run with this connection; it cannot change now")
		return
	}
	if s.upgrade {
		if u, err := endpointURL(req.URL); err != nil || !slices.Contains(s.environmentURLs(), u) {
			jsonError(w, http.StatusBadRequest, "for an upgrade, connect to one of the installation's endpoints: "+
				strings.Join(s.environmentURLs(), ", "))
			return
		}
	}
	px, err := connectProxmox(r.Context(), req)
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	s.px = px
	s.mu.Unlock()
	writeJSON(w, px.summary())
}

func (s *setupServer) discover(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	px := s.px
	s.mu.Unlock()
	if px == nil {
		jsonError(w, http.StatusConflict, "connect to Proxmox first")
		return
	}
	d, err := px.discover(r.Context())
	if err != nil {
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, d)
}

const (
	stateRunning   = "running"
	stateSucceeded = "succeeded"
	stateFailed    = "failed"
)

func (s *setupServer) startInstall(w http.ResponseWriter, r *http.Request) {
	var req setupEnvironment
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.px == nil {
		jsonError(w, http.StatusConflict, "connect to Proxmox first")
		return
	}
	if s.install.state == stateRunning || s.install.state == stateSucceeded {
		jsonError(w, http.StatusConflict, "kurnik init is running or has succeeded already")
		return
	}
	envPath := filepath.Join(s.stateDir, setupEnvFile)
	args := append([]string{"init", "--environment", envPath, "--token-file", "-",
		"--platform-token", platformNarrow}, s.initArgs...)
	if s.upgrade {
		// The environment, the monitoring address and the OpenID Connect
		// provider stay as installed: init keeps what exists.
		req = setupEnvironment{}
	} else {
		env, err := req.yaml(s.px)
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := os.WriteFile(envPath, env, 0o600); err != nil {
			jsonError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if s.address != "" {
			args = append(args, "--monitoring-address", s.address)
		}
	}
	if req.MonitoringSeries > 0 {
		args = append(args, "--monitoring-series", fmt.Sprint(req.MonitoringSeries))
	}
	if req.OIDCIssuerURL != "" {
		args = append(args, "--oidc-issuer-url", req.OIDCIssuerURL, "--oidc-client-id", req.OIDCClientID)
	}
	logf, err := os.OpenFile(filepath.Join(s.stateDir, setupLogFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.install = setupInstall{state: stateRunning}
	stdin := s.px.tokenID + "=" + s.px.secret + "\n"
	go func() {
		defer func() { _ = logf.Close() }()
		lw := &lineWriter{fn: func(line string) {
			_, _ = fmt.Fprintln(logf, line)
			s.mu.Lock()
			if len(s.install.lines) < setupMaxLines {
				s.install.lines = append(s.install.lines, line)
			}
			s.mu.Unlock()
		}}
		err := s.runInit(context.Background(), args, stdin, lw)
		lw.flush()
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			s.install.state, s.install.err = stateFailed, err.Error()
			return
		}
		s.install.state = stateSucceeded
	}()
	writeJSON(w, map[string]any{"state": stateRunning})
}

func (s *setupServer) installLog(w http.ResponseWriter, r *http.Request) {
	from := 0
	_, _ = fmt.Sscan(r.URL.Query().Get("from"), &from)
	s.mu.Lock()
	defer s.mu.Unlock()
	from = max(0, min(from, len(s.install.lines)))
	// A list even before the first line: the page reads lines.length, and
	// null there stopped it following the install.
	lines := append([]string{}, s.install.lines[from:]...)
	writeJSON(w, map[string]any{"state": s.install.state, keyError: s.install.err,
		"lines": lines, "next": len(s.install.lines)})
}

// finish tags the appliance VM and links the console from its notes, then
// checks that the administrator token no longer works. Only then is setup
// done: the token is forgotten, every session ends and setup exits.
func (s *setupServer) finish(w http.ResponseWriter, r *http.Request) {
	s.finishMu.Lock()
	defer s.finishMu.Unlock()
	s.mu.Lock()
	px, st := s.px, s.install.state
	s.mu.Unlock()
	if px == nil || st != stateSucceeded {
		jsonError(w, http.StatusConflict, "kurnik init has not succeeded yet")
		return
	}
	res := map[string]any{cmdBackup: s.backupState()}
	if !px.marked {
		if msg := px.markAppliance(r.Context(), s.uuid, s.address); msg != "" {
			res["marked"] = msg
		}
		px.marked = true
	}
	works, err := px.tokenWorks(r.Context())
	if err != nil {
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	if works {
		res["tokenDeleted"] = false
		user, name, _ := strings.Cut(px.tokenID, "!")
		cmd := "pveum user token remove " + user + " " + name
		if user == setupUser {
			cmd += "\npveum user delete " + setupUser
		}
		res["deleteCommand"] = cmd
		writeJSON(w, res)
		return
	}
	if err := os.WriteFile(filepath.Join(s.stateDir, setupVersionFile), []byte(s.version+"\n"), 0o600); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(filepath.Join(s.stateDir, setupDoneFile),
		[]byte(s.now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		jsonError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.mu.Lock()
	s.px, s.sessions, s.code = nil, map[string]time.Time{}, ""
	s.mu.Unlock()
	_ = os.Remove(filepath.Join(s.stateDir, setupCodeFile))
	if s.issueFile != "" {
		_ = os.Remove(s.issueFile)
		reloadGetty()
	}
	res["tokenDeleted"] = true
	writeJSON(w, res)
	if s.exit != nil {
		s.exitOnce.Do(s.exit)
	}
}

// decide tells whether setup has work: a first install, or an upgrade
// when the installed version differs from this one.
func (s *setupServer) decide() (bool, error) {
	if _, err := os.Stat(filepath.Join(s.stateDir, setupDoneFile)); err == nil {
		b, _ := os.ReadFile(filepath.Join(s.stateDir, setupVersionFile))
		s.installedVersion = strings.TrimSpace(string(b))
		if s.installedVersion == s.version {
			fmt.Printf("kurnik setup: kurnik %s is installed; nothing to do\n", s.version)
			return false, nil
		}
		if semver.IsValid(s.installedVersion) && semver.IsValid(s.version) &&
			semver.Compare(s.installedVersion, s.version) > 0 {
			return false, fmt.Errorf("kurnik %s is installed, newer than this appliance's %s; a downgrade is not "+
				"supported: boot the appliance image of %s or newer", s.installedVersion, s.version, s.installedVersion)
		}
		if _, err := os.Stat(filepath.Join(s.stateDir, setupEnvFile)); err != nil {
			return false, fmt.Errorf("kurnik %s was installed, but %s is missing, so it cannot be upgraded from here",
				s.installedVersion, filepath.Join(s.stateDir, setupEnvFile))
		}
		s.upgrade = true
		fmt.Printf("kurnik setup: upgrading kurnik %s to %s\n", orUnknown(s.installedVersion), s.version)
	}
	return true, nil
}

// --- helpers ---

// environmentURLs are the endpoints of the installed environment.
func (s *setupServer) environmentURLs() []string {
	env, _, err := readEnvironment(filepath.Join(s.stateDir, setupEnvFile))
	if err != nil {
		return nil
	}
	spec, _ := env["spec"].(map[string]any)
	ep, _ := spec["endpoint"].(map[string]any)
	var urls []string
	for _, raw := range strings_(ep["urls"]) {
		if u, err := endpointURL(raw); err == nil {
			urls = append(urls, u)
		}
	}
	return urls
}

func orUnknown(v string) string {
	if v == "" {
		return "(unknown)"
	}
	return v
}

// certificate loads the TLS certificate and key from the state directory,
// making a self-signed pair when there is none, and returns the
// certificate's SHA-256 fingerprint as the console shows it.
func (s *setupServer) certificate() (tls.Certificate, string, error) {
	crt, key := filepath.Join(s.stateDir, setupCertFile), filepath.Join(s.stateDir, setupKeyFile)
	if _, err := os.Stat(crt); errors.Is(err, os.ErrNotExist) {
		if err := makeSelfSigned(crt, key, s.now()); err != nil {
			return tls.Certificate{}, "", err
		}
	}
	cert, err := tls.LoadX509KeyPair(crt, key)
	if err != nil {
		return tls.Certificate{}, "", fmt.Errorf("TLS certificate in %s: %w", s.stateDir, err)
	}
	return cert, fingerprint(cert.Certificate[0]), nil
}

func makeSelfSigned(crtPath, keyPath string, now time.Time) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "kurnik-appliance"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(crtPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
}

// fingerprint is a certificate's SHA-256 as colon-separated upper-case hex,
// the form openssl and the Proxmox web interface show.
func fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(sum))
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// outboundAddress is the address this machine uses towards other networks;
// no packet is sent.
func outboundAddress() string {
	c, err := net.Dial("udp", "192.0.2.1:9")
	if err != nil {
		return ""
	}
	defer func() { _ = c.Close() }()
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}

func hostPort(addr, listen string) string {
	_, port, _ := net.SplitHostPort(listen)
	if addr == "" {
		addr = "<address>"
	}
	if port == "" || port == "443" {
		return addr
	}
	return net.JoinHostPort(addr, port)
}

func readSMBIOSUUID() (string, error) {
	b, err := os.ReadFile("/sys/class/dmi/id/product_uuid")
	return strings.TrimSpace(string(b)), err
}

// execInit runs this binary's init command.
func execInit(ctx context.Context, args []string, stdin string, out io.Writer) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, self, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd.Run()
}

// lineWriter calls fn for every complete line written to it.
type lineWriter struct {
	mu  sync.Mutex
	buf []byte
	fn  func(string)
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := strings.IndexByte(string(l.buf), '\n')
		if i < 0 {
			return len(p), nil
		}
		l.fn(strings.TrimRight(string(l.buf[:i]), "\r"))
		l.buf = l.buf[i+1:]
	}
}

func (l *lineWriter) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		l.fn(string(l.buf))
		l.buf = nil
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{keyError: msg})
}

// readTokenFrom reads one token line from r (kurnik init --token-file -).
func readTokenFrom(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return line, nil
}
