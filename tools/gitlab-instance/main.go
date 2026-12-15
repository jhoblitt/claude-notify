// Command gitlab-instance runs a disposable GitLab EE 16.11 with podman on
// this machine, for the live GitLab specs (`make test-gitlab`).
//
//	gitlab-instance up             build the instance, or finish building it
//	gitlab-instance seed           reset both projects to the seed repository
//	gitlab-instance down [--images] [--force]
//
// It works on the directory it is run from: `.gitlab-live/` there holds the
// certificate, the tokens and the env file the specs read, and every podman
// object carries that directory in a label, so another checkout's instance is
// left alone. The tool only talks to podman and to 127.0.0.1:8943.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	gitlabImage = "docker.io/gitlab/gitlab-ee:16.11.10-ee.0"
	runnerImage = "docker.io/gitlab/gitlab-runner:v16.11.4"

	// name is the pod's and the network's; the containers and volumes
	// extend it.
	name       = "claude-notify-gitlab"
	serverName = name + "-server"
	runnerName = name + "-runner"
	ownerLabel = "io.github.jhoblitt.claude-notify.gitlab-instance.dir"

	web       = "https://localhost:8943"
	published = "127.0.0.1:8943:8943"
	dialAddr  = "127.0.0.1:8943"

	liveDir   = ".gitlab-live"
	serverTLS = "/gitlab-live-tls"
	runnerCA  = "/gitlab-live-ca.crt"

	usage = "usage: gitlab-instance up | seed | down [--images] [--force]"
)

// omnibusConfig is GITLAB_OMNIBUS_CONFIG: the tool's own certificate instead
// of Let's Encrypt, readiness answered to any source (only 127.0.0.1 is
// published), and what phones home switched off where Omnibus can do it; the
// rest is switched off through the application settings in settings.
const omnibusConfig = `external_url '` + web + `'
letsencrypt['enable'] = false
nginx['ssl_certificate'] = '` + serverTLS + `/server.crt'
nginx['ssl_certificate_key'] = '` + serverTLS + `/server.key'
gitlab_rails['monitoring_whitelist'] = ['0.0.0.0/0', '::/0']
gitlab_rails['usage_ping_enabled'] = false
gitlab_rails['seat_link_enabled'] = false
prometheus_monitoring['enable'] = false
gitlab_kas['enable'] = false
puma['worker_processes'] = 2
`

// settings switches off, in the application settings, what Omnibus cannot:
// the version check, service ping, Gravatar, Snowplow, the runner version
// check, and sign-up.
var settings = map[string]any{
	"version_check_enabled":          false,
	"usage_ping_enabled":             false,
	"gravatar_enabled":               false,
	"snowplow_enabled":               false,
	"update_runner_versions_enabled": false,
	"signup_enabled":                 false,
}

type volume struct{ name, container, path string }

// volumes are named for every VOLUME the two images declare, so podman makes
// no anonymous volume that down could not name.
var volumes = []volume{
	{name + "-config", serverName, "/etc/gitlab"},
	{name + "-logs", serverName, "/var/log/gitlab"},
	{name + "-data", serverName, "/var/opt/gitlab"},
	{name + "-runner-config", runnerName, "/etc/gitlab-runner"},
	{name + "-runner-home", runnerName, "/home/gitlab-runner"},
}

type account struct {
	user   string
	scopes []string
	access int // in grp/sub/app; 0 is no membership
}

var accounts = []account{
	{"notify", []string{"read_api"}, 30},
	{"alice", []string{"api"}, 30},
	{"bob", []string{"api"}, 40},
	{"carol", []string{"api"}, 20},
	{"dave", []string{"api"}, 0},
}

// projects are public, as are their groups, so that a user with no
// membership can comment.
var projects = []string{"grp/sub/app", "notify/own"}

// ciConfig is the seed's pipeline: a passing, a failing, an allowed-to-fail,
// a manual and an on_failure job, run on merge-request events. Every job runs
// on the instance's shell runner and only echoes and exits, and
// GIT_STRATEGY none skips the clone, so no job uses the network.
const ciConfig = `# Every job only echoes and exits; no job uses the network.
variables:
  GIT_STRATEGY: none
workflow:
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
stages: [test, cleanup]
passing:
  stage: test
  script: [echo passing]
failing:
  stage: test
  script: [echo failing, exit 1]
allowed-to-fail:
  stage: test
  allow_failure: true
  script: [echo allowed to fail, exit 1]
manual:
  stage: test
  when: manual
  script: [echo manual]
on-failure:
  stage: cleanup
  when: on_failure
  script: [echo on failure]
`

var seedFiles = map[string]string{
	".gitlab-ci.yml": ciConfig,
	"README.md":      "A project of the disposable GitLab that claude-notify's live specs read.\n",
}

// Cmd is one command the tool runs. A Secret command carries a token in its
// arguments or input, so its error leaves out what the command printed.
type Cmd struct {
	Name   string
	Args   []string
	Stdin  []byte
	Secret bool
}

// Runner runs a command and returns its standard output. A command that ran
// and failed returns an error with an ExitCode method, as *exec.ExitError.
type Runner interface {
	Run(ctx context.Context, c Cmd) ([]byte, error)
}

// Instance is the disposable GitLab brought up from Dir.
type Instance struct {
	// Dir is the absolute directory the instance belongs to.
	Dir    string
	Runner Runner
	Out    io.Writer
	// Client reaches GitLab; nil builds one that trusts only the instance's
	// certificate authority and dials only 127.0.0.1:8943.
	Client *http.Client
	// Base is the web base requests go to.
	Base string
	// Poll is how often readiness is asked, ReadyWithin how long for.
	Poll, ReadyWithin time.Duration

	rootToken string
}

// DownOptions are down's flags.
type DownOptions struct {
	// Images also removes the two images.
	Images bool
	// Force removes an instance another directory brought up.
	Force bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("gitlab-instance "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts DownOptions
	if args[0] == "down" {
		fs.BoolVar(&opts.Images, "images", false, "also remove the two images")
		fs.BoolVar(&opts.Force, "force", false, "remove an instance another directory brought up")
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "gitlab-instance:", err)
		return 1
	}
	in := &Instance{
		Dir: dir, Runner: execRunner{}, Out: stdout, Base: web,
		Poll: 10 * time.Second, ReadyWithin: 20 * time.Minute,
	}
	switch args[0] {
	case "up":
		err = in.Up(ctx)
	case "seed":
		err = in.Seed(ctx)
	case "down":
		err = in.Down(ctx, opts)
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "gitlab-instance:", err)
		return 1
	}
	return 0
}

// Up builds the instance from nothing, or finishes building it: every step
// first checks whether its result is already there.
func (in *Instance) Up(ctx context.Context) error {
	if err := in.checkOwner(ctx); err != nil {
		return err
	}
	if err := os.MkdirAll(in.live("tokens"), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", liveDir, err)
	}
	if err := in.ensureCerts(ctx); err != nil {
		return err
	}
	if err := in.ensurePodman(ctx); err != nil {
		return err
	}
	if err := in.waitReady(ctx); err != nil {
		return err
	}
	if err := in.ensureRootToken(ctx); err != nil {
		return err
	}
	if err := in.call(ctx, http.MethodPut, "/application/settings", settings, nil); err != nil {
		return fmt.Errorf("switching off what phones home: %w", err)
	}
	if err := in.ensureAccounts(ctx); err != nil {
		return err
	}
	if err := in.ensureRunner(ctx); err != nil {
		return err
	}
	if err := in.seed(ctx); err != nil {
		return err
	}
	if err := in.writeEnv(); err != nil {
		return err
	}
	in.say("up: ready at %s; the specs' environment is %s", web, in.live("env"))
	return nil
}

// Seed resets both projects to the seed repository.
func (in *Instance) Seed(ctx context.Context) error {
	if err := in.checkOwner(ctx); err != nil {
		return err
	}
	return in.seed(ctx)
}

// Down removes the pod, its containers, the volumes, the network and
// .gitlab-live/, each only if it is there, and given Images the two images.
func (in *Instance) Down(ctx context.Context, o DownOptions) error {
	if !o.Force {
		if err := in.checkOwner(ctx); err != nil {
			return err
		}
	}
	if err := in.removeIf(ctx, "pod", name, "pod", "rm", "--force", "--time", "10", name); err != nil {
		return err
	}
	for _, v := range volumes {
		if err := in.removeIf(ctx, "volume", v.name, "volume", "rm", v.name); err != nil {
			return err
		}
	}
	if err := in.removeIf(ctx, "network", name, "network", "rm", name); err != nil {
		return err
	}
	if err := os.RemoveAll(in.live()); err != nil {
		return fmt.Errorf("removing %s: %w", liveDir, err)
	}
	if o.Images {
		for _, image := range []string{gitlabImage, runnerImage} {
			if err := in.removeIf(ctx, "image", image, "rmi", image); err != nil {
				return err
			}
		}
	}
	in.say("down: done")
	return nil
}

func (in *Instance) removeIf(ctx context.Context, kind, object string, args ...string) error {
	ok, err := in.exists(ctx, kind, object)
	if err != nil || !ok {
		return err
	}
	in.say("down: removing %s %s", kind, object)
	_, err = in.podman(ctx, args...)
	return err
}

// checkOwner refuses an instance whose network or pod another directory
// brought up.
func (in *Instance) checkOwner(ctx context.Context) error {
	for _, kind := range []string{"network", "pod"} {
		ok, err := in.exists(ctx, kind, name)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		out, err := in.podman(ctx, kind, "inspect", "--format", `{{index .Labels "`+ownerLabel+`"}}`, name)
		if err != nil {
			return err
		}
		if owner := strings.TrimSpace(string(out)); owner != in.Dir {
			return fmt.Errorf("the instance belongs to %s; run this from there, or remove it with down --force", owner)
		}
	}
	return nil
}

func (in *Instance) ensurePodman(ctx context.Context) error {
	for _, image := range []string{gitlabImage, runnerImage} {
		if err := in.createIf(ctx, "image", image, "pull", image); err != nil {
			return err
		}
	}
	// no_default_route and no DNS leave the containers no way off this
	// machine; --internal would too, but it stops the published port.
	if err := in.createIf(ctx, "network", name, "network", "create", "--disable-dns",
		"--opt", "no_default_route=1", "--label", ownerLabel+"="+in.Dir, name); err != nil {
		return err
	}
	for _, v := range volumes {
		if err := in.createIf(ctx, "volume", v.name, "volume", "create", "--label", ownerLabel+"="+in.Dir, v.name); err != nil {
			return err
		}
	}
	if err := in.createIf(ctx, "pod", name, "pod", "create", "--name", name, "--network", name,
		"--publish", published, "--shm-size", "256m", "--label", ownerLabel+"="+in.Dir); err != nil {
		return err
	}
	server := []string{
		"create", "--pod", name, "--name", serverName,
		"--label", ownerLabel + "=" + in.Dir, "--env", "GITLAB_OMNIBUS_CONFIG=" + omnibusConfig,
	}
	server = append(append(server, mounts(serverName)...), gitlabImage)
	created, err := in.createdIf(ctx, serverName, server...)
	if err != nil {
		return err
	}
	if created {
		if _, err = in.podman(ctx, "cp", in.live("tls"), serverName+":"+serverTLS); err != nil {
			return err
		}
	}
	runner := []string{"create", "--pod", name, "--name", runnerName, "--label", ownerLabel + "=" + in.Dir}
	runner = append(append(runner, mounts(runnerName)...), runnerImage)
	if created, err = in.createdIf(ctx, runnerName, runner...); err != nil {
		return err
	}
	if created {
		if _, err = in.podman(ctx, "cp", in.live("ca.pem"), runnerName+":"+runnerCA); err != nil {
			return err
		}
	}
	in.say("up: starting pod %s", name)
	_, err = in.podman(ctx, "pod", "start", name)
	return err
}

func mounts(container string) []string {
	var args []string
	for _, v := range volumes {
		if v.container == container {
			args = append(args, "--volume", v.name+":"+v.path)
		}
	}
	return args
}

func (in *Instance) createIf(ctx context.Context, kind, object string, args ...string) error {
	ok, err := in.exists(ctx, kind, object)
	if err != nil || ok {
		return err
	}
	in.say("up: creating %s %s", kind, object)
	_, err = in.podman(ctx, args...)
	return err
}

func (in *Instance) createdIf(ctx context.Context, container string, args ...string) (bool, error) {
	ok, err := in.exists(ctx, "container", container)
	if err != nil || ok {
		return false, err
	}
	in.say("up: creating container %s", container)
	_, err = in.podman(ctx, args...)
	return err == nil, err
}

func (in *Instance) exists(ctx context.Context, kind, object string) (bool, error) {
	_, err := in.podman(ctx, kind, "exists", object)
	if code := exitCode(err); code == 1 {
		return false, nil
	}
	return err == nil, err
}

func (in *Instance) podman(ctx context.Context, args ...string) ([]byte, error) {
	return in.Runner.Run(ctx, Cmd{Name: "podman", Args: args})
}

func exitCode(err error) int {
	var e interface{ ExitCode() int }
	if errors.As(err, &e) {
		return e.ExitCode()
	}
	return -1
}

func (in *Instance) live(elem ...string) string {
	return filepath.Join(append([]string{in.Dir, liveDir}, elem...)...)
}

func (in *Instance) say(format string, args ...any) {
	fmt.Fprintf(in.Out, format+"\n", args...)
}

// ensureCerts writes a certificate authority and a server certificate for
// localhost signed by it. The authority's key is never written: nothing else
// is ever signed with it.
func (in *Instance) ensureCerts(ctx context.Context) error {
	paths := []string{in.live("ca.pem"), in.live("tls", "server.crt"), in.live("tls", "server.key")}
	missing := slices.ContainsFunc(paths, func(p string) bool {
		_, err := os.Stat(p)
		return err != nil
	})
	if !missing {
		return nil
	}
	if ok, err := in.exists(ctx, "container", serverName); err != nil || ok {
		if err == nil {
			err = fmt.Errorf("the instance's certificate is missing from %s; run down first", in.live())
		}
		return err
	}
	in.say("up: writing a certificate for localhost")
	if err := os.MkdirAll(in.live("tls"), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", in.live("tls"), err)
	}
	ca, leaf, key, err := newCerts(time.Now())
	if err != nil {
		return err
	}
	for i, data := range [][]byte{ca, append(slices.Clone(leaf), ca...), key} {
		if err := os.WriteFile(paths[i], data, 0o600); err != nil {
			return fmt.Errorf("writing %s: %w", paths[i], err)
		}
	}
	return nil
}

func newCerts(now time.Time) (caPEM, leafPEM, keyPEM []byte, err error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("generating a key: %w", err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("generating a key: %w", err)
	}
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "claude-notify disposable GitLab CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(1, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("signing the authority: %w", err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("signing the server certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("encoding the server key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

func (in *Instance) waitReady(ctx context.Context) error {
	in.say("up: waiting for GitLab to answer, for at most %s", in.ReadyWithin)
	ctx, cancel := context.WithTimeout(ctx, in.ReadyWithin)
	defer cancel()
	tick := time.NewTicker(in.Poll)
	defer tick.Stop()
	for {
		if in.ready(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("GitLab was not ready within %s", in.ReadyWithin)
		case <-tick.C:
		}
	}
}

func (in *Instance) ready(ctx context.Context) bool {
	client, err := in.client()
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, in.Base+"/-/readiness", http.NoBody)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	var body struct{ Status string }
	decoded := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body)
	if errors.Join(decoded, resp.Body.Close()) != nil {
		return false
	}
	return resp.StatusCode == http.StatusOK && body.Status == "ok"
}

func (in *Instance) client() (*http.Client, error) {
	if in.Client != nil {
		return in.Client, nil
	}
	data, err := os.ReadFile(in.live("ca.pem"))
	if err != nil {
		return nil, fmt.Errorf("reading the certificate authority: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, errors.New("the certificate authority holds no certificate")
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	in.Client = &http.Client{
		Timeout: 2 * time.Minute,
		Transport: &http.Transport{
			// Whatever the URL names, the connection goes to the instance
			// and never through a proxy.
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "tcp4", dialAddr)
			},
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return in.Client, nil
}

// statusError is a GitLab answer outside 2xx.
type statusError struct {
	method, path string
	status       int
	body         string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s %s: %d %s: %s", e.method, e.path, e.status, http.StatusText(e.status), e.body)
}

func notFound(err error) bool {
	var s *statusError
	return errors.As(err, &s) && s.status == http.StatusNotFound
}

// call sends one REST request as root; out, when not nil, receives the JSON
// answer, or the raw body for a *[]byte.
func (in *Instance) call(ctx context.Context, method, path string, body, out any) error {
	client, err := in.client()
	if err != nil {
		return err
	}
	if in.rootToken == "" {
		data, readErr := os.ReadFile(in.live("tokens", "root"))
		if readErr != nil {
			return fmt.Errorf("reading root's token: %w", readErr)
		}
		in.rootToken = strings.TrimSpace(string(data))
	}
	var reader io.Reader = http.NoBody
	if body != nil {
		data, encErr := json.Marshal(body)
		if encErr != nil {
			return fmt.Errorf("encoding %s %s: %w", method, path, encErr)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, in.Base+"/api/v4"+path, reader)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	req.Header.Set("PRIVATE-TOKEN", in.rootToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &statusError{method, path, resp.StatusCode, string(data[:min(len(data), 300)])}
	}
	switch out := out.(type) {
	case nil:
		return nil
	case *[]byte:
		*out = data
		return nil
	default:
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decoding %s %s: %w", method, path, err)
		}
		return nil
	}
}

// newToken is a personal access token in GitLab's own format.
func newToken() string {
	return "glpat-" + rand.Text()[:20]
}

func (in *Instance) ensureRootToken(ctx context.Context) error {
	path := in.live("tokens", "root")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	in.say("up: creating root's token")
	token := newToken()
	script := `t = STDIN.read.strip
u = User.find_by_username!('root')
u.personal_access_tokens.where(name: 'gitlab-instance').each(&:revoke!)
pat = u.personal_access_tokens.build(name: 'gitlab-instance', scopes: [:api, :sudo], expires_at: 30.days.from_now)
pat.set_token(t)
pat.save!
puts 'ok'`
	if _, err := in.Runner.Run(ctx, Cmd{
		Name: "podman", Args: []string{"exec", "-i", serverName, "gitlab-rails", "runner", script},
		Stdin: []byte(token + "\n"), Secret: true,
	}); err != nil {
		return fmt.Errorf("creating root's token: %w", err)
	}
	return writeSecret(path, token)
}

func writeSecret(path, value string) error {
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

type object struct {
	ID int `json:"id"`
}

func expiry() string { return time.Now().AddDate(0, 0, 30).Format(time.DateOnly) }

func (in *Instance) ensureAccounts(ctx context.Context) error {
	ids := map[string]int{}
	for _, a := range accounts {
		var found []object
		if err := in.call(ctx, http.MethodGet, "/users?username="+a.user, nil, &found); err != nil {
			return err
		}
		if len(found) == 0 {
			in.say("up: creating user %s", a.user)
			var u object
			if err := in.call(ctx, http.MethodPost, "/users", map[string]any{
				"username": a.user, "name": a.user, "email": a.user + "@example.invalid",
				"force_random_password": true, "skip_confirmation": true,
			}, &u); err != nil {
				return err
			}
			found = []object{u}
		}
		ids[a.user] = found[0].ID
		path := in.live("tokens", a.user)
		if _, err := os.Stat(path); err == nil {
			continue
		}
		in.say("up: creating %s's token", a.user)
		var t struct{ Token string }
		if err := in.call(ctx, http.MethodPost, "/users/"+strconv.Itoa(found[0].ID)+"/personal_access_tokens",
			map[string]any{"name": "gitlab-instance", "scopes": a.scopes, "expires_at": expiry()}, &t); err != nil {
			return err
		}
		if err := writeSecret(path, t.Token); err != nil {
			return err
		}
	}
	grp, err := in.ensureGroup(ctx, "grp", "grp", 0)
	if err != nil {
		return err
	}
	sub, err := in.ensureGroup(ctx, "grp/sub", "sub", grp)
	if err != nil {
		return err
	}
	app, err := in.ensureProject(ctx, "grp/sub/app", "/projects",
		map[string]any{"name": "app", "path": "app", "namespace_id": sub, "visibility": "public"})
	if err != nil {
		return err
	}
	if _, err := in.ensureProject(ctx, "notify/own", "/projects/user/"+strconv.Itoa(ids["notify"]),
		map[string]any{"name": "own", "path": "own", "visibility": "public"}); err != nil {
		return err
	}
	for _, a := range accounts {
		if a.access == 0 {
			continue
		}
		members := "/projects/" + strconv.Itoa(app) + "/members"
		err := in.call(ctx, http.MethodGet, members+"/"+strconv.Itoa(ids[a.user]), nil, nil)
		if !notFound(err) {
			if err != nil {
				return err
			}
			continue
		}
		in.say("up: adding %s to grp/sub/app", a.user)
		if err := in.call(ctx, http.MethodPost, members,
			map[string]any{"user_id": ids[a.user], "access_level": a.access}, nil); err != nil {
			return err
		}
	}
	path := in.live("tokens", "bot")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	in.say("up: creating grp/sub/app's project access token")
	var t struct{ Token string }
	if err := in.call(ctx, http.MethodPost, "/projects/"+strconv.Itoa(app)+"/access_tokens", map[string]any{
		"name": "bot", "scopes": []string{"api"}, "access_level": 40, "expires_at": expiry(),
	}, &t); err != nil {
		return err
	}
	return writeSecret(path, t.Token)
}

func (in *Instance) ensureGroup(ctx context.Context, full, path string, parent int) (int, error) {
	var g object
	err := in.call(ctx, http.MethodGet, "/groups/"+url.PathEscape(full), nil, &g)
	if !notFound(err) {
		return g.ID, err
	}
	in.say("up: creating group %s", full)
	body := map[string]any{"name": path, "path": path, "visibility": "public"}
	if parent != 0 {
		body["parent_id"] = parent
	}
	err = in.call(ctx, http.MethodPost, "/groups", body, &g)
	return g.ID, err
}

func (in *Instance) ensureProject(ctx context.Context, full, create string, body map[string]any) (int, error) {
	var p object
	err := in.call(ctx, http.MethodGet, "/projects/"+url.PathEscape(full), nil, &p)
	if !notFound(err) {
		return p.ID, err
	}
	in.say("up: creating project %s", full)
	err = in.call(ctx, http.MethodPost, create, body, &p)
	return p.ID, err
}

// ensureRunner registers the runner container as an instance runner with a
// shell executor, trusting the instance's certificate authority.
func (in *Instance) ensureRunner(ctx context.Context) error {
	_, err := in.Runner.Run(ctx, Cmd{Name: "podman", Args: []string{
		"exec", runnerName, "grep", "-q", `^\[\[runners\]\]`, "/etc/gitlab-runner/config.toml",
	}})
	if err == nil {
		return nil
	}
	if exitCode(err) < 1 {
		return err
	}
	in.say("up: registering the runner")
	script := `r = Ci::Runner.create!(runner_type: :instance_type, registration_type: :authenticated_user,
  creator_id: User.find_by_username!('root').id, run_untagged: true, description: '` + name + `')
print "TOKEN:" + r.token`
	out, err := in.Runner.Run(ctx, Cmd{
		Name: "podman", Args: []string{"exec", "-i", serverName, "gitlab-rails", "runner", script}, Secret: true,
	})
	if err != nil {
		return fmt.Errorf("creating the runner: %w", err)
	}
	_, token, ok := strings.Cut(string(out), "TOKEN:")
	if !ok {
		token = string(out)
	}
	if _, err := in.Runner.Run(ctx, Cmd{Name: "podman", Args: []string{
		"exec", runnerName, "gitlab-runner", "register", "--non-interactive",
		"--url", web, "--token", strings.TrimSpace(token), "--executor", "shell",
		"--tls-ca-file", runnerCA, "--name", name,
	}, Secret: true}); err != nil {
		return fmt.Errorf("registering the runner: %w", err)
	}
	return nil
}

func (in *Instance) seed(ctx context.Context) error {
	for _, full := range projects {
		var p object
		if err := in.call(ctx, http.MethodGet, "/projects/"+url.PathEscape(full), nil, &p); err != nil {
			return err
		}
		if err := in.seedProject(ctx, full, "/projects/"+strconv.Itoa(p.ID)); err != nil {
			return err
		}
	}
	return nil
}

type branch struct {
	Name    string
	Default bool
}

// seedRounds bounds the passes over a list that each pass should empty, so a
// merge request that will not close or a branch that will not go is an error
// rather than a loop.
const seedRounds = 20

// seedProject closes the open merge requests, deletes every branch but the
// default one, and makes the default branch hold exactly seedFiles.
func (in *Instance) seedProject(ctx context.Context, full, project string) error {
	for round := 0; ; round++ {
		if round == seedRounds {
			return fmt.Errorf("merge requests in %s are still open after %d passes", full, seedRounds)
		}
		var open []struct{ IID int }
		if err := in.call(ctx, http.MethodGet, project+"/merge_requests?state=opened&per_page=100", nil, &open); err != nil {
			return err
		}
		if len(open) == 0 {
			break
		}
		in.say("seed: closing %d merge requests in %s", len(open), full)
		for _, mr := range open {
			if err := in.call(ctx, http.MethodPut, project+"/merge_requests/"+strconv.Itoa(mr.IID),
				map[string]any{"state_event": "close"}, nil); err != nil {
				return err
			}
		}
	}
	for round := 0; ; round++ {
		if round == seedRounds {
			return fmt.Errorf("branches in %s are still there after %d passes", full, seedRounds)
		}
		var branches []branch
		if err := in.call(ctx, http.MethodGet, project+"/repository/branches?per_page=100", nil, &branches); err != nil {
			return err
		}
		branches = slices.DeleteFunc(branches, func(b branch) bool { return b.Default })
		if len(branches) == 0 {
			break
		}
		in.say("seed: deleting %d branches in %s", len(branches), full)
		for _, b := range branches {
			// The list can name a branch for a moment after its deletion, so
			// a branch already gone is not an error.
			err := in.call(ctx, http.MethodDelete, project+"/repository/branches/"+url.PathEscape(b.Name), nil, nil)
			if err != nil && !notFound(err) {
				return err
			}
		}
	}
	var tree []struct{ Path, Type string }
	err := in.call(ctx, http.MethodGet, project+"/repository/tree?ref=main&recursive=true&per_page=100", nil, &tree)
	if err != nil && !notFound(err) {
		return err
	}
	var actions []map[string]string
	have := map[string]bool{}
	for _, f := range tree {
		if f.Type != "blob" {
			continue
		}
		have[f.Path] = true
		if _, keep := seedFiles[f.Path]; !keep {
			actions = append(actions, map[string]string{"action": "delete", "file_path": f.Path})
		}
	}
	for _, path := range slices.Sorted(maps.Keys(seedFiles)) {
		action := "create"
		if have[path] {
			var content []byte
			if err := in.call(ctx, http.MethodGet, project+"/repository/files/"+url.PathEscape(path)+"/raw?ref=main", nil, &content); err != nil {
				return err
			}
			if string(content) == seedFiles[path] {
				continue
			}
			action = "update"
		}
		actions = append(actions, map[string]string{"action": action, "file_path": path, "content": seedFiles[path]})
	}
	if len(actions) == 0 {
		return nil
	}
	in.say("seed: resetting %s", full)
	return in.call(ctx, http.MethodPost, project+"/repository/commits", map[string]any{
		"branch": "main", "commit_message": "Reset to the seed", "actions": actions,
	}, nil)
}

// envLines are the env file's lines, in the order written.
func (in *Instance) envLines() []string {
	lines := []string{
		"CLAUDE_NOTIFY_GITLAB_WEB=" + web,
		"CLAUDE_NOTIFY_GITLAB_API=" + web + "/api",
		"CLAUDE_NOTIFY_GITLAB_CA=" + in.live("ca.pem"),
		"CLAUDE_NOTIFY_GITLAB_ACCOUNT=notify",
	}
	users := []string{"root"}
	for _, a := range accounts {
		users = append(users, a.user)
	}
	for _, u := range append(users, "bot") {
		lines = append(lines, "CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_"+strings.ToUpper(u)+"="+in.live("tokens", u))
	}
	return lines
}

func (in *Instance) writeEnv() error {
	return writeSecret(in.live("env"), strings.Join(in.envLines(), "\n")+"\n")
}

// execRunner runs commands on this machine.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, c Cmd) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...) //nolint:gosec // the tool's own fixed commands, with no shell
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	what := strings.Join(append([]string{c.Name}, c.Args[:min(2, len(c.Args))]...), " ")
	if c.Secret {
		return out, fmt.Errorf("%s: %w", what, err)
	}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	return out, fmt.Errorf("%s: %w: %s", what, err, lines[len(lines)-1])
}
