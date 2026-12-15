package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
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
			h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
		h.budget.Remaining = h.cfg.BudgetFloor - 1

		h.cycle(ctx)

		Expect(h.forge.ContentCallCount()).To(BeZero())
		Expect(h.forge.ChecksCallCount()).To(BeZero())
		Expect(h.deliverer.OfferCallCount()).To(BeZero())
		Expect(h.store.SetDeliveredCallCount()).To(BeZero())
		Expect(h.deliverer.FlushCallCount()).To(Equal(1))
	})

	It("does not baseline a new binding whose CI read failed", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Owner)
		h.checks[node(1)] = forge.HeadChecks{Err: errors.New("timeout")}

		h.cycle(ctx)

		Expect(h.deliverer.OfferCallCount()).To(BeZero())
		Expect(h.store.SetDeliveredCallCount()).To(BeZero())
	})

	It("baselines an issue with a content read alone", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Owner)
		det := detection(1)
		det.Kind, det.HeadOID, det.Rollup = forge.Issue, "", ""
		h.dets[node(1)] = det

		h.cycle(ctx)

		Expect(h.forge.ChecksCallCount()).To(BeZero())
		Expect(kinds(h.offered(s1)[0])).To(Equal([]string{kd(differ.LevelStated, policy.Hold)}))
	})

	It("reports an unreadable thread without its error text and goes on with the others", func(ctx SpecContext) {
		const secret = "SECRET-GITHUB-TEXT"
		h.bind(s1, 1, registry.Owner)
		h.observe(s1, 1)
		h.bind(s2, 2, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
		h.observe(s1, 1)
		h.bind(s2, 2, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
		h.observe(s1, 1)
		h.bind(s2, 2, registry.Owner)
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
			h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
		h.observe(s1, 1)
		h.checks[node(1)] = forge.HeadChecks{HeadOID: head1, Checks: failing, Incomplete: true}

		h.cycle(ctx)

		Expect(h.offered(s1)).To(HaveLen(1))
		Expect(h.offered(s1)[0]).To(HaveExactElements(SatisfyAll(
			HaveField("Fact.Kind", differ.CIFailing), HaveField("Fact.Value", differ.ValueIncomplete))))
	})

	It("never wakes a watcher's copy", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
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
		h.bind(s1, 1, registry.Owner)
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
