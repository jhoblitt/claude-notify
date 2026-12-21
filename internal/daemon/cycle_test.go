package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/policy/policyfakes"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("Cycle", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
	})

	Context("with a bound pull request already observed", func() {
		BeforeEach(func() {
			h.bind(s1, 1, registry.Subscriber)
			h.observe(s1, 1)
			h.contents[node(1)] = content(comment("c1", alice))
		})

		It("offers a wake-eligible comment as one wake decision, then stores the record", func(ctx SpecContext) {
			h.cycle(ctx)

			Expect(h.offered(s1)).To(HaveLen(1))
			Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Wake)}))
			calls := h.called()
			Expect(calls).To(ContainElements("offer:s1", "set:s1"))
			Expect(indexOf(calls, "offer:s1")).To(BeNumerically("<", indexOf(calls, "set:s1")), "calls %v", calls)
			Expect(h.records[recordKey{s1, ref(1)}].SeenItems).To(HaveKey("c1"))
		})

		It("leaves the record unstored when Offer fails, and reads the thread again next sweep", func(ctx SpecContext) {
			h.deliverer.OfferReturns(errors.New("disk full"))
			h.deliverer.OfferStub = nil

			h.cycle(ctx)
			Expect(h.store.SetDeliveredCallCount()).To(BeZero())

			h.cycle(ctx)
			Expect(count(h.called(), "content:")).To(Equal(2), "the comment must be read and offered again")
			Expect(h.deliverer.OfferCallCount()).To(Equal(2))
		})

		It("does not write a record that did not change", func(ctx SpecContext) {
			h.cycle(ctx)
			Expect(h.store.SetDeliveredCallCount()).To(Equal(1))

			h.cycle(ctx)
			Expect(h.store.SetDeliveredCallCount()).To(Equal(1))
			Expect(h.deliverer.OfferCallCount()).To(Equal(1))
		})

		It("expires the policy's memory before anything else", func(ctx SpecContext) {
			h.cycle(ctx)
			Expect(h.called()[0]).To(Equal("expire"))
			Expect(h.policy.ExpireArgsForCall(0)).To(Equal(t0))
		})

		It("flushes the deliverer last", func(ctx SpecContext) {
			h.cycle(ctx)
			calls := h.called()
			Expect(calls[len(calls)-1]).To(Equal("flush"))
		})

		It("gives the policy the registered session's working directory", func(ctx SpecContext) {
			h.regs[s1] = session.Registration{ID: s1, Cwd: "/work/s1"}
			h.cycle(ctx)
			_, _, _, dir := h.policy.DecideAllArgsForCall(0)
			Expect(dir).To(Equal("/work/s1"))
		})

		It("gives the policy no directory for a session that is not registered", func(ctx SpecContext) {
			h.cycle(ctx)
			_, _, _, dir := h.policy.DecideAllArgsForCall(0)
			Expect(dir).To(BeEmpty())
		})

		It("keys every fact to the binding's thread when GitHub spells the repository differently", func(ctx SpecContext) {
			det := detection(1)
			det.Ref = forge.ThreadRef{Host: "github.com", Repo: "Octo/Renamed", Number: 1}
			h.dets[node(1)] = det

			h.cycle(ctx)

			_, facts, b, _ := h.policy.DecideAllArgsForCall(0)
			Expect(b.Thread).To(Equal(ref(1)))
			Expect(facts).NotTo(BeEmpty())
			for _, f := range facts {
				Expect(f.Thread).To(Equal(ref(1)), "fact %v", f.Kind)
			}
			Expect(h.offered(s1)).To(HaveLen(1))
			for _, dec := range h.offered(s1)[0] {
				Expect(dec.Fact.Thread).To(Equal(ref(1)), "decision %v", dec.Fact.Kind)
			}
		})

		It("reports a thread moved to another repository as unreadable without reading it", func(ctx SpecContext) {
			det := detection(1)
			det.RepoID = "R_elsewhere"
			h.dets[node(1)] = det

			h.cycle(ctx)

			Expect(count(h.called(), "content:")).To(BeZero())
			Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ThreadUnreadable, policy.Hold)}))
		})

		It("reports an own thread the account no longer authored as unreadable", func(ctx SpecContext) {
			det := detection(1)
			det.ViewerIsAuthor = false
			h.dets[node(1)] = det

			h.cycle(ctx)

			Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ThreadUnreadable, policy.Hold)}))
		})

		It("reads a recorded backport, which the account did not author, as the thread it is bound to", func(ctx SpecContext) {
			h.bindings[0].Own, h.bindings[0].BackportOf = false, 19026
			det := detection(1)
			det.ViewerIsAuthor = false
			h.dets[node(1)] = det

			h.cycle(ctx)

			Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Wake)}))
			Expect(h.logs.String()).NotTo(ContainSubstring("no longer matches"))
		})

		It("remembers push access from reviews before the policy decides", func(ctx SpecContext) {
			carol := forge.Actor{Login: "carol", Standing: "NONE", CanPush: true, CanPushKnown: true}
			h.contents[node(1)] = content(forge.Item{
				ID: "r1", Kind: forge.Review, Actor: carol, CreatedAt: t0.Add(-time.Minute), ReviewState: "COMMENTED",
			})

			h.cycle(ctx)

			calls := h.called()
			Expect(indexOf(calls, "remember:carol")).To(BeNumerically(">=", 0), "calls %v", calls)
			Expect(indexOf(calls, "remember:carol")).To(BeNumerically("<", indexOf(calls, "decide:s1")), "calls %v", calls)
			host, repo, login, canPush, at := h.policy.RememberPushArgsForCall(0)
			Expect([]any{host, repo, login, canPush, at}).To(Equal([]any{"github.com", "octo/repo", "carol", true, t0}))
			Expect(h.offered(s1)[0]).To(ContainElement(SatisfyAll(
				HaveField("Fact.Kind", differ.ItemsAdded),
				HaveField("Fact.Actor.Login", "carol"),
				HaveField("Disposition", policy.Wake),
			)), "carol's push access makes her review a wake")
		})

		It("flushes, and fails, when the detection read fails", func(ctx SpecContext) {
			h.forge.DetectStub = nil
			h.forge.DetectReturns(nil, forge.Budget{}, errors.New("network down"))

			Expect(h.d.Cycle(ctx)).To(MatchError(ContainSubstring("network down")))
			Expect(h.deliverer.FlushCallCount()).To(Equal(1))
			Expect(h.forge.ContentCallCount()).To(BeZero())
			Expect(h.deliverer.OfferCallCount()).To(BeZero())
		})
	})

	It("baselines a new binding with both reads and states its level only", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.contents[node(1)] = content(comment("c1", alice))

		h.cycle(ctx)

		Expect(h.called()).To(ContainElements("content:PR_1", "checks"))
		_, ds := h.forge.ChecksArgsForCall(0)
		Expect(ds).To(ConsistOf(HaveField("NodeID", node(1))))
		Expect(h.offered(s1)).To(HaveLen(1))
		Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.LevelStated, policy.Hold)}))
		Expect(h.offered(s1)[0][0].Fact.CI).To(Equal(differ.CIStateGreen))
		rec := h.records[recordKey{s1, ref(1)}]
		Expect(rec.SeenItems).To(HaveKey("c1"), "the baseline must hold the content it was read with")
	})

	It("does not baseline a new binding in a sweep below the budget floor", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.budget.Remaining = h.cfg.BudgetFloor - 1

		h.cycle(ctx)

		Expect(h.forge.ContentCallCount()).To(BeZero())
		Expect(h.forge.ChecksCallCount()).To(BeZero())
		Expect(h.deliverer.OfferCallCount()).To(BeZero())
		Expect(h.store.SetDeliveredCallCount()).To(BeZero())
		Expect(h.deliverer.FlushCallCount()).To(Equal(1))
	})

	It("does not baseline a new binding whose CI read failed", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.checks[node(1)] = forge.HeadChecks{Err: errors.New("timeout")}

		h.cycle(ctx)

		Expect(h.deliverer.OfferCallCount()).To(BeZero())
		Expect(h.store.SetDeliveredCallCount()).To(BeZero())
	})

	It("baselines an issue with a content read alone", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		det := detection(1)
		det.Kind, det.HeadOID, det.Rollup = forge.Issue, "", ""
		h.dets[node(1)] = det

		h.cycle(ctx)

		Expect(h.forge.ChecksCallCount()).To(BeZero())
		Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.LevelStated, policy.Hold)}))
	})

	It("reports an unreadable thread without its error text and goes on with the others", func(ctx SpecContext) {
		const secret = "SECRET-GITHUB-TEXT"
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.bind(s2, 2, registry.Subscriber)
		h.observe(s2, 2)
		det := detection(1)
		det.Err = errors.New(secret)
		h.dets[node(1)] = det
		h.contents[node(2)] = content(comment("c2", alice))

		h.cycle(ctx)

		Expect(h.called()).NotTo(ContainElement("content:PR_1"))
		Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ThreadUnreadable, policy.Hold)}))
		Expect(kinds(h.offered(s2)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Wake)}))
		for i := range h.deliverer.OfferCallCount() {
			_, _, decided := h.deliverer.OfferArgsForCall(i)
			Expect(fmt.Sprintf("%+v", decided)).NotTo(ContainSubstring(secret))
		}
	})

	It("skips only the thread whose content read failed", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.bind(s2, 2, registry.Subscriber)
		h.observe(s2, 2)
		h.contentErr[node(1)] = errors.New("bad gateway")
		h.contents[node(2)] = content(comment("c2", alice))

		h.cycle(ctx)

		Expect(h.offered(s1)).To(BeEmpty())
		Expect(h.records[recordKey{s1, ref(1)}]).To(Equal(baselined(1)), "the record must be left alone")
		Expect(h.called()).NotTo(ContainElement("set:s1"))
		Expect(h.offered(s2)).To(HaveLen(1))
	})

	It("diffs a thread whose CI read failed without CI, and reads its CI again next sweep", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.bind(s2, 2, registry.Subscriber)
		h.observe(s2, 2)
		h.contents[node(1)] = content(comment("c1", alice))
		h.checks[node(1)] = forge.HeadChecks{Err: errors.New("timeout")}
		h.checks[node(2)] = forge.HeadChecks{HeadOID: head1, Checks: failing}

		h.cycle(ctx)

		Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Wake)}))
		Expect(kinds(h.offered(s2)[0])).To(Equal([]string{kd(differ.CIFailing, policy.Wake)}))

		h.checks[node(1)] = forge.HeadChecks{HeadOID: head1, Checks: green}
		h.cycle(ctx)
		_, ds := h.forge.ChecksArgsForCall(1)
		Expect(ds).To(ContainElement(HaveField("NodeID", node(1))))
	})

	Describe("a thread without a usable read", func() {
		BeforeEach(func() {
			h.bind(s1, 1, registry.Subscriber)
			h.observe(s1, 1)
			h.contents[node(1)] = content(comment("c1", alice))
		})

		failContent := func(fail bool) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if fail {
				h.contentErr[node(1)] = errors.New("bad gateway")
			} else {
				delete(h.contentErr, node(1))
			}
		}

		It("tells nothing and loses nothing when its content read fails four sweeps and then succeeds", func(ctx SpecContext) {
			failContent(true)
			for range 4 {
				h.cycle(ctx)
			}
			Expect(h.offered(s1)).To(BeEmpty())
			Expect(h.records[recordKey{s1, ref(1)}]).To(Equal(baselined(1)))

			failContent(false)
			h.cycle(ctx)

			Expect(h.offered(s1)).To(HaveLen(1))
			Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Wake)}))
		})

		It("tells it unreadable once on the fifth sweep, and states its level on the next read", func(ctx SpecContext) {
			failContent(true)
			for range 4 {
				h.cycle(ctx)
			}
			Expect(h.offered(s1)).To(BeEmpty())

			h.cycle(ctx)
			Expect(h.offered(s1)).To(HaveLen(1))
			Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ThreadUnreadable, policy.Hold)}))

			h.cycle(ctx)
			Expect(h.offered(s1)).To(HaveLen(1), "unreadable is told once")
			Expect(count(h.called(), "content:")).To(Equal(6), "the read is tried every sweep")

			failContent(false)
			h.cycle(ctx)
			Expect(h.offered(s1)).To(HaveLen(2))
			Expect(kinds(h.offered(s1)[1])).To(Equal([]string{
				kd(differ.LevelStated, policy.Hold), kd(differ.ItemsAdded, policy.Wake),
			}))
		})

		It("produces no fact for a detection batch that failed as a whole", func(ctx SpecContext) {
			det := detection(1)
			h.dets[node(1)] = forge.Detection{NodeID: node(1), Err: fmt.Errorf("%w: status 502", forge.ErrBatchFailed)}

			h.cycle(ctx)

			Expect(h.offered(s1)).To(BeEmpty())
			Expect(h.called()).NotTo(ContainElement("set:s1"))
			Expect(h.logs.String()).To(ContainSubstring("detection batch failed"))

			h.dets[node(1)] = det
			h.cycle(ctx)
			Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Wake)}))
		})

		It("tells a detection batch that keeps failing unreadable on the fifth sweep", func(ctx SpecContext) {
			h.dets[node(1)] = forge.Detection{NodeID: node(1), Err: fmt.Errorf("%w: status 502", forge.ErrBatchFailed)}

			for range 4 {
				h.cycle(ctx)
			}
			Expect(h.offered(s1)).To(BeEmpty())
			h.cycle(ctx)

			Expect(h.offered(s1)).To(HaveLen(1))
			Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ThreadUnreadable, policy.Hold)}))
			Expect(statusOf(ctx, h.d).Sweep.Outcome).To(Equal(daemon.SweepPartial), "the thread was not read")
		})

		It("does not count a sweep below the budget floor", func(ctx SpecContext) {
			failContent(true)
			for range 4 {
				h.cycle(ctx)
			}
			h.budget.Remaining = 10
			for range 3 {
				h.cycle(ctx)
			}

			Expect(h.offered(s1)).To(BeEmpty())
		})
	})

	It("baselines a new binding without CI when its CI read fails for five sweeps", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.checks[node(1)] = forge.HeadChecks{Err: errors.New("timeout")}

		for range 4 {
			h.cycle(ctx)
		}
		Expect(h.offered(s1)).To(BeEmpty())
		h.cycle(ctx)

		Expect(h.offered(s1)).To(HaveLen(1))
		Expect(h.offered(s1)[0]).To(HaveExactElements(SatisfyAll(
			HaveField("Fact.Kind", differ.LevelStated), HaveField("Fact.CI", differ.CIStateUnknown))))
	})

	It("gives the differ a CI read that did not hold every check as incomplete", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.checks[node(1)] = forge.HeadChecks{HeadOID: head1, Checks: failing, Incomplete: true}

		h.cycle(ctx)

		Expect(h.offered(s1)).To(HaveLen(1))
		Expect(h.offered(s1)[0]).To(HaveExactElements(SatisfyAll(
			HaveField("Fact.Kind", differ.CIFailing), HaveField("Fact.Value", differ.ValueIncomplete))))
	})

	It("never wakes a watcher's copy", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.bind(s2, 1, registry.Watcher)
		h.observe(s2, 1)
		h.contents[node(1)] = content(comment("c1", alice))

		h.cycle(ctx)

		Expect(h.forge.ContentCallCount()).To(Equal(1), "one thread, one content read")
		Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Wake)}))
		Expect(kinds(h.offered(s2)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Hold)}))
	})

	It("tells the deliverer the data's time after a successful detection read only", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.cycle(ctx)
		Expect(h.deliverer.SweptCallCount()).To(Equal(1))
		host, at := h.deliverer.SweptArgsForCall(0)
		Expect([]any{host, at}).To(Equal([]any{"github.com", t0}))
		calls := h.called()
		Expect(indexOf(calls, "swept")).To(BeNumerically(">", indexOf(calls, "detect")), "calls %v", calls)

		h.forge.DetectStub = nil
		h.forge.DetectReturns(nil, forge.Budget{}, errors.New("network down"))
		Expect(h.d.Cycle(ctx)).NotTo(Succeed())
		Expect(h.deliverer.SweptCallCount()).To(Equal(1))
	})

	It("gives every sweep a deadline of its own", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		var deadline time.Time
		h.forge.DetectStub = func(dctx context.Context, _ []string) ([]forge.Detection, forge.Budget, error) {
			deadline, _ = dctx.Deadline()
			return []forge.Detection{detection(1)}, h.budget, nil
		}
		before := time.Now()

		h.cycle(ctx)

		Expect(h.cfg.SweepTimeout).To(BeZero(), "the default derives the deadline")
		Expect(deadline).To(BeTemporally("~", before.Add(2*h.cfg.Interval), 5*time.Second))
	})

	It("skips a binding a request removed after the sweep listed it", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.bind(s2, 1, registry.Watcher)
		h.observe(s2, 1)
		h.contents[node(1)] = content(comment("c1", alice))
		listed := h.store.BindingsStub
		calls := 0
		h.store.BindingsStub = func() []registry.Binding {
			bs := listed()
			if slices.Contains(h.called(), "detect") {
				// The first listing after the detection read is the sweep's.
				calls++
			}
			if calls > 1 {
				bs = slices.DeleteFunc(bs, func(b registry.Binding) bool { return b.Session == s2 })
			}
			return bs
		}

		h.cycle(ctx)

		Expect(h.offered(s1)).To(HaveLen(1))
		Expect(h.offered(s2)).To(BeEmpty(), "the binding was gone when its turn came")
		Expect(h.called()).NotTo(ContainElement("set:s2"))
		Expect(h.d.Cycle(ctx)).To(Succeed())
		Expect(count(h.called(), "content:")).To(Equal(2), "the thread is read again next sweep")
	})

	It("processes a binding a request changed after the sweep listed it, as it now stands", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.contents[node(1)] = content(comment("c1", alice))
		listed := h.store.BindingsStub
		calls := 0
		h.store.BindingsStub = func() []registry.Binding {
			calls++
			bs := listed()
			if calls > 2 {
				bs[0].Muted = true
			}
			return bs
		}

		h.cycle(ctx)

		_, _, b, _ := h.policy.DecideAllArgsForCall(0)
		Expect(b.Muted).To(BeTrue(), "the binding as muted mid-sweep")
		Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.ItemsAdded, policy.Hold)}))
		Expect(h.d.Cycle(ctx)).To(Succeed())
		Expect(count(h.called(), "content:")).To(Equal(1), "the sweep's reads were kept")
	})

	It("flushes under the caller's context when the sweep runs out of time", func(ctx SpecContext) {
		h.cfg.Interval, h.cfg.SweepTimeout = 10*time.Millisecond, 20*time.Millisecond
		h.rebuild()
		h.bind(s1, 1, registry.Subscriber)
		h.forge.DetectStub = func(dctx context.Context, _ []string) ([]forge.Detection, forge.Budget, error) {
			<-dctx.Done()
			return nil, forge.Budget{}, dctx.Err()
		}
		var flushErr error
		h.deliverer.FlushStub = func(fctx context.Context) { flushErr = fctx.Err() }

		Expect(h.d.Cycle(ctx)).To(MatchError(context.DeadlineExceeded))
		Expect(h.deliverer.FlushCallCount()).To(Equal(1))
		Expect(flushErr).NotTo(HaveOccurred())
	})

	It("flushes a sweep with nothing bound without reading GitHub", func(ctx SpecContext) {
		h.cycle(ctx)
		Expect(h.forge.DetectCallCount()).To(BeZero())
		Expect(h.deliverer.FlushCallCount()).To(Equal(1))
	})
})

var _ = Describe("a record compared with the one stored", func() {
	It("treats empty and missing maps and slices, and the same instant in other zones, as equal", func() {
		at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
		a := differ.Delivered{State: "OPEN", GreenSince: at}
		b := differ.Delivered{
			State: "OPEN", GreenSince: at.In(time.FixedZone("x", 3600)),
			SeenItems: map[string]time.Time{}, Labels: []string{}, Totals: map[forge.ItemKind]int{},
		}
		Expect(daemon.SameRecord(a, b)).To(BeTrue(), "%+v and %+v", a, b)
	})

	It("tells a changed field", func() {
		a := differ.Delivered{State: "OPEN", Labels: []string{"x"}}
		b := differ.Delivered{State: "OPEN", Labels: []string{"y"}}
		Expect(daemon.SameRecord(a, b)).To(BeFalse(), "%+v and %+v", a, b)
	})
})

func indexOf(calls []string, call string) int {
	for i, c := range calls {
		if c == call {
			return i
		}
	}
	return -1
}

var _ = Describe("a sweep of more than one host", func() {
	var (
		h  *harness
		tr *toy.Reader
	)

	// shortSweep gives each sweep a real deadline of sweep, so a host's
	// share of it, sweep / (2H), is in the tens of milliseconds.
	shortSweep := func(sweep time.Duration) {
		h.cfg.Interval, h.cfg.SweepTimeout = sweep/2, sweep
	}

	// ownPush makes github.com's thread 1, observed on head1, show a push of
	// head2, which s1's repository has, and a comment from alice; the policy
	// looks the head up in s1's repository under the context it decides in.
	ownPush := func() {
		finder := &policyfakes.FakeCommitFinder{}
		finder.HasCommitStub = func(fctx context.Context, _, oid string) (bool, error) {
			if err := fctx.Err(); err != nil {
				return false, err
			}
			return oid == head2, nil
		}
		h.real = githubPolicy(realPolicyConfig(), "me", finder)
		h.bind(s1, 1, registry.Subscriber)
		h.observe(s1, 1)
		h.regs[s1] = session.Registration{ID: s1, Cwd: "/work/s1"}
		h.contents[node(1)] = content(comment("c1", alice))
		moveDetection(h, func(d *forge.Detection) { d.HeadOID, d.UpdatedAt = head2, t0 })
	}

	// expectOwnPushSuppressed: s1 was offered github.com's thread 1's facts,
	// its push suppressed and alice's comment a wake.
	expectOwnPushSuppressed := func() {
		GinkgoHelper()
		Expect(h.offered(s1)).To(HaveLen(1))
		Expect(h.offered(s1)[0]).To(ContainElements(
			SatisfyAll(HaveField("Fact.Kind", differ.HeadChanged), HaveField("Disposition", policy.Suppress)),
			SatisfyAll(HaveField("Fact.Kind", differ.ItemsAdded), HaveField("Disposition", policy.Wake)),
		))
	}

	BeforeEach(func() {
		h = newHarness()
		var host daemon.Host
		host, tr = toyAt(toyHost)
		h.extra = []daemon.Host{host}
		h.rebuild()
	})

	It("reads and processes the toy host's threads in the sweep in which github.com's detection stalls past "+
		"its share, and skips github.com's thread, counting no miss", func(ctx SpecContext) {
		shortSweep(80 * time.Millisecond)
		h.cfg.UnreadableAfter = 1
		h.rebuild()
		h.bind(s1, 1, registry.Subscriber)
		h.bindOn(tr, toyHost, s2, 1)
		var share time.Duration
		h.forge.DetectStub = func(dctx context.Context, _ []string) ([]forge.Detection, forge.Budget, error) {
			deadline, _ := dctx.Deadline()
			share = time.Until(deadline)
			<-dctx.Done()
			return nil, forge.Budget{}, dctx.Err()
		}

		Expect(h.d.Cycle(ctx)).To(Succeed())

		Expect(share).To(BeNumerically("<=", h.cfg.SweepTimeout/4), "github.com's share of the sweep")
		Expect(h.stored(s2, toyRef(1))).To(BeTrue(), "the toy proposal is baselined")
		Expect(h.offered(s1)).To(BeEmpty(), "github.com's thread is skipped, not missed")
		Expect(statusOf(ctx, h.d).Hosts).To(HaveExactElements(
			SatisfyAll(HaveField("Skipped", 1), HaveField("Outcome", daemon.SweepPartial)),
			SatisfyAll(HaveField("Skipped", 0), HaveField("Outcome", daemon.SweepOK)),
		))
	})

	It("offers github.com's facts, its own push suppressed, in the sweep in which an unmetered host listed "+
		"before it waits out its share for a pace slot", func(ctx SpecContext) {
		shortSweep(80 * time.Millisecond)
		h.cfg.UnreadableAfter = 1
		ownPush()
		host, paced := toyAt(toyHost, func(d *forge.Declaration) { d.Unmetered = true })
		host.Pace = pace.New(1)
		paced.Gate(func(gctx context.Context, method, _ string) error {
			if !sweepRead(method) {
				return nil
			}
			<-gctx.Done()
			return fmt.Errorf("%w: the next is at a later minute", pace.ErrNoSlot)
		})
		h.extra = nil
		h.rebuildHosts(func(hs []daemon.Host) []daemon.Host { return []daemon.Host{host, hs[0]} })
		for n := 1; n <= 5; n++ {
			h.bindOn(paced, toyHost, s2, n)
		}

		Expect(h.d.Cycle(ctx)).To(Succeed())

		expectOwnPushSuppressed()
		Expect(h.offered(s2)).To(BeEmpty(), "the toy proposals left unread count no miss")
	})

	It("decides github.com's facts, its own push suppressed, after another host's read used the sweep up",
		func(ctx SpecContext) {
			shortSweep(80 * time.Millisecond)
			ownPush()
			h.rebuild()
			h.bindOn(tr, toyHost, s2, 1)
			tr.Gate(func(gctx context.Context, method, _ string) error {
				if method != "Detect" {
					return nil
				}
				// The toy's share began no earlier than the sweep, so the
				// sweep ends at most three quarters of a sweep after the
				// share does, however late the share began.
				share, _ := gctx.Deadline()
				<-time.After(time.Until(share.Add(3 * h.cfg.SweepTimeout / 4)))
				return gctx.Err()
			})

			Expect(h.d.Cycle(ctx)).To(MatchError(context.DeadlineExceeded))

			expectOwnPushSuppressed()
		})

	Describe("a toy content read failing with a deadline", func() {
		BeforeEach(func() {
			shortSweep(80 * time.Millisecond)
			h.cfg.UnreadableAfter = 1
			h.rebuild()
			h.bindOn(tr, toyHost, s1, 1)
		})

		It("adds nothing to the miss count when the host's share of the sweep cut it", func(ctx SpecContext) {
			tr.Gate(func(gctx context.Context, method, _ string) error {
				if method != "Content" {
					return nil
				}
				<-gctx.Done()
				return gctx.Err()
			})
			h.cycle(ctx)
			Expect(h.offered(s1)).To(BeEmpty())

			tr.Gate(nil)
			h.cycle(ctx)

			Expect(toldOn(h, s1, toyRef(1))).To(Equal([]differ.FactKind{differ.LevelStated}))
		})

		It("counts a miss when it fails so while the host's share is still live", func(ctx SpecContext) {
			tr.Gate(func(_ context.Context, method, _ string) error {
				if method != "Content" {
					return nil
				}
				return fmt.Errorf("request ran longer than 30s: %w", context.DeadlineExceeded)
			})

			h.cycle(ctx)

			Expect(toldOn(h, s1, toyRef(1))).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
		})
	})

	It("neither processes, misses nor counts skipped a thread whose content read the provider defers, reads it "+
		"again each sweep, and tells it unreadable once it was deferred SkippedUnreadableAfter sweeps in a row",
		func(ctx SpecContext) {
			h.bindOn(tr, toyHost, s1, 1)
			h.bindOn(tr, toyHost, s2, 2)
			tries := 0
			tr.Gate(func(_ context.Context, method, nodeID string) error {
				if method != "Content" || nodeID != toyNode(1) {
					return nil
				}
				tries++
				return fmt.Errorf("events beyond the cap: %w", forge.ErrDeferred)
			})

			for i := 1; i < h.cfg.SkippedUnreadableAfter; i++ {
				h.cycle(ctx)
				Expect(tries).To(Equal(i), "read again next sweep")
			}

			Expect(h.offered(s1)).To(BeEmpty(), "neither processed nor missed")
			Expect(h.stored(s2, toyRef(2))).To(BeTrue(), "the other proposal is processed")
			Expect(statusOf(ctx, h.d).Hosts[1].Skipped).To(BeZero())
			Expect(h.logs.String()).NotTo(ContainSubstring("reads were skipped"))
			h.cycle(ctx)
			Expect(toldOn(h, s1, toyRef(1))).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
		})

	It("skips, counting no miss, the threads a detection batch the pace refused left unread, and makes no "+
		"other read of the host that sweep", func(ctx SpecContext) {
		h.cfg.UnreadableAfter = 1
		h.rebuild()
		for n := 1; n <= 4; n++ {
			h.bindOn(tr, toyHost, s1, n)
		}
		refused := fmt.Errorf("%w: %w", forge.ErrBatchFailed, pace.ErrNoSlot)
		tr.AnswerDetect([]forge.Detection{
			toyDetection(1), toyDetection(2), {NodeID: toyNode(3), Err: refused}, {NodeID: toyNode(4), Err: refused},
		})

		h.cycle(ctx)

		Expect(h.offered(s1)).To(BeEmpty())
		Expect(count(tr.Calls(), "Content") + count(tr.Calls(), "Checks")).To(BeZero())
		Expect(statusOf(ctx, h.d).Hosts[1].Skipped).To(Equal(4))

		tr.AnswerDetect(nil)
		h.cycle(ctx)
		for n := 1; n <= 4; n++ {
			Expect(toldOn(h, s1, toyRef(n))).To(Equal([]differ.FactKind{differ.LevelStated}), "proposal %d", n)
		}
	})

	It("warns once a run when a host's reads were skipped SkippedWarnAfter sweeps in a row, tells a thread skipped "+
		"SkippedUnreadableAfter sweeps unreadable once, and shows the skipped threads in status", func(ctx SpecContext) {
		h.bindOn(tr, toyHost, s1, 1)
		tr.Gate(func(_ context.Context, method, _ string) error {
			if method != "Content" {
				return nil
			}
			return fmt.Errorf("%w: the next is at a later minute", pace.ErrNoSlot)
		})
		warned := func() []string {
			return slices.DeleteFunc(loudLogs(h.logs.String()), func(l string) bool {
				return !strings.Contains(l, "reads were skipped for the host's pace or its share of the sweep")
			})
		}

		for range h.cfg.SkippedWarnAfter - 1 {
			h.cycle(ctx)
		}
		Expect(warned()).To(BeEmpty())
		h.cycle(ctx)
		Expect(warned()).To(HaveExactElements(SatisfyAll(
			ContainSubstring(`"level":"WARN"`), ContainSubstring(`"host":"toy.test"`), ContainSubstring(`"skipped":1`))))
		for range h.cfg.SkippedUnreadableAfter - h.cfg.SkippedWarnAfter - 1 {
			h.cycle(ctx)
		}
		Expect(h.offered(s1)).To(BeEmpty())
		h.cycle(ctx)
		Expect(toldOn(h, s1, toyRef(1))).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
		h.cycle(ctx)
		h.cycle(ctx)

		Expect(toldOn(h, s1, toyRef(1))).To(HaveLen(1), "told once")
		Expect(warned()).To(HaveLen(1), "once a run")
		Expect(statusOf(ctx, h.d).Hosts[1].Skipped).To(Equal(1))
	})

	Describe("the token looked up before a host's reads", func() {
		It("reads and processes a host whose token was found in the sweep in which two others' could not be, "+
			"tries each of those once and reads neither, and counts their threads missed", func(ctx SpecContext) {
			shortSweep(160 * time.Millisecond)
			h.cfg.UnreadableAfter = 1
			stalled, sr := toyAt("stalled.test")
			failed, fr := toyAt("failed.test")
			ready, rr := toyAt("ready.test")
			prepared := map[string]int{}
			stalled.Prepare = func(pctx context.Context) error {
				prepared[stalled.Name]++
				<-pctx.Done()
				return pctx.Err()
			}
			failed.Prepare = func(context.Context) error {
				prepared[failed.Name]++
				return errors.New("no token for the host")
			}
			ready.Prepare = func(context.Context) error {
				prepared[ready.Name]++
				return nil
			}
			h.extra = []daemon.Host{stalled, failed, ready}
			h.rebuildHosts(func(hs []daemon.Host) []daemon.Host {
				hs[0].Prepare = func(context.Context) error {
					prepared["github.com"]++
					return nil
				}
				return hs
			})
			h.bindOn(sr, stalled.Name, s1, 1)
			h.bindOn(fr, failed.Name, s2, 1)
			h.bindOn(rr, ready.Name, "s3", 1)

			err := h.d.Cycle(ctx)

			Expect(err).To(MatchError(ContainSubstring("no token for the host")))
			Expect(err).To(MatchError(context.DeadlineExceeded))
			Expect(prepared).To(Equal(map[string]int{stalled.Name: 1, failed.Name: 1, ready.Name: 1}),
				"github.com, with nothing bound, is never prepared")
			Expect([]int{count(sr.Calls(), "Detect"), count(fr.Calls(), "Detect")}).To(Equal([]int{0, 0}))
			Expect(h.stored("s3", toyRefOn(ready.Name, 1))).To(BeTrue())
			Expect(toldOn(h, s1, toyRefOn(stalled.Name, 1))).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
			Expect(toldOn(h, s2, toyRefOn(failed.Name, 1))).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
		})

		It("counts the threads of a host whose lookup panicked missed, reads none of them, and reads the other host",
			func(ctx SpecContext) {
				h.cfg.UnreadableAfter = 1
				broken, br := toyAt("broken.test")
				ready, rr := toyAt("ready.test")
				broken.Prepare = func(context.Context) error { panic(panicText) }
				h.extra = []daemon.Host{broken, ready}
				h.rebuild()
				h.bindOn(br, broken.Name, s1, 1)
				h.bindOn(rr, ready.Name, s2, 1)

				err := h.d.Cycle(ctx)

				Expect(err).To(MatchError(forge.ErrPanicked))
				Expect(count(br.Calls(), "Detect")).To(BeZero())
				Expect(toldOn(h, s1, toyRefOn(broken.Name, 1))).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
				Expect(toldOn(h, s2, toyRefOn(ready.Name, 1))).To(Equal([]differ.FactKind{differ.LevelStated}))
				Expect(loudLogs(h.logs.String())).To(ContainElement(SatisfyAll(
					ContainSubstring(`"level":"ERROR","msg":"a provider's call panicked; it failed"`),
					ContainSubstring(`"host":"broken.test"`), ContainSubstring(`"method":"Prepare"`))))
				Expect(h.logs.String()).NotTo(ContainSubstring("IGNORE"))
			})

		It("is never looked up apart from the reads in a daemon of one host", func(ctx SpecContext) {
			h.extra = nil
			prepared := 0
			h.rebuildHosts(func(hs []daemon.Host) []daemon.Host {
				hs[0].Prepare = func(context.Context) error {
					prepared++
					return nil
				}
				return hs
			})
			h.bind(s1, 1, registry.Subscriber)

			h.cycle(ctx)

			Expect(prepared).To(BeZero())
			Expect(h.forge.DetectCallCount()).To(Equal(1))
		})
	})

	Describe("read order", func() {
		It("reads twelve due toy proposals, on a host whose pace serves five content or CI reads a sweep, within "+
			"three sweeps, least recently read first, none twice before every one once", func(ctx SpecContext) {
			host, paced := toyAt(toyHost)
			pacer := &daemonfakes.FakePacer{}
			pacer.PerMinuteReturns(5)
			host.Pace = pacer
			h.extra = []daemon.Host{host}
			h.rebuild()
			for n := 1; n <= 12; n++ {
				h.bindOn(paced, toyHost, s1, n)
			}
			served := 0
			var read []string
			paced.Gate(func(_ context.Context, method, nodeID string) error {
				if method != "Content" && method != "Checks" {
					return nil
				}
				if served == 5 {
					return fmt.Errorf("%w: the next is at a later minute", pace.ErrNoSlot)
				}
				served++
				if method == "Content" {
					read = append(read, nodeID)
				}
				return nil
			})
			sweep := func() []string {
				GinkgoHelper()
				served, read = 0, nil
				h.cycle(ctx)
				h.advance(time.Minute)
				return read
			}
			nodes := func(ns ...int) []string {
				out := make([]string, len(ns))
				for i, n := range ns {
					out[i] = toyNode(n)
				}
				return out
			}

			Expect(sweep()).To(Equal(nodes(1, 2, 3, 4)))
			Expect(sweep()).To(Equal(nodes(5, 6, 7, 8)))
			for n := 1; n <= 2; n++ {
				det := toyDetection(n)
				det.UpdatedAt = t0
				paced.Put(det, content())
			}
			Expect(sweep()).To(Equal(nodes(9, 10, 11, 12)), "the two read once wait for those never read")
			Expect(sweep()).To(Equal(nodes(1, 2)))
			for n := 1; n <= 12; n++ {
				Expect(h.stored(s1, toyRef(n))).To(BeTrue(), "proposal %d", n)
			}
		})

		// readThreeTimes reads github.com's threads 1 to 3, then thread 1
		// alone, then all three, and returns the third sweep's content reads.
		readThreeTimes := func(ctx context.Context) []string {
			GinkgoHelper()
			for n := 1; n <= 3; n++ {
				h.bind(s1, n, registry.Subscriber)
				h.observe(s1, n)
			}
			h.cycle(ctx)
			for _, ns := range [][]int{{1}, {1, 2, 3}} {
				h.advance(time.Minute)
				for _, n := range ns {
					d := h.dets[node(n)]
					d.UpdatedAt = h.now
					h.dets[node(n)] = d
				}
				h.calls = nil
				h.cycle(ctx)
			}
			return slices.DeleteFunc(h.called(), func(c string) bool { return !strings.HasPrefix(c, "content:") })
		}

		It("reads a github.com-only daemon's due threads in binding order", func(ctx SpecContext) {
			h.extra = nil
			h.rebuild()

			Expect(readThreeTimes(ctx)).To(Equal([]string{"content:PR_1", "content:PR_2", "content:PR_3"}))
		})

		It("reads github.com's due threads least recently read first beside another host", func(ctx SpecContext) {
			Expect(readThreeTimes(ctx)).To(Equal([]string{"content:PR_2", "content:PR_3", "content:PR_1"}))
		})
	})
})

// toyAt returns a host named name, read with the account toy-me through a
// fresh toy reader, whose declaration each of amend amends.
func toyAt(name string, amend ...func(*forge.Declaration)) (daemon.Host, *toy.Reader) {
	p := toy.New()
	for _, a := range amend {
		p.Amend(a)
	}
	r := p.Reader(name)
	return daemon.Host{Name: name, Provider: p, Reader: r, Account: "toy-me"}, r
}

// toyRefOn is toy proposal n on host.
func toyRefOn(host string, n int) forge.ThreadRef {
	r := toyRef(n)
	r.Host = host
	return r
}

// bindOn binds session as subscriber to toy proposal n on host, put on r with
// no items and its one check arrived.
func (h *harness) bindOn(r *toy.Reader, host, session string, n int) {
	b := toySubscriber(session, n)
	b.Thread.Host = host
	h.mu.Lock()
	h.bindings = append(h.bindings, b)
	h.mu.Unlock()
	det := toyDetection(n)
	det.Ref.Host = host
	r.Put(det, content())
	r.PutChecks(toyNode(n), forge.HeadChecks{
		HeadOID: head2, Checks: []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}},
	})
}

// rebuildHosts makes a new daemon over the hosts the harness gives,
// github.com first, as arrange arranges them.
func (h *harness) rebuildHosts(arrange func([]daemon.Host) []daemon.Host) {
	GinkgoHelper()
	deps := h.deps()
	deps.Hosts = arrange(deps.Hosts)
	d, err := daemon.New(deps, h.cfg)
	Expect(err).NotTo(HaveOccurred())
	h.d = d
}

// stored reports whether a record of session's binding to t was stored.
func (h *harness) stored(session string, t forge.ThreadRef) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.records[recordKey{session, t}]
	return ok
}

// toldOn lists the kinds of the facts about t offered to session.
func toldOn(h *harness, session string, t forge.ThreadRef) []differ.FactKind {
	var out []differ.FactKind
	for _, decided := range h.offered(session) {
		for _, d := range decided {
			if d.Fact.Thread == t {
				out = append(out, d.Fact.Kind)
			}
		}
	}
	return out
}

// sweepRead reports whether method is one of the reads a sweep makes of a
// bound thread.
func sweepRead(method string) bool {
	return method == "Detect" || method == "Content" || method == "Checks"
}
