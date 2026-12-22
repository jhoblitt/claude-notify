package cli_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/control/controlfakes"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/digest/digestfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

const (
	timeout = 5 * time.Second
	polling = 10 * time.Millisecond
)

// home is the spec's stand-in for the user's home; every directory the
// commands look in by default is under it.
var home string

// gitHubOnly is the hosts block of a configuration whose one host is
// github.com.
const gitHubOnly = "hosts:\n  github.com: {provider: github}\n"

// Every spec runs with a fresh home and XDG directories, and with no
// variable from the session or the configuration of whoever runs the suite,
// so nothing reads or writes the real ~/.claude, ~/.config or runtime dir.
// Its default config file has github.com read, as a user's must.
var _ = BeforeEach(func() {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "CLAUDE_NOTIFY_") || strings.HasPrefix(k, "CLAUDE_CODE_") || k == "CLAUDE_CONFIG_DIR" ||
			k == cli.EnvPluginHook || k == cli.EnvOldPluginHook {
			GinkgoT().Setenv(k, "")
			Expect(os.Unsetenv(k)).To(Succeed())
		}
	}
	home = GinkgoT().TempDir()
	GinkgoT().Setenv("HOME", home)
	GinkgoT().Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	GinkgoT().Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	GinkgoT().Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))
	writeFile(configPath(), gitHubOnly)
})

// runtimeDir is the spec's $XDG_RUNTIME_DIR.
func runtimeDir() string { return filepath.Join(home, "run") }

// startDaemon serves a fake daemon on the spec's control socket, answering
// with answer, until the spec ends.
func startDaemon(answer func(control.Request) control.Response) *controlfakes.FakeHandler {
	l, err := control.Listen(context.Background(), control.SocketPath(runtimeDir()))
	Expect(err).NotTo(HaveOccurred())
	h := &controlfakes.FakeHandler{}
	h.HandleStub = func(_ context.Context, r control.Request) control.Response { return answer(r) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx, h) }()
	DeferCleanup(func() {
		cancel()
		Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
	})
	return h
}

// serveHandler serves h itself on the spec's control socket until the spec
// ends, so a monitor request reaches a handler that streams.
func serveHandler(h control.Handler) {
	GinkgoHelper()
	l, err := control.Listen(context.Background(), control.SocketPath(runtimeDir()))
	Expect(err).NotTo(HaveOccurred())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx, h) }()
	DeferCleanup(func() {
		cancel()
		Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
	})
}

// requests returns every request h was given, in order.
func requests(h *controlfakes.FakeHandler) []control.Request {
	out := make([]control.Request, h.HandleCallCount())
	for i := range out {
		_, out[i] = h.HandleArgsForCall(i)
	}
	return out
}

// rig is a real daemon, deliverer and policy over Hosts and Store, for
// Sessions, each registered and idle in the live listing the deliverer reads.
// Lookup, Reflog and Clock may be nil: no subscriber is then inferred, no
// subject bound as committed to, and the system clock read. Events, when set,
// is the log the daemon and the deliverer share; Names gives the sessions'
// names in both live listings, the daemon's own being empty with none.
type rig struct {
	Hosts    []daemon.Host
	Policy   *policy.Policy
	Store    *registry.Store
	Sessions []session.Registration
	Sender   deliver.Sender
	Lookup   daemon.Lookup
	Reflog   daemon.Reflog
	Clock    daemon.Clock
	Logger   *slog.Logger
	Config   daemon.Config
	Events   *monitor.Log
	Names    map[string]string
}

// serve makes the daemon and serves it on the spec's control socket until
// the spec ends.
func (r rig) serve(ctx context.Context) *daemon.Daemon {
	GinkgoHelper()
	d := r.build()
	if r.Events != nil {
		serveHandler(d)
	} else {
		startDaemon(func(req control.Request) control.Response { return d.Handle(ctx, req) })
	}
	return d
}

// build makes the daemon without serving it.
func (r rig) build() *daemon.Daemon {
	GinkgoHelper()
	registered := func(id string) (session.Registration, bool) {
		i := slices.IndexFunc(r.Sessions, func(s session.Registration) bool { return s.ID == id })
		if i < 0 {
			return session.Registration{}, false
		}
		return r.Sessions[i], true
	}
	sessions := &deliverfakes.FakeSessions{}
	sessions.GetCalls(registered)
	live := make([]session.Live, len(r.Sessions))
	for i, s := range r.Sessions {
		live[i] = session.Live{PID: s.PID, SessionID: s.ID, Status: session.StatusIdle, Name: r.Names[s.ID]}
	}
	lister := &deliverfakes.FakeLister{}
	lister.LiveReturns(live, nil)
	var clock deliver.Clock
	if r.Clock != nil {
		clock = r.Clock
	}
	deps := deliver.Deps{
		Sender: r.Sender, Lister: lister, Sessions: sessions, Budget: r.Policy, Trust: r.Policy, Store: r.Store,
		Clock: clock, Authors: r.Policy, Logger: r.Logger,
	}
	if r.Events != nil {
		deps.Events = r.Events
	}
	dl := deliver.New(deps, deliver.Options{})
	directory := &daemonfakes.FakeDirectory{}
	directory.GetCalls(registered)
	named := &daemonfakes.FakeLister{}
	if r.Names != nil {
		var listed []session.Live
		for _, s := range r.Sessions {
			listed = append(listed, session.Live{PID: s.PID, SessionID: s.ID, Status: session.StatusIdle, Name: r.Names[s.ID]})
		}
		named.LiveReturns(listed, nil)
	}
	d, err := daemon.New(daemon.Deps{
		Hosts: r.Hosts, Store: r.Store, Policy: r.Policy, Deliverer: dl, Sessions: directory,
		Lister: named, Lookup: r.Lookup, Reflog: r.Reflog, Clock: r.Clock, Logger: r.Logger, Events: r.Events,
	}, r.Config)
	Expect(err).NotTo(HaveOccurred())
	return d
}

// bare is a provider with the toy's words that declares no derived subjects
// and reports no commits.
type bare struct{ *toy.Provider }

func (b bare) Declaration() forge.Declaration {
	d := b.Provider.Declaration()
	d.Name, d.Title, d.Derived, d.Commits = "bare", "Bare", nil, nil
	return d
}

// hostTable is a provider table for TestEdges: github.com, read by GitHub;
// toy.test, read by the toy p; and bare.test, read by a bare provider with a
// toy of its own, b.
type hostTable struct {
	p, b *toy.Provider
}

func newHostTable() hostTable { return hostTable{p: toy.New(), b: toy.New()} }

func (t hostTable) providers() (*forge.Registry, []forge.Host) {
	reg, err := forge.NewRegistry(github.New(), t.p, bare{t.b})
	Expect(err).NotTo(HaveOccurred())
	return reg, []forge.Host{
		{Name: "github.com", Provider: "github", Web: "https://github.com"},
		{Name: "toy.test", Provider: "toy", Web: "https://toy.test"},
		{Name: "bare.test", Provider: "bare", Web: "https://bare.test"},
	}
}

// gitHubAuthors is a fake digest.Authors that words every host as
// github.com.
func gitHubAuthors() *digestfakes.FakeAuthors {
	a := &digestfakes.FakeAuthors{}
	a.WordingReturns(github.Declaration(), "https://github.com", true)
	a.ProvidersReturns([]forge.Declaration{github.Declaration()})
	return a
}

// syncBuffer is a buffer safe to read while a command writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// specClock is a clock a spec moves by hand.
type specClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *specClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *specClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// gitHubThread is a pull request the GitHub fake knows: its detection, its
// content and its head's checks.
type gitHubThread struct {
	det     forge.Detection
	content forge.Content
	checks  forge.HeadChecks
}

// gitHubReader is a reader of github.com that knows only the threads known
// returns when it is read, reads as login with a budget well above the
// floor, and finds no derived subject, no original and no commit by the
// account.
func gitHubReader(login string, known func() []gitHubThread) *daemonfakes.FakeForge {
	find := func(match func(gitHubThread) bool) (gitHubThread, bool) {
		threads := known()
		i := slices.IndexFunc(threads, match)
		if i < 0 {
			return gitHubThread{}, false
		}
		return threads[i], true
	}
	byNode := func(id string) (gitHubThread, bool) {
		return find(func(t gitHubThread) bool { return t.det.NodeID == id })
	}
	byRef := func(ref forge.ThreadRef) (gitHubThread, bool) {
		return find(func(t gitHubThread) bool {
			return strings.EqualFold(t.det.Ref.Repo, ref.Repo) && t.det.Ref.Number == ref.Number && ref.Space == ""
		})
	}
	r := &daemonfakes.FakeForge{}
	r.AccountReturns(forge.Account{Login: login}, nil)
	r.ResolveCalls(func(_ context.Context, ref forge.ThreadRef) (forge.Detection, error) {
		if t, ok := byRef(ref); ok {
			return t.det, nil
		}
		return forge.Detection{}, forge.ErrNotFound
	})
	r.DetectCalls(func(_ context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
		out := make([]forge.Detection, len(ids))
		for i, id := range ids {
			t, ok := byNode(id)
			if !ok {
				t.det = forge.Detection{NodeID: id, Err: forge.ErrNotFound}
			}
			out[i] = t.det
		}
		return out, forge.Budget{Remaining: 5000}, nil
	})
	r.ContentCalls(func(_ context.Context, d forge.Detection, _ int) (forge.Content, error) {
		if t, ok := byNode(d.NodeID); ok {
			return t.content, nil
		}
		return forge.Content{}, forge.ErrNotFound
	})
	r.ChecksCalls(func(_ context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
		out := map[string]forge.HeadChecks{}
		for _, d := range ds {
			if t, ok := byNode(d.NodeID); ok {
				out[d.NodeID] = t.checks
			}
		}
		return out, nil
	})
	r.DerivedReturns(forge.DerivedSearch{}, nil)
	r.OriginalByReturns(forge.Original{}, forge.ErrNotFound)
	r.CommitsByCalls(func(_ context.Context, refs []forge.ThreadRef, _ string) ([]forge.Commits, error) {
		out := make([]forge.Commits, len(refs))
		for i, ref := range refs {
			out[i].Ref = ref
			if t, ok := byRef(ref); ok {
				out[i].Detection = t.det
			} else {
				out[i].Err = forge.ErrNotFound
			}
		}
		return out, nil
	})
	return r
}

// digestToken matches a digest's opening and closing receipts.
var digestToken = regexp.MustCompile(`\[(claude-notify|end) [A-Z2-7]+\]`)

// blockOf returns the block of a digest's text whose header starts with
// header.
func blockOf(text, header string) string {
	GinkgoHelper()
	for block := range strings.SplitSeq(text, "\n\n") {
		if strings.HasPrefix(block, header) {
			return block
		}
	}
	Fail(fmt.Sprintf("no block %q in\n%s", header, text))
	return ""
}

// walkFiles calls check with the content of every file under root that want
// accepts. A daemon writes its files by renaming a temporary one over the
// target, so a file listed may be gone when the walk reads it, and the
// target's new content may have been missed. A pass in which any file
// vanished is therefore repeated from the start, until one completes with
// none, at most walkPasses times.
func walkFiles(root string, want func(path string, e fs.DirEntry) bool, check func(path string, raw []byte)) {
	GinkgoHelper()
	const walkPasses = 20
	for range walkPasses {
		var vanished bool
		Expect(filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				vanished = true
				return nil
			}
			if err != nil || !want(path, e) {
				return err
			}
			raw, err := os.ReadFile(path)
			if errors.Is(err, fs.ErrNotExist) {
				vanished = true
				return nil
			}
			Expect(err).NotTo(HaveOccurred())
			check(path, raw)
			return nil
		})).To(Succeed())
		if !vanished {
			return
		}
	}
	Fail(fmt.Sprintf("a file under %s vanished in each of %d passes of the walk", root, walkPasses))
}
