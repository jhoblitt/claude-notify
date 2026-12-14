package cli_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/control/controlfakes"
	"github.com/jhoblitt/claude-notify/internal/digest/digestfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

const (
	timeout = 5 * time.Second
	polling = 10 * time.Millisecond
)

// home is the spec's stand-in for the user's home; every directory the
// commands look in by default is under it.
var home string

// Every spec runs with a fresh home and XDG directories, and with no
// variable from the session or the configuration of whoever runs the suite,
// so nothing reads or writes the real ~/.claude, ~/.config or runtime dir.
var _ = BeforeEach(func() {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "CLAUDE_NOTIFY_") || strings.HasPrefix(k, "CLAUDE_CODE_") || k == "CLAUDE_CONFIG_DIR" {
			GinkgoT().Setenv(k, "")
			Expect(os.Unsetenv(k)).To(Succeed())
		}
	}
	home = GinkgoT().TempDir()
	GinkgoT().Setenv("HOME", home)
	GinkgoT().Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	GinkgoT().Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	GinkgoT().Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))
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

// requests returns every request h was given, in order.
func requests(h *controlfakes.FakeHandler) []control.Request {
	out := make([]control.Request, h.HandleCallCount())
	for i := range out {
		_, out[i] = h.HandleArgsForCall(i)
	}
	return out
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
