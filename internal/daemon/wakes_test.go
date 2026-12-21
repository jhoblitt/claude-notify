package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// ciFailing is a fact on thread 1 that spends its hourly wake budget.
var ciFailing = differ.Fact{Kind: differ.CIFailing, Thread: ref(1)}

var _ = Describe("a thread's wake budget, which is each session's own", func() {
	Describe("over the harness's real policy", func() {
		var h *harness

		BeforeEach(func() {
			h = newHarness()
			h.regs[s1] = session.Registration{ID: s1, PID: 1}
			h.regs[s2] = session.Registration{ID: s2, PID: 2}
			h.policy.MoveWakesStub = func(from, to string, t *forge.ThreadRef) {
				h.log("wakes:%s->%s", from, to)
				h.real.MoveWakes(from, to, t)
			}
		})

		// spend has session use the thread's hourly budget of four on thread
		// 1, a minute apart from t0.
		spend := func(session string) {
			for i := range 4 {
				h.real.CommitWake(session, []policy.ThreadWake{{Thread: ref(1), Fact: ciFailing}}, t0.Add(time.Duration(i)*time.Minute))
			}
			Expect(h.real.CheckWake(session, ref(1), ciFailing, t0.Add(10*time.Minute))).To(BeFalse())
		}

		It("passes Restore a bound that accepts only a subscriber of exactly that thread",
			func() {
				h.bindings = []registry.Binding{binding(s1, 1, registry.Subscriber), binding(s2, 1, registry.Watcher)}
				h.rebuild()

				_, _, bound := h.policy.RestoreArgsForCall(h.policy.RestoreCallCount() - 1)
				Expect(bound(s1, ref(1))).To(BeTrue(), "a subscriber")
				Expect(bound(s2, ref(1))).To(BeFalse(), "a watcher")
				Expect(bound(s1, ref(2))).To(BeFalse(), "a thread the session is not bound to")
				renamed := ref(1)
				renamed.Repo = "octo/renamed"
				Expect(bound(s1, renamed)).To(BeFalse(), "the thread under another name")
			})

		It("holds back the session an assign moves a thread to, as it held back the one it moved from",
			func(ctx SpecContext) {
				h.bind(s1, 1, registry.Subscriber)
				spend(s1)

				req := request(control.OpAssign, "", daemon.ThreadBody{Repo: "octo/repo", Number: 1, Target: s2})
				Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))

				Expect(h.real.CheckWake(s2, ref(1), ciFailing, t0.Add(10*time.Minute))).To(BeFalse(), "a fifth within the hour")
				Expect(h.real.CheckWake(s2, ref(1), ciFailing, t0.Add(time.Hour))).To(BeTrue(), "the first wake left the hour")
				Expect(h.real.CheckWake(s1, ref(1), ciFailing, t0.Add(10*time.Minute))).To(BeTrue(),
					"the moved-from session's wakes went with the binding")
				Expect(h.policy.MoveWakesCallCount()).To(Equal(1))
				_, _, t := h.policy.MoveWakesArgsForCall(0)
				Expect(t).To(Equal(new(ref(1))))
			})

		It("moves no wakes when an assign names the session that holds the binding", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			req := request(control.OpAssign, "", daemon.ThreadBody{Repo: "octo/repo", Number: 1, Target: s1})
			Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			Expect(h.policy.MoveWakesCallCount()).To(BeZero())
		})

		Describe("a cleared session", func() {
			BeforeEach(func() {
				h.sessions.RegisterStub = func(r session.Registration, _ string) string {
					h.log("register:%s", r.ID)
					return "old"
				}
				h.store.MoveSessionStub = func(from, to string) error {
					h.log("move:%s->%s", from, to)
					return nil
				}
				h.deliverer.MovedStub = func(from, to string) { h.log("moved:%s->%s", from, to) }
				h.deliverer.OnHookStub = func(_ context.Context, e deliver.HookEvent) deliver.HookReply {
					h.log("onhook:%s", e.Session)
					return deliver.HookReply{}
				}
			})

			clearSession := func(ctx context.Context) {
				GinkgoHelper()
				body := promptBody()
				body.Event, body.Source = deliver.EventSessionStart, session.SourceClear
				Expect(h.d.Handle(ctx, request(control.OpHook, s1, body)).OK).To(BeTrue())
			}

			It("is held back as the session it was before the clear, its wakes moved before its queue", func(ctx SpecContext) {
				spend("old")

				clearSession(ctx)

				Expect(h.real.CheckWake(s1, ref(1), ciFailing, t0.Add(10*time.Minute))).To(BeFalse())
				Expect(h.called()).To(Equal([]string{
					"register:s1", "move:old->s1", "wakes:old->s1", "moved:old->s1", "onhook:s1",
				}))
				_, _, t := h.policy.MoveWakesArgsForCall(0)
				Expect(t).To(BeNil(), "every thread")
			})

			It("is held back after a move that succeeds only when tried again at a sweep", func(ctx SpecContext) {
				spend("old")
				failures := 2
				h.store.MoveSessionStub = func(from, to string) error {
					h.log("move:%s->%s", from, to)
					if failures > 0 {
						failures--
						return errors.New("disk full")
					}
					return nil
				}

				clearSession(ctx)
				Expect(h.policy.MoveWakesCallCount()).To(BeZero(), "the records did not move")
				Expect(h.real.CheckWake(s1, ref(1), ciFailing, t0.Add(10*time.Minute))).To(BeTrue())

				h.cycle(ctx)

				Expect(h.policy.MoveWakesCallCount()).To(Equal(1))
				Expect(h.real.CheckWake(s1, ref(1), ciFailing, t0.Add(10*time.Minute))).To(BeFalse())
				Expect(h.called()).To(ContainElements("wakes:old->s1", "moved:old->s1"))
			})
		})
	})

	Describe("across a restart", func() {
		const sockB = "/run/cc-socks/102.sock"

		// framesTo counts the frames w wrote to id.
		framesTo := func(w *watched, id string) int {
			n := 0
			for i := range w.sender.SendCallCount() {
				if _, reg, _, _ := w.sender.SendArgsForCall(i); reg.ID == id {
					n++
				}
			}
			return n
		}
		// comments are k captain comments on proposal 1, the jth made j minutes after t0.
		comments := func(k int) []forge.Item {
			var items []forge.Item
			for j := 1; j <= k; j++ {
				items = append(items, toyComment(fmt.Sprintf("N_%d", j), captain, t0.Add(time.Duration(j)*time.Minute)))
			}
			return items
		}
		// twins are a daemon whose session sidA spent proposal 1's hourly
		// budget of two, a frame each, before proposal 1 was assigned to
		// sidB: twice, each with its own directory and clock.
		twins := func(ctx context.Context) [2]*watched {
			GinkgoHelper()
			var out [2]*watched
			for i := range out {
				w := newWatched()
				w.regs[sidB] = session.Registration{ID: sidB, PID: 102, Socket: sockB}
				w.budgets = policy.Budgets{ThreadPerHour: 2}
				w.renewPolicy()
				w.budgeted()
				w.bindToy(sidA, 1)
				w.start()
				w.cycle(ctx)
				for k := 1; k <= 2; k++ {
					w.clock.advance(time.Minute)
					w.show(1, "active", t0.Add(time.Duration(k)*time.Minute), comments(k)...)
					w.cycle(ctx)
					Expect(framesTo(w, sidA)).To(Equal(k), "the frame of comment %d", k)
					w.deliver(ctx, k-1)
				}
				Expect(w.d.Handle(ctx, request(control.OpAssign, "", toyThreadBody(1, sidB)))).
					To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
				// sidB's first read of the thread, which tells it nothing new.
				w.clock.advance(time.Minute)
				w.cycle(ctx)
				Expect(framesTo(w, sidB)).To(BeZero())
				out[i] = w
			}
			return out
		}

		It("holds back the session a thread was assigned to exactly as a daemon that never stopped does",
			func(ctx SpecContext) {
				ws := twins(ctx)
				ws[1].restart()

				var got [2][]int
				for i, w := range ws {
					w.clock.advance(time.Minute)
					w.show(1, "active", t0.Add(4*time.Minute), comments(3)...)
					w.cycle(ctx)
					got[i] = append(got[i], framesTo(w, sidB))
					Expect(w.store.Pending(sidB)).To(ContainElement(SatisfyAll(
						HaveField("Kind", differ.ItemsAdded), HaveField("Wake", true))), "twin %d: the comment waits", i)

					w.clock.advance(time.Hour)
					w.cycle(ctx)
					w.d.Tick(ctx)
					got[i] = append(got[i], framesTo(w, sidB))
				}

				Expect(got[0]).To(Equal([]int{0, 1}), "held for the hour sidA's two wakes cover, then woken")
				Expect(got[1]).To(Equal(got[0]))
			})
	})
})
