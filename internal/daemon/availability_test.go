package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// fakeAfter stands in for time.After in the retry loops: it records each
// wait asked for, and its timer fires only when a spec fires it.
type fakeAfter struct {
	mu    sync.Mutex
	waits []time.Duration
	fires []chan time.Time
}

func (f *fakeAfter) after(d time.Duration) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := make(chan time.Time, 1)
	f.waits, f.fires = append(f.waits, d), append(f.fires, c)
	return c
}

// asked returns every wait asked for, in order.
func (f *fakeAfter) asked() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.waits)
}

// fire fires the i-th timer asked for.
func (f *fakeAfter) fire(i int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fires[i] <- t0
}

var errRefused = errors.New("requesting the account: status 401 Unauthorized")

var _ = Describe("a host whose account cannot be read", func() {
	const (
		timeout = 5 * time.Second
		polling = 10 * time.Millisecond
	)

	var (
		h     *harness
		tr    *toy.Reader
		timer *fakeAfter
		links map[string][]lookup.Reference
	)

	// unavailableToy is toy.test read through r, passed as the cli passes a
	// host whose account it could not read.
	unavailableToy := func(r *toy.Reader) daemon.Host {
		return daemon.Host{Name: toyHost, Provider: toy.New(), Reader: r, Unavailable: true}
	}

	rebuild := func() {
		GinkgoHelper()
		h.rebuild()
		h.d.SetAfter(timer.after)
	}

	// retries runs the daemon's retry loops until the spec ends, and returns
	// a channel closed when they have ended.
	retries := func(ctx context.Context) <-chan struct{} {
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.d.RetryUnavailable(runCtx)
		}()
		DeferCleanup(func() {
			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(BeClosed())
		})
		return done
	}

	// toyStatus is toy.test's line of the daemon's status.
	toyStatus := func(ctx context.Context) daemon.HostStatus {
		GinkgoHelper()
		hosts := statusOf(ctx, h.d).Hosts
		Expect(hosts).To(HaveLen(2))
		return hosts[1]
	}

	// recoverAs makes the toy's account login, fires the retry loop's
	// pending timer, and waits until status shows toy.test available.
	recoverAs := func(ctx context.Context, login string) {
		GinkgoHelper()
		tr.SetAccount(login, nil)
		Eventually(timer.asked).WithTimeout(timeout).WithPolling(polling).ShouldNot(BeEmpty())
		timer.fire(len(timer.asked()) - 1)
		Eventually(func() bool { return toyStatus(ctx).Available }).WithTimeout(timeout).WithPolling(polling).Should(BeTrue())
	}

	round := func(ctx context.Context) {
		GinkgoHelper()
		h.advance(h.cfg.InferEvery)
		h.cycle(ctx)
	}

	register := func(id string, at time.Time) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.regs[id] = session.Registration{ID: id, Cwd: "/work/" + id, RegisteredAt: at}
	}

	bindToySubscriber := func(b registry.Binding) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.bindings = append(h.bindings, b)
	}

	BeforeEach(func() {
		h = newHarness()
		h.account = "me"
		timer = &fakeAfter{}
		tr = toy.New().Reader(toyHost)
		tr.SetAccount("", errRefused)
		h.extra = []daemon.Host{unavailableToy(tr)}
		rebuild()
		links = map[string][]lookup.Reference{}
		h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) { return links, nil }
	})

	It("diffs the available host's threads every sweep, and a retry blocked in Account delays no sweep",
		func(ctx SpecContext) {
			h.cfg.Interval = 20 * time.Millisecond
			h.rebuild()
			h.bind(s1, 1, registry.Subscriber)
			bindToySubscriber(toySubscriber(s1, 1))
			release := tr.BlockAccount()
			DeferCleanup(release)
			l := &daemonfakes.FakeListener{}
			l.ServeStub = func(ctx context.Context, _ control.Handler) error {
				<-ctx.Done()
				return nil
			}
			runCtx, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- h.d.Run(runCtx, l) }()

			Eventually(tr.Calls).WithTimeout(timeout).WithPolling(polling).Should(ContainElement("Account"))
			sweeps := h.forge.DetectCallCount()
			Eventually(h.forge.DetectCallCount).WithTimeout(timeout).WithPolling(polling).
				Should(BeNumerically(">=", sweeps+3), "sweeps go on while the attempt waits")
			h.mu.Lock()
			Expect(h.records).To(HaveKey(recordKey{s1, ref(1)}), "github.com's binding was diffed")
			h.mu.Unlock()
			Expect(count(tr.Calls(), "Account")).To(Equal(1), "one attempt, still in flight")
			Expect(tr.Calls()).NotTo(ContainElement(HavePrefix("Detect")))

			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()),
				"Run stops its retry loop, the attempt in flight included")
		})

	It("tells the unavailable host's binding unreadable after exactly UnreadableAfter sweeps, not before",
		func(ctx SpecContext) {
			h.cfg.UnreadableAfter = 3
			rebuild()
			bindToySubscriber(toySubscriber(s1, 1))

			for range 2 {
				h.cycle(ctx)
				Expect(h.offered(s1)).To(BeEmpty())
			}
			h.cycle(ctx)

			Expect(factKinds(h, s1)).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
			Expect(tr.Calls()).To(BeEmpty(), "nothing is read through an unavailable host in a sweep")
			Expect(h.logs.String()).NotTo(ContainSubstring("not configured"))
		})

	It("retries with backoff: first after Interval, then doubling, capped at 30 minutes, never two in flight",
		func(ctx SpecContext) {
			retries(ctx)
			want := []time.Duration{
				time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute,
				30 * time.Minute, 30 * time.Minute,
			}
			for i, wait := range want {
				Eventually(timer.asked).WithTimeout(timeout).WithPolling(polling).Should(HaveLen(i + 1))
				Expect(timer.asked()[i]).To(Equal(wait), "wait %d", i)
				Expect(count(tr.Calls(), "Account")).To(Equal(i), "no attempt before its wait ends")
				timer.fire(i)
			}

			Eventually(timer.asked).WithTimeout(timeout).WithPolling(polling).Should(HaveLen(len(want) + 1))
			release := tr.BlockAccount()
			DeferCleanup(release)
			timer.fire(len(want))
			Eventually(func() int { return count(tr.Calls(), "Account") }).WithTimeout(timeout).WithPolling(polling).
				Should(Equal(len(want) + 1))
			Consistently(timer.asked).WithTimeout(200*time.Millisecond).WithPolling(polling).
				Should(HaveLen(len(want)+1), "no wait starts while an attempt is in flight")
			release()
			Eventually(timer.asked).WithTimeout(timeout).WithPolling(polling).Should(HaveLen(len(want) + 2))
			Expect(count(tr.Calls(), "Account")).To(Equal(len(want) + 1))
		})

	It("keeps a host whose account read panicked unavailable, retries it, and takes it once a read answers",
		func(ctx SpecContext) {
			tr.Gate(panicIn("Account"))
			done := retries(ctx)
			for i := range 2 {
				Eventually(timer.asked).WithTimeout(timeout).WithPolling(polling).Should(HaveLen(i + 1))
				timer.fire(i)
			}
			Eventually(timer.asked).WithTimeout(timeout).WithPolling(polling).Should(HaveLen(3), "retried after each panic")
			Expect(toyStatus(ctx).Available).To(BeFalse())

			tr.Gate(nil)
			recoverAs(ctx, "toy-me")

			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(BeClosed())
			Expect(count(tr.Calls(), "Account")).To(Equal(3))
			Expect(h.logs.String()).NotTo(ContainSubstring("IGNORE"))
		})

	It("logs only the change to available at info, each attempt at debug, and never reads the account again",
		func(ctx SpecContext) {
			done := retries(ctx)
			for i := range 2 {
				Eventually(timer.asked).WithTimeout(timeout).WithPolling(polling).Should(HaveLen(i + 1))
				timer.fire(i)
			}
			Eventually(timer.asked).WithTimeout(timeout).WithPolling(polling).Should(HaveLen(3))
			recoverAs(ctx, "toy-me")

			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(BeClosed(), "the loop ends")
			Expect(count(tr.Calls(), "Account")).To(Equal(3))
			loud := slices.DeleteFunc(loudLogs(h.logs.String()), func(l string) bool { return !strings.Contains(l, toyHost) })
			Expect(loud).To(HaveExactElements(SatisfyAll(
				ContainSubstring(`"level":"INFO","msg":"host available"`),
				ContainSubstring(`"host":"toy.test"`), ContainSubstring(`"account":"toy-me"`))))
			Expect(strings.Count(h.logs.String(), `"level":"DEBUG","msg":"reading the host's account failed`)).To(Equal(2))
			Expect(timer.asked()).To(HaveLen(3), "no wait after recovery")
		})

	It("makes no inference read on the unavailable host, counts nothing against its references, "+
		"and reads them after recovery", func(ctx SpecContext) {
		register(s1, t0.Add(-time.Hour))
		tr.Put(toyDetection(3), content())
		h.forge.ResolveReturns(detection(4), nil)
		links[s1] = []lookup.Reference{{Ref: toyRef(3), Created: true}, {Ref: ref(4), Created: true}}
		retries(ctx)

		for range 6 {
			round(ctx)
		}

		Expect(tr.Calls()).NotTo(ContainElement("Resolve"))
		Expect(boundArgs(h)).To(ConsistOf(HaveField("Thread", ref(4))))
		Expect(h.logs.String()).NotTo(ContainSubstring("invalid pull request references"))

		recoverAs(ctx, "toy-me")
		round(ctx)

		Expect(count(tr.Calls(), "Resolve")).To(Equal(1))
		Expect(boundArgs(h)).To(ConsistOf(HaveField("Thread", ref(4)),
			SatisfyAll(HaveField("Thread", toyRef(3)), HaveField("Session", s1))))
	})

	It("never searches the unavailable host for derived subjects nor reads an original through it, "+
		"and binds its follow-up and an assigned follow-up whose original a session links on the first round "+
		"after recovery", func(ctx SpecContext) {
		register(s1, t0.Add(-time.Hour))
		orig := toySubscriber(s2, 1)
		orig.RepoID = "R_toy"
		bindToySubscriber(orig)
		tr.PutDerived(forge.Derived{Ref: toyRef(2), NodeID: toyNode(2), RepoID: "R_toy", Of: 1})
		links[s1] = []lookup.Reference{{Ref: toyRef(12)}}
		tr.PutDerived(forge.Derived{Ref: toyRef(20), NodeID: toyNode(20), RepoID: "R_toy", Assigned: true, Of: 12})
		tr.PutOriginal(toyRef(12), forge.Original{
			Detection: forge.Detection{
				Ref: toyRef(12), NodeID: toyNode(12), RepoID: "R_toy", Kind: forge.Change, State: "active",
			},
			ApprovedByAccount: true,
		})
		retries(ctx)

		round(ctx)
		round(ctx)

		Expect(tr.Calls()).NotTo(ContainElement(Or(HavePrefix("Derived"), HavePrefix("OriginalBy"))))
		Expect(boundArgs(h)).To(BeEmpty())

		recoverAs(ctx, "toy-me")
		round(ctx)

		Expect(tr.Calls()).To(ContainElements("Derived:octo/repo@toy-me", "OriginalBy:toy.test/octo/repo!12@toy-me"))
		Expect(boundArgs(h)).To(ConsistOf(
			SatisfyAll(HaveField("Thread", toyRef(2)), HaveField("Session", s2),
				HaveField("BackportOf", 1), HaveField("BackportBasis", registry.BasisOpened)),
			SatisfyAll(HaveField("Thread", toyRef(20)), HaveField("Session", s1),
				HaveField("BackportOf", 12), HaveField("BackportBasis", registry.BasisAssigned)),
		))
	})

	It("makes no commit read of the unavailable host's linked proposals, and binds one the account committed to "+
		"in a session's directory on the first round after recovery", func(ctx SpecContext) {
		const oid = "1234567890abcdef1234567890abcdef12345678"
		register(s1, t0.Add(-time.Hour))
		links[s1] = []lookup.Reference{{Ref: toyRef(1)}}
		det := toyDetection(1)
		det.ViewerIsAuthor = false
		tr.PutCommits(forge.Commits{Ref: toyRef(1), Detection: det, OIDs: []string{oid}})
		h.reflog.MadeHereReturns(true, nil)
		retries(ctx)

		round(ctx)
		round(ctx)

		Expect(tr.Calls()).NotTo(ContainElement(HavePrefix("CommitsBy")))
		Expect(boundArgs(h)).To(BeEmpty())

		recoverAs(ctx, "toy-me")
		round(ctx)

		Expect(tr.Calls()).To(ContainElement("CommitsBy:toy.test/octo/repo!1@toy-me"))
		Expect(boundArgs(h)).To(ConsistOf(SatisfyAll(
			HaveField("Thread", toyRef(1)), HaveField("Session", s1), HaveField("Committed", true))))
	})

	It("takes the login read on recovery as the host's account, and the next round's account-scoped reads carry it",
		func(ctx SpecContext) {
			register(s1, t0.Add(-time.Hour))
			links[s1] = []lookup.Reference{{Ref: toyRef(1)}}
			retries(ctx)
			round(ctx)

			recoverAs(ctx, "toy-captain")
			round(ctx)

			Expect(toyStatus(ctx).Account).To(Equal("toy-captain"))
			Expect(tr.Calls()).To(ContainElements("Derived:@toy-captain", "CommitsBy:toy.test/octo/repo!1@toy-captain"))
		})

	It("treats a host passed with no account and without Unavailable as available: swept, not retried, "+
		"shown available", func(ctx SpecContext) {
		h.extra = []daemon.Host{{Name: toyHost, Provider: toy.New(), Reader: tr}}
		rebuild()
		bindToySubscriber(toySubscriber(s1, 1))
		tr.Put(toyDetection(1), content())
		tr.PutChecks(toyNode(1), forge.HeadChecks{
			HeadOID: head2, Checks: []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}},
		})

		h.cycle(ctx)

		Expect(tr.Calls()).To(ContainElement("Detect:" + toyNode(1)))
		Eventually(retries(ctx)).WithTimeout(timeout).WithPolling(polling).Should(BeClosed(), "nothing to retry")
		Expect(timer.asked()).To(BeEmpty())
		Expect(tr.Calls()).NotTo(ContainElement("Account"))
		Expect(toyStatus(ctx)).To(SatisfyAll(HaveField("Available", true), HaveField("Outcome", daemon.SweepOK)))
	})

	It("sets the viewer before marking the host available, so the account's label change in the first sweep "+
		"that reads the host is suppressed", func(ctx SpecContext) {
		toyDecl := toy.New().Declaration()
		h.real = policy.New([]policy.Host{
			policy.HostFromConfig("github.com", "https://github.com", github.Declaration(), realPolicyConfig()),
			policy.DefaultHost(toyHost, "https://toy.test", toyDecl),
		}, policy.Budgets{}, nil)
		var availableAtSet []bool
		h.policy.SetViewerStub = func(host, login string) {
			var st daemon.StatusResult
			resp := h.d.Handle(context.Background(), control.Request{Op: control.OpStatus})
			if json.Unmarshal(resp.Body, &st) == nil && len(st.Hosts) == 2 {
				h.mu.Lock()
				availableAtSet = append(availableAtSet, st.Hosts[1].Available)
				h.mu.Unlock()
			}
			h.real.SetViewer(host, login)
		}
		b := toySubscriber(s1, 1)
		bindToySubscriber(b)
		empty := content()
		toyChecks := []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}}
		_, rec := differ.Diff(differ.Input{
			Decl: &toyDecl, Cur: toyDetection(1), Content: &empty, Checks: toyChecks, ChecksHeadOID: head2, Now: t0,
		}, h.cfg.Grace, h.cfg.FewerChecksWait)
		h.records[recordKey{s1, b.Thread}] = rec
		labeled := toyDetection(1)
		labeled.Labels, labeled.UpdatedAt = []string{"storm-warning"}, t0
		tr.Put(labeled, forge.Content{
			Totals: map[forge.ItemKind]int{},
			Events: []forge.Event{{
				Kind: forge.Labeled, Name: "storm-warning", Actor: forge.Actor{Login: "toy-me", Standing: "captain"},
			}},
		})
		tr.PutChecks(toyNode(1), forge.HeadChecks{HeadOID: head2, Checks: toyChecks})
		retries(ctx)
		h.cycle(ctx)

		recoverAs(ctx, "toy-me")
		h.advance(time.Minute)
		h.cycle(ctx)

		h.mu.Lock()
		Expect(availableAtSet).To(Equal([]bool{false}), "the viewer is set while the host is still unavailable")
		h.mu.Unlock()
		Expect(h.offered(s1)).To(HaveLen(1))
		Expect(kinds(h.offered(s1)[0])).To(ContainElement(kd(differ.LabelsAdded, policy.Suppress)))
	})

	It("is clean under the race detector when a retry completes while a sweep, a status request and a hook "+
		"are in flight", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		bindToySubscriber(toySubscriber(s1, 1))
		tr.Put(toyDetection(1), content())
		gate := make(chan struct{})
		entered := make(chan string, 3)
		detect := h.forge.DetectStub
		h.forge.DetectStub = func(ctx context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
			entered <- "sweep"
			<-gate
			return detect(ctx, ids)
		}
		var statusHeld atomic.Bool
		h.deliverer.StatusStub = func() []deliver.SessionStatus {
			if statusHeld.CompareAndSwap(false, true) {
				entered <- "status"
				<-gate
			}
			return nil
		}
		h.deliverer.OnHookStub = func(context.Context, deliver.HookEvent) deliver.HookReply {
			entered <- "hook"
			<-gate
			return deliver.HookReply{}
		}
		retries(ctx)
		var wg sync.WaitGroup
		wg.Go(func() {
			defer GinkgoRecover()
			Expect(h.d.Cycle(ctx)).To(Succeed())
		})
		wg.Go(func() {
			defer GinkgoRecover()
			Expect(h.d.Handle(ctx, control.Request{Op: control.OpStatus}).OK).To(BeTrue())
		})
		wg.Go(func() {
			defer GinkgoRecover()
			Expect(h.d.Handle(ctx, request(control.OpHook, s1, promptBody())).OK).To(BeTrue())
		})
		var in []string
		for range 3 {
			var got string
			Eventually(entered).WithTimeout(timeout).WithPolling(polling).Should(Receive(&got), "in flight: %v", in)
			in = append(in, got)
		}
		Expect(in).To(ConsistOf("sweep", "status", "hook"))

		recoverAs(ctx, "toy-me")
		close(gate)
		wg.Wait()
		h.cycle(ctx)

		Expect(tr.Calls()).To(ContainElement("Detect:" + toyNode(1)))
		Expect(toyStatus(ctx)).To(SatisfyAll(HaveField("Available", true), HaveField("Account", "toy-me")))
	})

	It("reports Available false with Since while unavailable, then true after recovery", func(ctx SpecContext) {
		retries(ctx)

		Expect(toyStatus(ctx)).To(Equal(daemon.HostStatus{
			Host: toyHost, Provider: "toy", Available: false, Since: t0, Outcome: daemon.HostUnavailable,
		}))

		h.advance(time.Hour)
		recoverAs(ctx, "toy-me")

		Expect(toyStatus(ctx)).To(Equal(daemon.HostStatus{
			Host: toyHost, Provider: "toy", Account: "toy-me", Available: true, Outcome: daemon.SweepNone,
		}))
	})

	It("has a zero sweep budget and an empty wake list while the legacy host is unavailable", func(ctx SpecContext) {
		deps := h.deps()
		deps.Hosts[0].Unavailable = true
		deps.Hosts[1] = daemon.Host{Name: toyHost, Provider: toy.New(), Reader: tr, Account: "toy-me"}
		d, err := daemon.New(deps, h.cfg)
		Expect(err).NotTo(HaveOccurred())
		h.policy.WakeAssociationsReturns([]string{"OWNER"})
		h.bind(s1, 1, registry.Subscriber)
		bindToySubscriber(toySubscriber(s1, 1))
		tr.Put(toyDetection(1), content())

		Expect(d.Cycle(ctx)).To(Succeed())
		resp := d.Handle(ctx, control.Request{Op: control.OpStatus})
		st := decodeStatus(resp)

		Expect(h.forge.DetectCallCount()).To(BeZero())
		Expect(st.Sweep.BudgetRemaining).To(BeZero())
		Expect(st.Sweep.BudgetResetAt).To(BeZero())
		Expect(string(resp.Body)).To(ContainSubstring(`"wake_associations":[]`))
		Expect(st.Hosts[1].BudgetRemaining).To(Equal(5000))
	})

	It("reports the sweep partial, github.com ok and toy.test unavailable while toy.test's bound threads are not read",
		func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			bindToySubscriber(toySubscriber(s1, 1))

			h.cycle(ctx)
			st := statusOf(ctx, h.d)

			Expect(st.Sweep.Outcome).To(Equal(daemon.SweepPartial))
			Expect(st.Hosts).To(HaveExactElements(
				SatisfyAll(HaveField("Host", "github.com"), HaveField("Outcome", daemon.SweepOK)),
				SatisfyAll(HaveField("Host", toyHost), HaveField("Outcome", daemon.HostUnavailable)),
			))
		})

	It("is not started by New with a non-positive AccountTimeout", func() {
		cfg := daemon.Defaults()
		cfg.AccountTimeout = 0

		_, err := daemon.New(h.deps(), cfg)

		Expect(err).To(MatchError(daemon.ErrInvalidConfig))
		Expect(err).To(MatchError(ContainSubstring("account timeout 0s is not positive")))
	})
})
