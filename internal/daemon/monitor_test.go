package daemon_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

const (
	sidA     = "0024afcc-a85e-494f-828d-98ad458cf00b"
	sidB     = "0024bbbb-1111-4000-8000-000000000000"
	fleet    = "fleet/east"
	toyLogin = "toy-me"
	nameA    = "rgw-go"
)

// stepClock is a clock a spec moves by hand.
type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// watched is a daemon over the toy host, read through tr as the legacy
// host, with a real registry, policy and deliverer and a shared event log.
// Sessions in regs are registered, and listed idle under the names in names.
type watched struct {
	p     *toy.Provider
	tr    *toy.Reader
	store *registry.Store
	// dir is the store's directory; as, when set, is the store the daemon
	// and the deliverer are given in its place.
	dir     string
	as      sharedStore
	pol     *policy.Policy
	budgets policy.Budgets
	// logs holds what the daemon and the deliverer log, at debug level and
	// above.
	logs    *syncBuffer
	budget  *deliverfakes.FakeBudget
	sender  *deliverfakes.FakeSender
	lookup  *daemonfakes.FakeLookup
	clock   *stepClock
	events  *monitor.Log
	opts    monitor.Options
	cfg     daemon.Config
	host    daemon.Host
	infer   bool
	dl      *deliver.Deliverer
	d       *daemon.Daemon
	mu      sync.Mutex
	regs    map[string]session.Registration
	names   map[string]string
	lookups int
	// listings counts the deliverer's reads of the live listing.
	listings int
}

func newWatched() *watched {
	GinkgoHelper()
	w := &watched{
		p: toy.New(), budget: &deliverfakes.FakeBudget{}, sender: &deliverfakes.FakeSender{},
		lookup: &daemonfakes.FakeLookup{}, clock: &stepClock{now: t0},
		regs:  map[string]session.Registration{sidA: {ID: sidA, PID: 101, Socket: "/run/cc-socks/101.sock"}},
		names: map[string]string{sidA: nameA},
		logs:  &syncBuffer{},
	}
	w.tr = w.p.Reader(toyHost)
	w.tr.SetAccount(toyLogin, nil)
	w.dir = filepath.Join(GinkgoT().TempDir(), "state")
	store, _, err := registry.Open(w.dir)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(store.Close)
	w.store = store
	w.renewPolicy()
	w.budget.CheckWakeReturns(true)
	w.cfg = daemon.Defaults()
	w.host = daemon.Host{Name: toyHost, Provider: w.p, Reader: w.tr, Account: toyLogin, Legacy: true}
	return w
}

// renewPolicy makes w's policy afresh, as a start does, from the toy's
// declaration and w.budgets.
func (w *watched) renewPolicy() {
	decl := w.p.Declaration()
	w.pol = policy.New([]policy.Host{{
		Name: toyHost, Web: "https://" + toyHost, Decl: decl, TrustedPaths: []string{"fleet"}, WakeList: decl.DefaultWake,
	}}, w.budgets, nil)
	w.pol.SetViewer(toyHost, toyLogin)
}

func (w *watched) registration(id string) (session.Registration, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.regs[id]
	return r, ok
}

func (w *watched) live(context.Context) ([]session.Live, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []session.Live
	for _, id := range slices.Sorted(func(yield func(string) bool) {
		for id := range w.regs {
			if !yield(id) {
				return
			}
		}
	}) {
		r := w.regs[id]
		out = append(out, session.Live{PID: r.PID, SessionID: id, Status: session.StatusIdle, Name: w.names[id]})
	}
	return out, nil
}

// start makes the deliverer and the daemon.
func (w *watched) start() {
	GinkgoHelper()
	w.events = monitor.New(w.clock.Now, w.opts)
	var store sharedStore = w.store
	if w.as != nil {
		store = w.as
	}
	sessions := &deliverfakes.FakeSessions{}
	sessions.GetCalls(w.registration)
	dlLister := &deliverfakes.FakeLister{}
	dlLister.LiveCalls(func(ctx context.Context) ([]session.Live, error) {
		w.mu.Lock()
		w.listings++
		w.mu.Unlock()
		return w.live(ctx)
	})
	logger := slog.New(slog.NewJSONHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w.dl = deliver.New(deliver.Deps{
		Sender: w.sender, Lister: dlLister, Sessions: sessions, Budget: w.budget, Trust: w.pol, Store: store,
		Clock: w.clock, Authors: w.pol, Events: w.events, Logger: logger,
	}, deliver.Options{})
	directory := &daemonfakes.FakeDirectory{}
	directory.GetCalls(w.registration)
	lister := &daemonfakes.FakeLister{}
	lister.LiveCalls(func(ctx context.Context) ([]session.Live, error) {
		w.mu.Lock()
		w.lookups++
		w.mu.Unlock()
		return w.live(ctx)
	})
	deps := daemon.Deps{
		Hosts: []daemon.Host{w.host}, Store: store, Policy: w.pol, Deliverer: w.dl, Sessions: directory,
		Lister: lister, Clock: w.clock, Events: w.events, Logger: logger,
	}
	if w.infer {
		deps.Lookup = w.lookup
	}
	d, err := daemon.New(deps, w.cfg)
	Expect(err).NotTo(HaveOccurred())
	w.d = d
}

func proposal(n int) forge.ThreadRef {
	return forge.ThreadRef{Host: toyHost, Repo: fleet, Space: "change", Number: n}
}

func fleetNode(n int) string { return fmt.Sprintf("T_%d", n) }

func fleetDetection(n int) forge.Detection {
	return forge.Detection{
		Ref: proposal(n), NodeID: fleetNode(n), RepoID: "R_fleet", Kind: forge.Change, State: "active",
		UpdatedAt: t0.Add(-time.Hour), HeadOID: head1, Rollup: "CALM", ViewerIsAuthor: true,
	}
}

// bindToy binds session as the subscriber to proposal n, which tr then reads
// with no items and its checks arrived.
func (w *watched) bindToy(session string, n int, mutate ...func(*registry.Binding)) {
	GinkgoHelper()
	b := registry.Binding{
		Thread: proposal(n), NodeID: fleetNode(n), RepoID: "R_fleet", Kind: forge.Change, Own: true,
		Session: session, Role: registry.Subscriber, Origin: registry.OriginCommand,
	}
	for _, m := range mutate {
		m(&b)
	}
	Expect(w.store.Bind(b)).To(Succeed())
	w.tr.Put(fleetDetection(n), forge.Content{Totals: map[forge.ItemKind]int{}})
	w.tr.PutChecks(fleetNode(n), forge.HeadChecks{HeadOID: head1, Checks: []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}}})
}

// finish has proposal n read as finished, a minute on.
func (w *watched) finish(n int) {
	det := fleetDetection(n)
	det.State, det.UpdatedAt = "done", t0
	w.tr.Put(det, forge.Content{Totals: map[forge.ItemKind]int{}})
}

func (w *watched) cycle(ctx context.Context) {
	GinkgoHelper()
	Expect(w.d.Cycle(ctx)).To(Succeed())
}

// open attaches a monitor with body and returns its feed.
func (w *watched) open(ctx context.Context, body daemon.MonitorBody) control.Feed {
	GinkgoHelper()
	resp, feed := w.d.Open(ctx, monitorRequest(body))
	Expect(resp).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
	DeferCleanup(feed.Close)
	return feed
}

func monitorRequest(body daemon.MonitorBody) control.Request {
	raw, err := json.Marshal(body)
	Expect(err).NotTo(HaveOccurred())
	return control.Request{Op: control.OpMonitor, Body: raw}
}

// take reads n lines from feed, each "kind|subject|text".
func take(feed control.Feed, n int) []string {
	GinkgoHelper()
	out := make([]string, n)
	for i := range out {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		v, ok := feed.Next(ctx)
		cancel()
		Expect(ok).To(BeTrue(), "line %d arrives", i)
		fr, isFrame := v.(daemon.MonitorFrame)
		Expect(isFrame).To(BeTrue())
		out[i] = fr.Kind + "|" + fr.Subject + "|" + fr.Text
	}
	return out
}

// recent returns every line the log keeps, as a monitor attaching now with
// that replay would read them.
func (w *watched) recent(ctx context.Context) []string {
	GinkgoHelper()
	m, kept, err := w.events.Attach(monitor.Keep, nil)
	Expect(err).NotTo(HaveOccurred())
	m.Close()
	return take(w.open(ctx, daemon.MonitorBody{Replay: len(kept)}), len(kept))
}

var _ = Describe("what a monitor shows", func() {
	var w *watched

	BeforeEach(func() {
		w = newWatched()
	})

	It("shows a sweep with how many threads it read", func(ctx SpecContext) {
		w.bindToy(sidA, 1)
		w.bindToy(sidA, 2)
		w.start()
		w.cycle(ctx)
		Expect(w.recent(ctx)).To(Equal([]string{
			"fact|fleet/east!1|Current level: ACTIVE. Review decision: undecided. CI on head 1111111: PASSED.",
			"held|fleet/east!1|for 0024afcc: this kind of change never wakes; waits for its next digest",
			"fact|fleet/east!2|Current level: ACTIVE. Review decision: undecided. CI on head 1111111: PASSED.",
			"held|fleet/east!2|for 0024afcc: this kind of change never wakes; waits for its next digest",
			"sweep||ok, 2 threads read",
		}), "a baseline states each thread's level, held; no listing has been read to name the session")
	})

	It("shows each fact in the digest's words, its wake, the frame sent and the digest completed", func(ctx SpecContext) {
		w.bindToy(sidA, 1)
		w.start()
		w.cycle(ctx)
		w.finish(1)
		w.cycle(ctx)

		Expect(w.recent(ctx)[3:]).To(Equal([]string{
			"fact|fleet/east!1|Finished.",
			"queued|fleet/east!1|wake (the account's own thread), for " + nameA,
			"sweep||ok, 1 thread read",
			"sent|" + nameA + "|2 facts, over its socket",
		}))

		_, _, _, text := w.sender.SendArgsForCall(0)
		w.dl.OnHook(ctx, deliver.HookEvent{Session: sidA, Event: deliver.EventPrompt, Prompt: text, At: w.clock.Now()})
		w.dl.OnHook(ctx, deliver.HookEvent{Session: sidA, Event: deliver.EventStop, At: w.clock.Now()})
		Expect(w.recent(ctx)).To(ContainElement("done|" + nameA + "|digest completed"))
	})

	It("shows a session by the start of its id while the live listing names it nothing", func(ctx SpecContext) {
		w.names = nil
		w.bindToy(sidA, 1)
		w.start()
		w.cycle(ctx)
		w.finish(1)
		w.cycle(ctx)
		Expect(w.recent(ctx)).To(ContainElement("queued|fleet/east!1|wake (the account's own thread), for 0024afcc"))
	})

	It("shows a wake for a session not registered, and why it waits", func(ctx SpecContext) {
		w.regs = map[string]session.Registration{}
		w.bindToy(sidA, 1)
		w.start()
		w.cycle(ctx)
		w.finish(1)
		w.cycle(ctx)
		Expect(w.recent(ctx)).To(ContainElements(
			"queued|fleet/east!1|wake (the account's own thread), for 0024afcc (not registered, waiting)",
			"waiting|0024afcc|wake facts wait: the session is not registered",
		))
	})

	It("shows a fact held for a muted thread", func(ctx SpecContext) {
		w.bindToy(sidA, 1, func(b *registry.Binding) { b.Muted = true })
		w.start()
		w.cycle(ctx)
		w.finish(1)
		w.cycle(ctx)
		Expect(w.recent(ctx)).To(ContainElement(
			"held|fleet/east!1|for 0024afcc: muted thread; waits for its next digest"))
	})

	It("shows a fact dropped as the session's own push", func(ctx SpecContext) {
		w.bindToy(sidA, 1)
		w.start()
		w.cycle(ctx)
		det := fleetDetection(1)
		det.HeadOID, det.UpdatedAt = head2, t0
		w.tr.Put(det, forge.Content{
			Totals: map[forge.ItemKind]int{},
			Events: []forge.Event{{Kind: forge.ForcePushed, Actor: forge.Actor{Login: toyLogin}, After: head2}},
		})
		w.tr.PutChecks(fleetNode(1), forge.HeadChecks{HeadOID: head2, Checks: []forge.Check{{Name: "voyage", Status: "SAILING"}}})
		w.cycle(ctx)
		Expect(w.recent(ctx)).To(ContainElements(
			"fact|fleet/east!1|Head force-pushed to 2222222 by you.",
			"dropped|fleet/east!1|for 0024afcc: the session's own push; never shown",
		))
	})

	It("shows a wake held by the wake budget", func(ctx SpecContext) {
		w.budget.CheckWakeReturns(false)
		w.bindToy(sidA, 1)
		w.start()
		w.cycle(ctx)
		w.finish(1)
		w.cycle(ctx)
		Expect(w.recent(ctx)).To(ContainElement(
			"held|fleet/east!1|for " + nameA + ": wake budget spent; waits for the budget or its next prompt"))
	})

	It("shows a subscriber binding inferred, and the cap on them", func(ctx SpecContext) {
		w.infer = true
		w.cfg.InferEvery, w.cfg.MaxInferredPerSession = time.Nanosecond, 1
		for _, n := range []int{9, 10} {
			w.tr.Put(fleetDetection(n), forge.Content{Totals: map[forge.ItemKind]int{}})
		}
		w.lookup.LinkedReturns(map[string][]lookup.Reference{
			sidA: {{Ref: proposal(9), Created: true}, {Ref: proposal(10), Created: true}},
		}, nil)
		w.start()
		w.cycle(ctx)
		Expect(w.recent(ctx)).To(ContainElements(
			"bound|0024afcc|fleet/east!9 (own, inferred from the transcript)",
			"cap|0024afcc|holds 1 inferred binding; no more are inferred",
		))
	})

	It("shows a thread bound at its creation, from a tool's output, as a subscriber binding inferred", func(ctx SpecContext) {
		w.start()
		created := fleetDetection(9)
		created.CreatedAt = w.clock.Now().Add(-5 * time.Minute)
		w.tr.Put(created, forge.Content{Totals: map[forge.ItemKind]int{}})
		raw, err := json.Marshal(daemon.NominateBody{Threads: []daemon.ThreadBody{
			{Host: toyHost, Repo: fleet, Space: "change", Number: 9},
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(w.d.Handle(ctx, control.Request{Op: control.OpNominate, Session: sidA, Body: raw}).OK).To(BeTrue())

		w.d.JudgeDue(ctx)

		Expect(w.store.Bindings()).To(ContainElement(HaveField("Thread", proposal(9))), "the nomination bound it")
		Expect(w.recent(ctx)).To(Equal([]string{"bound|0024afcc|fleet/east!9 (own, inferred at creation)"}))
	})

	It("says how each bound line's binding was made, in the words status marks it with", func(ctx SpecContext) {
		w.start()
		feed := w.open(ctx, daemon.MonitorBody{})
		bound := func(n int, mutate func(*registry.Binding)) monitor.Event {
			b := registry.Binding{Thread: proposal(n), Kind: forge.Change, Session: sidA, Role: registry.Subscriber}
			mutate(&b)
			return monitor.Event{Kind: monitor.Bound, Session: sidA, Thread: b.Thread, Binding: b}
		}
		events := []monitor.Event{
			bound(1, func(b *registry.Binding) { b.Own, b.Origin = true, registry.OriginCreation }),
			bound(2, func(b *registry.Binding) { b.Own, b.Origin = true, registry.OriginTranscript }),
			bound(3, func(b *registry.Binding) { b.Committed, b.Origin = true, registry.OriginCommitted }),
			bound(4, func(b *registry.Binding) { b.BackportOf, b.Origin = 12, registry.OriginBackport }),
			bound(5, func(b *registry.Binding) { b.Origin = registry.OriginFork }),
			bound(6, func(b *registry.Binding) { b.Own, b.BackportOf, b.Origin = true, 12, registry.OriginCreation }),
			bound(7, func(b *registry.Binding) { b.Own = true }),
			bound(8, func(b *registry.Binding) { b.BackportOf, b.Origin = 12, registry.OriginCommand }),
		}
		for _, e := range events {
			w.events.Emit(e)
		}

		Expect(take(feed, len(events))).To(Equal([]string{
			"bound|0024afcc|fleet/east!1 (own, inferred at creation)",
			"bound|0024afcc|fleet/east!2 (own, inferred from the transcript)",
			"bound|0024afcc|fleet/east!3 (committed to, inferred from commits)",
			"bound|0024afcc|fleet/east!4 (backport of !12, inferred as a backport)",
			"bound|0024afcc|fleet/east!5 (not opened by the account, inferred from a private fork)",
			"bound|0024afcc|fleet/east!6 (backport of !12, inferred at creation)",
			"bound|0024afcc|fleet/east!7 (own, inferred)",
			"bound|0024afcc|fleet/east!8 (backport of !12, explicit)",
		}))
	})

	Describe("on github.com", func() {
		// boundOn has w read github.com as its legacy host, starts it, emits
		// a bound line for jhoblitt/rgw-go#744 as b and returns that line.
		boundOn := func(ctx context.Context, b registry.Binding) string {
			GinkgoHelper()
			w.host = daemon.Host{Name: "github.com", Provider: github.New(), Reader: &daemonfakes.FakeForge{}, Account: "me", Legacy: true}
			w.pol = githubPolicy(policy.Config{WakeAssociations: github.Declaration().DefaultWake}, "me", nil)
			w.start()
			feed := w.open(ctx, daemon.MonitorBody{})
			b.Thread = forge.ThreadRef{Host: "github.com", Repo: "jhoblitt/rgw-go", Number: 744}
			b.Kind, b.Session, b.Role = forge.Change, sidA, registry.Subscriber
			w.events.Emit(monitor.Event{Kind: monitor.Bound, Session: sidA, Thread: b.Thread, Binding: b})
			return take(feed, 1)[0]
		}

		It("renders a binding made at creation", func(ctx SpecContext) {
			Expect(boundOn(ctx, registry.Binding{Own: true, Origin: registry.OriginCreation})).
				To(Equal("bound|0024afcc|jhoblitt/rgw-go#744 (own, inferred at creation)"))
		})

		It("renders a backport as one of #N, marked inferred as a backport", func(ctx SpecContext) {
			Expect(boundOn(ctx, registry.Binding{BackportOf: 12, Origin: registry.OriginBackport})).
				To(Equal("bound|0024afcc|jhoblitt/rgw-go#744 (backport of #12, inferred as a backport)"))
		})
	})

	It("shows a host unavailable at start, and available again", func(ctx SpecContext) {
		w.host.Unavailable, w.host.Account = true, ""
		w.start()
		w.d.SetAfter(func(time.Duration) <-chan time.Time {
			c := make(chan time.Time, 1)
			c <- t0
			return c
		})
		w.d.RetryUnavailable(ctx)
		Expect(w.recent(ctx)).To(Equal([]string{
			"host|toy.test|unavailable; its threads are not read until its account can be read",
			"host|toy.test|available again",
		}))
	})

	It("names a thread on a host other than the legacy one after its host", func(ctx SpecContext) {
		w.host.Legacy = false
		w.bindToy(sidA, 1)
		w.start()
		w.cycle(ctx)
		w.finish(1)
		w.cycle(ctx)
		Expect(w.recent(ctx)).To(ContainElement("fact|toy.test/fleet/east!1|Finished."))
	})

	Describe("a monitor attached", func() {
		It("receives each event as it happens, after its replay", func(ctx SpecContext) {
			w.bindToy(sidA, 1)
			w.start()
			w.cycle(ctx)
			feed := w.open(ctx, daemon.MonitorBody{Replay: 1})
			Expect(take(feed, 1)).To(Equal([]string{"sweep||ok, 1 thread read"}))
			w.finish(1)
			w.cycle(ctx)
			Expect(take(feed, 4)).To(Equal([]string{
				"fact|fleet/east!1|Finished.",
				"queued|fleet/east!1|wake (the account's own thread), for " + nameA,
				"sweep||ok, 1 thread read",
				"sent|" + nameA + "|2 facts, over its socket",
			}))
		})

		It("is never waited on: a sweep ends with its reader stalled, and it is told what it missed", func(ctx SpecContext) {
			w.opts = monitor.Options{Buffer: 2}
			for n := 1; n <= 3; n++ {
				w.bindToy(sidA, n)
			}
			w.start()
			w.cycle(ctx)
			feed := w.open(ctx, daemon.MonitorBody{})
			for n := 1; n <= 3; n++ {
				w.finish(n)
			}

			w.cycle(ctx)

			Expect(take(feed, 3)).To(Equal([]string{
				"fact|fleet/east!1|Finished.",
				"queued|fleet/east!1|wake (the account's own thread), for " + nameA,
				"monitor||missed 6 events",
			}))
		})

		It("replays only as many lines as it asked for", func(ctx SpecContext) {
			w.bindToy(sidA, 1)
			w.start()
			var at []time.Time
			for range 7 {
				at = append(at, w.clock.Now())
				w.cycle(ctx)
				w.clock.advance(time.Minute)
			}
			five := w.open(ctx, daemon.MonitorBody{Replay: 5})
			none := w.open(ctx, daemon.MonitorBody{})
			var got []time.Time
			for range 5 {
				v, ok := five.Next(ctx)
				Expect(ok).To(BeTrue())
				fr, isFrame := v.(daemon.MonitorFrame)
				Expect(isFrame).To(BeTrue())
				got = append(got, fr.At)
			}
			Expect(got).To(Equal(at[2:]))

			last := w.clock.Now()
			w.cycle(ctx)
			for _, feed := range []control.Feed{five, none} {
				v, ok := feed.Next(ctx)
				Expect(ok).To(BeTrue())
				Expect(v).To(HaveField("At", last), "the next line is the new sweep's")
			}
		})

		It("shows only the session whose id begins with --session, and refuses one that names none or several",
			func(ctx SpecContext) {
				w.regs[sidB] = session.Registration{ID: sidB, PID: 102, Socket: "/run/cc-socks/102.sock"}
				w.bindToy(sidA, 1)
				w.bindToy(sidB, 2)
				w.start()
				w.cycle(ctx)
				w.finish(1)
				w.finish(2)
				w.cycle(ctx)
				m, kept, err := w.events.Attach(monitor.Keep, func(e *monitor.Event) bool { return e.Session == sidB })
				Expect(err).NotTo(HaveOccurred())
				m.Close()

				lines := take(w.open(ctx, daemon.MonitorBody{Session: "0024b", Replay: monitor.Keep}), len(kept))
				Expect(lines).To(Equal([]string{
					"fact|fleet/east!2|Current level: ACTIVE. Review decision: undecided. CI on head 1111111: PASSED.",
					"held|fleet/east!2|for 0024bbbb: this kind of change never wakes; waits for its next digest",
					"fact|fleet/east!2|Finished.",
					"queued|fleet/east!2|wake (the account's own thread), for 0024bbbb",
					"sent|0024bbbb|2 facts, over its socket",
				}), "no line of another session, and no sweep")

				resp, feed := w.d.Open(ctx, monitorRequest(daemon.MonitorBody{Session: "0024"}))
				Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeAmbiguous}))
				Expect(feed).To(BeNil())
				resp, _ = w.d.Open(ctx, monitorRequest(daemon.MonitorBody{Session: "ffff"}))
				Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeNoMatch}))
				resp, _ = w.d.Open(ctx, control.Request{Op: control.OpMonitor, Body: []byte(`{"replay":"x"}`)})
				Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))
			})

		It("reads no live listing of its own: a session is named once the deliverer's listing names it", func(ctx SpecContext) {
			w.bindToy(sidA, 1)
			w.start()
			feed := w.open(ctx, daemon.MonitorBody{})
			capped := monitor.Event{Kind: monitor.Cap, Session: sidA, Count: 1}
			line := "|holds 1 inferred binding; no more are inferred"
			reads := func() []int {
				w.mu.Lock()
				defer w.mu.Unlock()
				return []int{w.lookups, w.listings}
			}

			w.events.Emit(capped)
			w.clock.advance(time.Hour)
			w.events.Emit(capped)
			Expect(take(feed, 2)).To(Equal([]string{"cap|0024afcc" + line, "cap|0024afcc" + line}))
			Expect(reads()).To(Equal([]int{0, 0}), "no listing read for a monitor")

			w.cycle(ctx)
			w.finish(1)
			w.cycle(ctx)
			take(feed, 7)
			Expect(reads()).To(Equal([]int{0, 1}), "the deliverer's one read, for its frame")
			w.events.Emit(capped)
			Expect(take(feed, 1)).To(Equal([]string{"cap|" + nameA + line}))
			Expect(reads()).To(Equal([]int{0, 1}))
		})

		It("shows no line for a fact a digest tells on another fact's line, nor its decision", func(ctx SpecContext) {
			w.bindToy(sidA, 1)
			w.start()
			w.cycle(ctx)
			det := fleetDetection(1)
			det.UpdatedAt = t0
			skipper := forge.Actor{Login: "skipper", Standing: "captain"}
			w.tr.Put(det, forge.Content{
				Items:  []forge.Item{{ID: "v1", Kind: forge.Review, Actor: skipper, ReviewState: "aye", CreatedAt: t0}},
				Totals: map[forge.ItemKind]int{forge.Review: 1},
			})
			feed := w.open(ctx, daemon.MonitorBody{})

			w.cycle(ctx)

			Expect(take(feed, 4)).To(Equal([]string{
				"fact|fleet/east!1|Vote by @skipper (captain): AYE.",
				"queued|fleet/east!1|wake (its author is in the wake list), for " + nameA,
				"sweep||ok, 1 thread read",
				"sent|" + nameA + "|3 facts, over its socket",
			}), "the new vote the vote line tells has no line, nor has its wake")
		})
	})

	Describe("over the control socket", func() {
		It("attaches eight monitors, refuses a ninth, and leaves nothing behind once they go", func(ctx SpecContext) {
			w.start()
			path := control.SocketPath(GinkgoT().TempDir())
			l, err := control.Listen(ctx, path)
			Expect(err).NotTo(HaveOccurred())
			sctx, stop := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- l.Serve(sctx, w.d) }()
			DeferCleanup(func() {
				stop()
				Eventually(served).WithTimeout(5 * time.Second).Should(Receive(BeNil()))
			})
			goroutines := runtime.NumGoroutine()

			for range 3 {
				var streams []*control.Stream
				for range monitor.MaxMonitors {
					resp, st, err := control.Open(ctx, path, monitorRequest(daemon.MonitorBody{}))
					Expect(err).NotTo(HaveOccurred())
					Expect(resp.OK).To(BeTrue())
					streams = append(streams, st)
				}
				resp, st, err := control.Open(ctx, path, monitorRequest(daemon.MonitorBody{}))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeTooManyMonitors}))
				Expect(st).To(BeNil())

				Expect(streams[0].Close()).To(Succeed())
				Eventually(w.events.Attached).WithTimeout(5 * time.Second).Should(Equal(monitor.MaxMonitors - 1))
				resp, st, err = control.Open(ctx, path, monitorRequest(daemon.MonitorBody{}))
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.OK).To(BeTrue(), "a place freed")
				streams[0] = st

				for _, s := range streams {
					Expect(s.Close()).To(Succeed())
				}
				Eventually(w.events.Attached).WithTimeout(5 * time.Second).Should(BeZero())
			}
			Eventually(runtime.NumGoroutine).WithTimeout(5*time.Second).Should(BeNumerically("<=", goroutines),
				"no stream's goroutine is left")
		})
	})
})
