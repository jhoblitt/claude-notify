package daemon_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

const (
	s1    = "s1"
	s2    = "s2"
	head1 = "1111111111111111111111111111111111111111"
	head2 = "2222222222222222222222222222222222222222"
)

var (
	t0      = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	alice   = forge.Actor{Login: "alice", Standing: "MEMBER"}
	green   = []forge.Check{{Name: "unit", Status: "COMPLETED", Conclusion: "SUCCESS"}}
	failing = []forge.Check{{Name: "unit", Status: "COMPLETED", Conclusion: "FAILURE"}}
)

func ref(n int) forge.ThreadRef {
	return forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: n}
}

func node(n int) string { return fmt.Sprintf("PR_%d", n) }

func binding(session string, n int, role registry.Role) registry.Binding {
	return registry.Binding{
		Thread: ref(n), NodeID: node(n), RepoID: "R_repo", Kind: forge.Change,
		Own: true, Session: session, Role: role, Origin: registry.OriginCommand,
	}
}

func detection(n int) forge.Detection {
	return forge.Detection{
		Ref: ref(n), NodeID: node(n), RepoID: "R_repo", Kind: forge.Change,
		State: "OPEN", UpdatedAt: t0.Add(-time.Hour), HeadOID: head1, Rollup: "SUCCESS",
		ViewerIsAuthor: true,
	}
}

func comment(id string, a forge.Actor) forge.Item {
	return forge.Item{ID: id, Kind: forge.Comment, Actor: a, CreatedAt: t0.Add(-time.Minute)}
}

func content(items ...forge.Item) forge.Content {
	c := forge.Content{Items: items, Totals: map[forge.ItemKind]int{}}
	for _, it := range items {
		c.Totals[it.Kind]++
	}
	return c
}

// baselined is the record a baseline of thread n with no items and green
// checks on head1 leaves.
func baselined(n int) differ.Delivered {
	return baselinedWith(n, green, t0.Add(-time.Hour))
}

// baselinedWith is the record a baseline of thread n with no items and
// checks on head1, made at at, leaves.
func baselinedWith(n int, checks []forge.Check, at time.Time) differ.Delivered {
	empty := content()
	decl := github.Declaration()
	_, rec := differ.Diff(differ.Input{
		Decl: &decl, Cur: detection(n), Content: &empty, Checks: checks, ChecksHeadOID: head1, Now: at,
	}, time.Minute, 2*time.Minute)
	return rec
}

type recordKey struct {
	session string
	thread  forge.ThreadRef
}

// syncBuffer is a log sink the daemon's goroutines may share.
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

// harness is a daemon over counterfeiter fakes whose stubs serve the state
// below and log each call in order. The policy fake runs a real policy, for
// an account "me" trusting the owner "octo", so decisions are the real ones.
type harness struct {
	forge     *daemonfakes.FakeForge
	store     *daemonfakes.FakeStore
	policy    *daemonfakes.FakePolicy
	deliverer *daemonfakes.FakeDeliverer
	sessions  *daemonfakes.FakeDirectory
	lookup    *daemonfakes.FakeLookup
	reflog    *daemonfakes.FakeReflog
	clock     *daemonfakes.FakeClock
	real      *policy.Policy
	logs      *syncBuffer
	cfg       daemon.Config
	d         *daemon.Daemon
	// account is the daemon's Account; empty, as by default, turns off the
	// rules that need it.
	account string
	// extra are the hosts after github.com; none by default.
	extra []daemon.Host

	mu         sync.Mutex
	calls      []string
	bindings   []registry.Binding
	records    map[recordKey]differ.Delivered
	dets       map[string]forge.Detection
	contents   map[string]forge.Content
	contentErr map[string]error
	checks     map[string]forge.HeadChecks
	budget     forge.Budget
	regs       map[string]session.Registration
	pending    map[string][]differ.Fact
	now        time.Time
}

// githubPolicy is a policy whose one host is github.com, configured by cfg
// as the top-level keys configure it, for the account login.
func githubPolicy(cfg policy.Config, login string, finder policy.CommitFinder) *policy.Policy {
	p := policy.New([]policy.Host{policy.HostFromConfig("github.com", "https://github.com", github.Declaration(), cfg)},
		cfg.Budgets, finder)
	p.SetViewer("github.com", login)
	return p
}

// realPolicyConfig trusts the owner octo and wakes for its default
// associations.
func realPolicyConfig() policy.Config {
	return policy.Config{TrustedRepos: []string{"octo"}, WakeAssociations: github.Declaration().DefaultWake}
}

func newHarness() *harness {
	h := &harness{
		forge:      &daemonfakes.FakeForge{},
		store:      &daemonfakes.FakeStore{},
		policy:     &daemonfakes.FakePolicy{},
		deliverer:  &daemonfakes.FakeDeliverer{},
		sessions:   &daemonfakes.FakeDirectory{},
		lookup:     &daemonfakes.FakeLookup{},
		reflog:     &daemonfakes.FakeReflog{},
		clock:      &daemonfakes.FakeClock{},
		real:       githubPolicy(realPolicyConfig(), "me", nil),
		logs:       &syncBuffer{},
		records:    map[recordKey]differ.Delivered{},
		dets:       map[string]forge.Detection{},
		contents:   map[string]forge.Content{},
		contentErr: map[string]error{},
		checks:     map[string]forge.HeadChecks{},
		budget:     forge.Budget{Remaining: 5000, ResetAt: t0.Add(time.Hour)},
		regs:       map[string]session.Registration{},
		pending:    map[string][]differ.Fact{},
		now:        t0,
	}
	h.cfg = daemon.Defaults()
	h.cfg.Grace = time.Minute
	h.cfg.FewerChecksWait = 2 * time.Minute
	h.cfg.BudgetFloor = 100
	h.wire()
	h.rebuild()
	return h
}

func (h *harness) deps() daemon.Deps {
	deps := daemon.Deps{
		Hosts: []daemon.Host{{Name: "github.com", Provider: github.New(), Reader: h.forge, Account: h.account, Legacy: true}},
		Store: h.store, Policy: h.policy, Deliverer: h.deliverer,
		Sessions: h.sessions, Lookup: h.lookup, Reflog: h.reflog, Clock: h.clock,
		Logger: slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	deps.Hosts = append(deps.Hosts, h.extra...)
	return deps
}

// toyHost is the toy provider's host addToy adds.
const toyHost = "toy.test"

// addToy adds toyHost, a toy provider's host read through reader with
// account, after github.com, and rebuilds the daemon.
func (h *harness) addToy(reader daemon.Forge, account string) {
	GinkgoHelper()
	h.extra = append(h.extra, daemon.Host{Name: toyHost, Provider: toy.New(), Reader: reader, Account: account})
	h.rebuild()
}

// onToy returns r on toyHost in space.
func onToy(r forge.ThreadRef, space string) forge.ThreadRef {
	r.Host, r.Space = toyHost, space
	return r
}

// rebuild makes a new daemon over the same fakes, as after a restart.
func (h *harness) rebuild() {
	GinkgoHelper()
	d, err := daemon.New(h.deps(), h.cfg)
	Expect(err).NotTo(HaveOccurred())
	h.d = d
}

// advance moves the clock on by step.
func (h *harness) advance(step time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(step)
}

func (h *harness) log(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, fmt.Sprintf(format, args...))
}

// called returns the calls logged so far.
func (h *harness) called() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.calls...)
}

func (h *harness) wire() {
	h.clock.NowStub = func() time.Time {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.now
	}
	h.deliverer.SweptStub = func(string, time.Time) { h.log("swept") }
	h.store.PendingStub = func(id string) []differ.Fact {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.pending[id]
	}
	h.store.PendingSessionsStub = func() []string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Sorted(maps.Keys(h.pending))
	}
	h.forge.DetectStub = func(_ context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
		h.log("detect")
		h.mu.Lock()
		defer h.mu.Unlock()
		out := make([]forge.Detection, len(ids))
		for i, id := range ids {
			out[i] = h.dets[id]
		}
		return out, h.budget, nil
	}
	h.forge.ContentStub = func(_ context.Context, d forge.Detection, _ int) (forge.Content, error) {
		h.log("content:%s", d.NodeID)
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.contents[d.NodeID], h.contentErr[d.NodeID]
	}
	h.forge.ChecksStub = func(_ context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
		h.log("checks")
		h.mu.Lock()
		defer h.mu.Unlock()
		out := map[string]forge.HeadChecks{}
		for _, d := range ds {
			if hc, ok := h.checks[d.NodeID]; ok {
				out[d.NodeID] = hc
			}
		}
		return out, nil
	}
	h.store.BindingsStub = func() []registry.Binding {
		h.mu.Lock()
		defer h.mu.Unlock()
		return append([]registry.Binding(nil), h.bindings...)
	}
	h.store.DeliveredStub = func(session string, t forge.ThreadRef) (differ.Delivered, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		rec, ok := h.records[recordKey{session, t}]
		return rec.Clone(), ok
	}
	h.store.SetDeliveredStub = func(session string, t forge.ThreadRef, d differ.Delivered) error {
		h.log("set:%s", session)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.records[recordKey{session, t}] = d.Clone()
		return nil
	}
	h.policy.ExpireStub = func(now time.Time) {
		h.log("expire")
		h.real.Expire(now)
	}
	h.policy.RememberPushStub = func(host, repo, login string, canPush bool, now time.Time) {
		h.log("remember:%s", login)
		h.real.RememberPush(host, repo, login, canPush, now)
	}
	h.policy.DecideAllStub = func(ctx context.Context, facts []differ.Fact, b registry.Binding, dir string) []policy.Decision {
		h.log("decide:%s", b.Session)
		return h.real.DecideAll(ctx, facts, b, dir)
	}
	h.deliverer.OfferStub = func(_ context.Context, session string, _ []policy.Decision) error {
		h.log("offer:%s", session)
		return nil
	}
	h.deliverer.FlushStub = func(context.Context) { h.log("flush") }
	h.sessions.GetStub = func(id string) (session.Registration, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		r, ok := h.regs[id]
		return r, ok
	}
}

// bind adds a binding of session to thread n, with thread n detected as
// detection(n), its checks green on head1 and no items.
func (h *harness) bind(session string, n int, role registry.Role) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.bindings = append(h.bindings, binding(session, n, role))
	h.dets[node(n)] = detection(n)
	h.checks[node(n)] = forge.HeadChecks{HeadOID: head1, Checks: green}
	if _, ok := h.contents[node(n)]; !ok {
		h.contents[node(n)] = content()
	}
}

// observe gives session's binding to thread n the baselined record.
func (h *harness) observe(session string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records[recordKey{session, ref(n)}] = baselined(n)
}

func (h *harness) cycle(ctx context.Context) {
	GinkgoHelper()
	Expect(h.d.Cycle(ctx)).To(Succeed())
}

// offered returns the decisions of every Offer to session.
func (h *harness) offered(session string) [][]policy.Decision {
	var out [][]policy.Decision
	for i := range h.deliverer.OfferCallCount() {
		_, s, decided := h.deliverer.OfferArgsForCall(i)
		if s == session {
			out = append(out, decided)
		}
	}
	return out
}

// kinds lists the fact kinds and dispositions of decided.
func kinds(decided []policy.Decision) []string {
	out := make([]string, len(decided))
	for i, d := range decided {
		out[i] = fmt.Sprintf("%d/%d", d.Fact.Kind, d.Disposition)
	}
	return out
}

func kd(k differ.FactKind, d policy.Disposition) string { return fmt.Sprintf("%d/%d", k, d) }

// createdLinks returns created as the transcripts' links, each one the
// session created.
func createdLinks(created map[string][]forge.ThreadRef) map[string][]lookup.Reference {
	out := map[string][]lookup.Reference{}
	for id, refs := range created {
		for _, r := range refs {
			out[id] = append(out[id], lookup.Reference{Ref: r, Created: true})
		}
	}
	return out
}

// count returns how many logged calls start with prefix.
func count(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}
