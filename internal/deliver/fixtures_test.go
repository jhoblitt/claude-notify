package deliver_test

import (
	"bytes"
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/digest/digestfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

const (
	s1     = "s1"
	s2     = "s2"
	pid1   = 101
	pid2   = 102
	head1  = "1111111111111111111111111111111111111111"
	head2  = "2222222222222222222222222222222222222222"
	period = 10 * time.Millisecond
	wait   = 5 * time.Second
	// listedName starts every name the live listing gives a session; it
	// goes nowhere but status.
	listedName = "zqx-listed-name"
)

var (
	t0    = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	alice = forge.Actor{Login: "alice", Standing: "MEMBER"}
	bob   = forge.Actor{Login: "bob", Standing: "NONE"}
)

func ref(n int) forge.ThreadRef {
	return forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: n}
}

func subscriberBinding(session string, n int) registry.Binding {
	return registry.Binding{
		Thread:  ref(n),
		NodeID:  "PR_node",
		RepoID:  "R_repo",
		Kind:    forge.Change,
		Own:     true,
		Session: session,
		Role:    registry.Subscriber,
	}
}

// header is how a digest opens a thread's block.
func header(n int) string {
	return "octo/repo#" + strconv.Itoa(n) + " ("
}

func wake(f differ.Fact) policy.Decision {
	return policy.Decision{Fact: f, Disposition: policy.Wake}
}

func hold(f differ.Fact) policy.Decision {
	return policy.Decision{Fact: f, Disposition: policy.Hold}
}

func suppress(f differ.Fact) policy.Decision {
	return policy.Decision{Fact: f, Disposition: policy.Suppress}
}

func state(n int, v string) differ.Fact {
	return differ.Fact{Kind: differ.StateChanged, Thread: ref(n), Actor: alice, Value: v}
}

func comments(n int, a forge.Actor, count int) differ.Fact {
	return differ.Fact{Kind: differ.ItemsAdded, Thread: ref(n), Actor: a, Count: count, ItemKind: forge.Comment}
}

func ciFailing(n int, head string, names ...string) differ.Fact {
	return differ.Fact{Kind: differ.CIFailing, Thread: ref(n), HeadOID: head, Names: names}
}

// woken returns f as the queue holds a wake fact.
func woken(f differ.Fact) differ.Fact {
	f.Wake = true
	return f
}

// harness is a deliverer over a real registry in a temporary directory,
// with every other dependency faked. Session s1 (pid 101) and s2 (pid 102)
// are registered and listed idle; s1 is subscribed to threads 1 and 2.
type harness struct {
	dir      string
	reg      *registry.Store
	store    *deliverfakes.FakeStore
	sender   *deliverfakes.FakeSender
	lister   *deliverfakes.FakeLister
	sessions *deliverfakes.FakeSessions
	budget   *deliverfakes.FakeBudget
	trust    *deliverfakes.FakeTrust
	clock    *deliverfakes.FakeClock
	authors  *digestfakes.FakeAuthors
	opts     deliver.Options
	d        *deliver.Deliverer
	// events is the log the deliverer emits to.
	events *monitor.Log
	// logs holds the deliverer's log at info level and above.
	logs *syncBuffer
	// opened are the stores opened on dir. One store at a time holds the
	// directory, so opening another closes them; they stay usable.
	opened []*registry.Store

	mu   sync.Mutex
	now  time.Time
	live []session.Live
	regs map[string]session.Registration
}

func newHarness() *harness {
	GinkgoHelper()
	h := &harness{
		dir:      filepath.Join(GinkgoT().TempDir(), "state"),
		sender:   &deliverfakes.FakeSender{},
		lister:   &deliverfakes.FakeLister{},
		sessions: &deliverfakes.FakeSessions{},
		budget:   &deliverfakes.FakeBudget{},
		trust:    &deliverfakes.FakeTrust{},
		clock:    &deliverfakes.FakeClock{},
		authors:  gitHubAuthors(),
		opts:     deliver.DefaultOptions(),
		now:      t0,
		live: []session.Live{
			{PID: pid1, SessionID: s1, Status: session.StatusIdle, Name: listedName + "-1\n"},
			{PID: pid2, SessionID: s2, Status: session.StatusIdle, Name: listedName + "-2"},
		},
		logs: &syncBuffer{},
		regs: map[string]session.Registration{
			s1: {ID: s1, PID: pid1, Socket: "/run/cc-socks/101.sock", Token: "secret-1"},
			s2: {ID: s2, PID: pid2, Socket: "/run/cc-socks/102.sock", Token: "secret-2"},
		},
	}
	h.events = monitor.New(func() time.Time {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.now
	}, monitor.Options{})
	h.reg = h.openStore()
	Expect(h.reg.Bind(subscriberBinding(s1, 1))).To(Succeed())
	Expect(h.reg.Bind(subscriberBinding(s1, 2))).To(Succeed())
	h.store = &deliverfakes.FakeStore{}
	h.delegateStore()

	h.clock.NowStub = func() time.Time {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.now
	}
	h.lister.LiveStub = func(context.Context) ([]session.Live, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return append([]session.Live(nil), h.live...), nil
	}
	h.sessions.GetStub = func(id string) (session.Registration, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		r, ok := h.regs[id]
		return r, ok
	}
	h.budget.CheckWakeReturns(true)
	h.trust.TrustedReturns(true)
	h.authors.WakeLoginStub = func(_, login string) bool { return login != bob.Login }
	h.authors.NamedStub = func(a forge.Actor, _, _ string) bool { return a.Login != bob.Login }
	return h
}

// gitHubAuthors is a fake digest.Authors that words every host as
// github.com.
func gitHubAuthors() *digestfakes.FakeAuthors {
	a := &digestfakes.FakeAuthors{}
	a.WordingReturns(github.Declaration(), "https://github.com", true)
	a.ProvidersReturns([]forge.Declaration{github.Declaration()})
	return a
}

func (h *harness) openStore() *registry.Store {
	GinkgoHelper()
	for _, s := range h.opened {
		Expect(s.Close()).To(Succeed())
	}
	s, _, err := registry.Open(h.dir)
	Expect(err).NotTo(HaveOccurred())
	h.opened = []*registry.Store{s}
	DeferCleanup(s.Close)
	return s
}

// delegateStore points the fake store at the real one.
func (h *harness) delegateStore() {
	h.store.BindingsStub = func() []registry.Binding { return h.reg.Bindings() }
	h.store.DeliveredStub = func(s string, t forge.ThreadRef) (differ.Delivered, bool) {
		return h.reg.Delivered(s, t)
	}
	h.store.PendingStub = func(s string) []differ.Fact { return h.reg.Pending(s) }
	h.store.SetPendingStub = func(s string, facts []differ.Fact) error { return h.reg.SetPending(s, facts) }
	h.store.SetInFlightStub = func(s string, facts []differ.Fact, open []registry.OpenDigest) error {
		return h.reg.SetInFlight(s, facts, open)
	}
	h.store.TakeInFlightStub = func(s string) []registry.OpenDigest { return h.reg.TakeInFlight(s) }
}

// start makes the deliverer from h.opts.
func (h *harness) start() *deliver.Deliverer {
	h.d = deliver.New(deliver.Deps{
		Sender:   h.sender,
		Lister:   h.lister,
		Sessions: h.sessions,
		Budget:   h.budget,
		Trust:    h.trust,
		Store:    h.store,
		Clock:    h.clock,
		Authors:  h.authors,
		Logger:   slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		Events:   h.events,
	}, h.opts)
	return h.d
}

// expectNoListedName checks that no frame written, none of replies, no
// state file and no log line carries a name the live listing gave a
// session.
func (h *harness) expectNoListedName(replies ...deliver.HookReply) {
	GinkgoHelper()
	Expect(h.sender.SendCallCount()).To(BeNumerically(">", 0), "the spec must write a frame")
	for i := range h.sender.SendCallCount() {
		_, reg, from, text := h.sender.SendArgsForCall(i)
		Expect(reg.Socket+reg.Token+from+text).NotTo(ContainSubstring(listedName), "frame %d", i)
	}
	for i, r := range replies {
		Expect(r.Context+r.Token).NotTo(ContainSubstring(listedName), "hook reply %d", i)
	}
	var files int
	Expect(filepath.WalkDir(h.dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).NotTo(ContainSubstring(listedName), "state file %s", path)
		files++
		return nil
	})).To(Succeed())
	Expect(files).To(BeNumerically(">", 0), "the spec must leave state files")
	Expect(h.logs.String()).To(ContainSubstring(`"level":"INFO"`), "the spec must log")
	Expect(h.logs.String()).NotTo(ContainSubstring(listedName))
}

// syncBuffer is a log sink the deliverer's callers may share.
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

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
}

func (h *harness) setStatus(id, status string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.live {
		if h.live[i].SessionID == id {
			h.live[i].Status = status
		}
	}
}

func (h *harness) setLive(live ...session.Live) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live = live
}

func (h *harness) offer(session string, ds ...policy.Decision) {
	GinkgoHelper()
	Expect(h.d.Offer(context.Background(), session, ds)).To(Succeed())
}

func (h *harness) flush() {
	h.d.Flush(context.Background())
}

func (h *harness) tick() {
	h.d.Tick(context.Background())
}

func (h *harness) hook(session, event string, mutate ...func(*deliver.HookEvent)) deliver.HookReply {
	e := deliver.HookEvent{Session: session, Event: event, Mode: "default", At: h.clock.Now()}
	for _, m := range mutate {
		m(&e)
	}
	return h.d.OnHook(context.Background(), e)
}

// prompt runs the prompt hook with text as the prompt.
func (h *harness) prompt(session, text string) deliver.HookReply {
	return h.hook(session, deliver.EventPrompt, func(e *deliver.HookEvent) { e.Prompt = text })
}

func (h *harness) stop(session string) {
	h.hook(session, deliver.EventStop)
}

func (h *harness) ack(session string, r deliver.HookReply) {
	h.hook(session, deliver.EventAck, func(e *deliver.HookEvent) { e.AckToken = r.Token })
}

// frame returns the text of the i-th frame written.
func (h *harness) frame(i int) string {
	GinkgoHelper()
	Expect(h.sender.SendCallCount()).To(BeNumerically(">", i), "frames written")
	_, _, _, text := h.sender.SendArgsForCall(i)
	return text
}

// onDisk is the session's queue as a store opened on a copy of the state
// directory reads it, once the deliverer's store is flushed as the daemon
// flushes it after the deliverer's work.
func (h *harness) onDisk(session string) []differ.Fact {
	GinkgoHelper()
	Expect(h.reg.Flush()).To(Succeed())
	dir := filepath.Join(GinkgoT().TempDir(), "copy")
	Expect(os.CopyFS(dir, os.DirFS(h.dir))).To(Succeed())
	s, _, err := registry.Open(dir)
	Expect(err).NotTo(HaveOccurred())
	defer func() { Expect(s.Close()).To(Succeed()) }()
	return s.Pending(session)
}

func (h *harness) status(session string) deliver.SessionStatus {
	GinkgoHelper()
	for _, s := range h.d.Status() {
		if s.Session == session {
			return s
		}
	}
	return deliver.SessionStatus{Session: session}
}

// token returns the sequence token text carries.
func token(text string) string {
	GinkgoHelper()
	open, _, ok := digest.Tokens(text)
	Expect(ok).To(BeTrue(), "a whole digest in %q", text)
	return open
}
