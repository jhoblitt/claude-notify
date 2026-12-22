package daemon_test

import (
	"context"
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("an assign over the real registry, policy and deliverer", func() {
	const sidC = "0024cccc-2222-4000-8000-000000000000"

	var w *watched

	// oldName is proposal 1 under the path it had before a rename.
	oldName := func() forge.ThreadRef {
		t := proposal(1)
		t.Repo = "fleet/old"
		return t
	}
	failing := func(t forge.ThreadRef) differ.Fact { return differ.Fact{Kind: differ.CIFailing, Thread: t} }
	waitingWake := func(id string) int {
		for _, st := range w.dl.Status() {
			if st.Session == id {
				return st.WaitingWake
			}
		}
		return 0
	}

	// sidA is subscribed to proposal 1, muted, bound at creation, with a fact
	// waiting and the thread's hourly wake spent; sidB watches it; sidC
	// watches it under its old path, with a wake fact waiting.
	BeforeEach(func(ctx SpecContext) {
		w = newWatched()
		w.regs[sidC] = session.Registration{ID: sidC, PID: 103, Socket: "/run/cc-socks/103.sock"}
		w.budgets = policy.Budgets{ThreadPerHour: 1}
		w.renewPolicy()
		w.bindToy(sidA, 1, func(b *registry.Binding) { b.Muted, b.Origin = true, registry.OriginCreation })
		for _, b := range []registry.Binding{
			{Thread: proposal(1), Session: sidB},
			{Thread: oldName(), Session: sidC},
		} {
			b.NodeID, b.RepoID, b.Kind, b.Role, b.Origin = fleetNode(1), "R_fleet", forge.Change, registry.Watcher, registry.OriginCommand
			Expect(w.store.Bind(b)).To(Succeed())
		}
		w.start()
		Expect(w.dl.Offer(ctx, sidA, []policy.Decision{{Fact: failing(proposal(1)), Disposition: policy.Hold}})).To(Succeed())
		Expect(w.dl.Offer(ctx, sidC, []policy.Decision{{Fact: failing(oldName()), Disposition: policy.Wake}})).To(Succeed())
		w.pol.CommitWake(sidA, []policy.ThreadWake{{Thread: proposal(1), Fact: failing(proposal(1))}}, t0)
		Expect(waitingWake(sidC)).To(Equal(1))
	})

	It("refuses to pick among the sessions bound, and moves nothing", func(ctx SpecContext) {
		before := w.store.Bindings()

		Expect(w.d.Handle(ctx, request(control.OpAssign, "", toyThreadBody(1, sidC)))).
			To(Equal(control.Response{Outcome: daemon.OutcomeSeveralBound}))

		Expect(w.store.Bindings()).To(Equal(before))
		Expect(waitingWake(sidC)).To(Equal(1))
		Expect(w.store.Pending(sidA)).To(HaveLen(1))
	})

	It("moves the binding --from names as it was, and tells only the session it moved from", func(ctx SpecContext) {
		body := toyThreadBody(1, sidC)
		body.From = sidA

		Expect(w.d.Handle(ctx, request(control.OpAssignFrom, "", body))).
			To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

		moved := registry.Binding{
			Thread: proposal(1), NodeID: fleetNode(1), RepoID: "R_fleet", Kind: forge.Change, Own: true,
			Session: sidC, Role: registry.Subscriber, Origin: registry.OriginCreation, Muted: true,
		}
		watcher := registry.Binding{
			Thread: proposal(1), NodeID: fleetNode(1), RepoID: "R_fleet", Kind: forge.Change,
			Session: sidB, Role: registry.Watcher, Origin: registry.OriginCommand,
		}
		Expect(w.store.Bindings()).To(ConsistOf(moved, watcher))
		Expect(w.store.OptedOut(sidC, oldName())).To(BeFalse(), "the binding replaced records no opt-out")
		Expect(w.store.OptedOut(sidC, proposal(1))).To(BeFalse())
		Expect(waitingWake(sidC)).To(BeZero(), "a fact decided under its old binding no longer wakes it")
		Expect(w.store.Pending(sidA)).To(ConsistOf(SatisfyAll(
			HaveField("Kind", differ.BindingChanged), HaveField("Thread", proposal(1)))), "told, its waiting fact dropped")
		Expect(w.store.Pending(sidB)).To(BeEmpty())
		later := t0.Add(10 * time.Minute)
		Expect(w.pol.CheckWake(sidC, proposal(1), failing(proposal(1)), later)).To(BeFalse(), "the thread's wakes moved with it")
		Expect(w.pol.CheckWake(sidA, proposal(1), failing(proposal(1)), later)).To(BeTrue())
	})

	It("moves one subscriber's binding onto another subscriber's, which it replaces", func(ctx SpecContext) {
		Expect(w.store.Bind(registry.Binding{
			Thread: oldName(), NodeID: fleetNode(1), RepoID: "R_fleet", Kind: forge.Change, Own: true,
			Session: sidC, Role: registry.Subscriber, Origin: registry.OriginCommand,
		})).To(Succeed())
		Expect(waitingWake(sidC)).To(Equal(1))
		body := toyThreadBody(1, sidC)
		body.From = sidA

		Expect(w.d.Handle(ctx, request(control.OpAssignFrom, "", body))).
			To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

		Expect(w.store.Bindings()).To(ConsistOf(
			registry.Binding{
				Thread: proposal(1), NodeID: fleetNode(1), RepoID: "R_fleet", Kind: forge.Change, Own: true,
				Session: sidC, Role: registry.Subscriber, Origin: registry.OriginCreation, Muted: true,
			},
			HaveField("Session", sidB),
		))
		Expect(w.store.OptedOut(sidC, oldName())).To(BeFalse(), "the subscriber binding replaced records no opt-out")
		Expect(w.store.OptedOut(sidC, proposal(1))).To(BeFalse())
		Expect(waitingWake(sidC)).To(BeZero(), "a fact decided under its old binding no longer wakes it")
	})

	It("changes nothing when --from names the session it is moved to", func(ctx SpecContext) {
		before := w.store.Bindings()
		body := toyThreadBody(1, sidC)
		body.From = sidC

		Expect(w.d.Handle(ctx, request(control.OpAssignFrom, "", body))).
			To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

		Expect(w.store.Bindings()).To(Equal(before))
		Expect(waitingWake(sidC)).To(Equal(1))
		Expect(w.store.Pending(sidA)).To(ConsistOf(HaveField("Kind", differ.CIFailing)))
	})

	It("drops the waiting facts of the session it moved from under each name the move removed", func(ctx SpecContext) {
		Expect(w.store.Bind(registry.Binding{
			Thread: oldName(), NodeID: fleetNode(1), RepoID: "R_fleet", Kind: forge.Change,
			Session: sidA, Role: registry.Watcher, Origin: registry.OriginCommand,
		})).To(Succeed())
		Expect(w.dl.Offer(ctx, sidA, []policy.Decision{{Fact: failing(oldName()), Disposition: policy.Hold}})).To(Succeed())
		Expect(w.store.Pending(sidA)).To(HaveLen(2))
		body := toyThreadBody(1, sidC)
		body.From = sidA

		Expect(w.d.Handle(ctx, request(control.OpAssignFrom, "", body))).
			To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

		Expect(w.store.Bindings()).NotTo(ContainElement(HaveField("Session", sidA)))
		Expect(w.store.Pending(sidA)).To(ConsistOf(SatisfyAll(
			HaveField("Kind", differ.BindingChanged), HaveField("Thread", proposal(1)))))
	})

	It("moves an automatic binding onto a session that unsubscribed from the thread, which can then unmute and "+
		"mute it", func(ctx SpecContext) {
		Expect(w.store.Unbind(sidC, oldName())).To(Succeed())
		Expect(w.store.Bind(registry.Binding{
			Thread: proposal(1), NodeID: fleetNode(1), RepoID: "R_fleet", Kind: forge.Change, Own: true,
			Session: sidC, Role: registry.Subscriber, Origin: registry.OriginCommand,
		})).To(Succeed())
		Expect(w.store.Unbind(sidC, proposal(1))).To(Succeed())
		Expect(w.store.OptedOut(sidC, proposal(1))).To(BeTrue())
		body := toyThreadBody(1, sidC)
		body.From = sidA
		Expect(w.d.Handle(ctx, request(control.OpAssignFrom, "", body))).
			To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

		for _, step := range []struct {
			op    string
			muted bool
		}{{control.OpUnmute, false}, {control.OpMute, true}} {
			Expect(w.d.Handle(ctx, request(step.op, sidC, toyThreadBody(1, "")))).
				To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}), step.op)
			Expect(w.store.Bindings()).To(ContainElement(SatisfyAll(
				HaveField("Session", sidC), HaveField("Origin", registry.OriginCreation), HaveField("Muted", step.muted))))
		}
		Expect(w.store.OptedOut(sidC, proposal(1))).To(BeTrue(), "the move and the mutes end no opt-out")
	})
})

var _ = Describe("an assign_from on the control socket", func() {
	It("is an op a daemon of this release serves", func(ctx SpecContext) {
		w := newWatched()
		w.bindToy(sidA, 1)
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
		body := toyThreadBody(1, sidB)
		body.From = sidA

		resp, err := control.Call(ctx, path, request(control.OpAssignFrom, "", body))

		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: json.RawMessage(`{"not_registered":true}`)}))
		Expect(w.store.Bindings()).To(ConsistOf(HaveField("Session", sidB)))
	})
})
