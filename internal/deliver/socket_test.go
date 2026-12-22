package deliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// toyThread is a thread on a second host, toy.test.
func toyThread() forge.ThreadRef {
	return forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: "change", Number: 5}
}

var _ = Describe("socket digests", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.start()
	})

	It("goes written, delivered and completed in an idle session, leaving the queue empty on disk", func() {
		h.offer(s1, wake(state(1, "CLOSED")), hold(comments(2, bob, 1)))

		h.flush()

		Expect(h.sender.SendCallCount()).To(Equal(1))
		_, reg, from, text := h.sender.SendArgsForCall(0)
		Expect(reg).To(Equal(h.regs[s1]))
		Expect(from).To(Equal("claude-notify"))
		Expect(text).To(ContainSubstring(header(1)))
		Expect(text).To(ContainSubstring(header(2)))
		Expect(h.status(s1).Waiting).To(BeZero())
		Expect(h.status(s1).InFlight).To(Equal(2))

		reply := h.prompt(s1, text)
		Expect(reply.Context).To(BeEmpty(), "nothing else is waiting")
		Expect(h.onDisk(s1)).To(HaveLen(2), "delivered is not completed")

		h.stop(s1)

		Expect(h.onDisk(s1)).To(BeEmpty())
		Expect(h.status(s1).InFlight).To(BeZero())
		h.expectNoListedName(reply)
	})

	It("takes a late prompt event in a busy session for a delivery, with no fault", func() {
		h.setStatus(s1, session.StatusBusy)
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		for range 10 {
			h.advance(30 * time.Second)
			h.tick()
		}
		h.offer(s1, wake(state(2, "CLOSED")))
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1), "no second frame before the first is delivered")

		reply := h.prompt(s1, h.frame(0))
		Expect(reply.Context).To(ContainSubstring(header(2)), "the prompt hook carries what the frame did not")
		h.ack(s1, reply)
		h.stop(s1)

		Expect(h.onDisk(s1)).To(BeEmpty())
		h.offer(s1, wake(state(1, "OPEN")))
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(2), "no fault holds the next frame back")
		Expect(reply.Context).NotTo(BeEmpty())
		h.expectNoListedName(reply)
	})

	It("returns the facts of a turn that ended without a stop, and the next prompt hook carries them", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		h.prompt(s1, h.frame(0))
		h.tick()
		Expect(h.status(s1).InFlight).To(Equal(1), "idle seen once is not an ended turn")

		h.setStatus(s1, session.StatusBusy)
		h.advance(6 * time.Second)
		h.tick()
		Expect(h.status(s1).InFlight).To(Equal(1), "busy")
		h.setStatus(s1, session.StatusIdle)
		h.advance(6 * time.Second)
		h.tick()
		h.advance(6 * time.Second)
		h.tick()
		Expect(h.status(s1).InFlight).To(Equal(1), "idle for 6 s since busy, inside the confirmation period")
		h.advance(6 * time.Second)
		h.tick()

		Expect(h.status(s1).Waiting).To(Equal(1))
		Expect(h.status(s1).IncompleteTurns).To(Equal(1))
		Expect(h.status(s1).Faults).To(BeZero(), "an ended turn is not an undelivered frame")
		Expect(h.status(s1).InFlight).To(BeZero())
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1), "an ended turn holds the socket back")
		reply := h.prompt(s1, "carry on")
		Expect(reply.Context).To(ContainSubstring(header(1)))
		Expect(reply.Context).To(ContainSubstring("Closed by @alice"))
	})

	It("retries an undelivered frame once after the gap, then waits for a hook", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		h.advance(5 * time.Second)
		h.tick()
		Expect(h.status(s1).InFlight).To(Equal(1), "inside the idle deadline")
		h.advance(6 * time.Second)
		h.tick()
		Expect(h.status(s1).Waiting).To(Equal(1), "past the idle deadline")

		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1), "not before the gap")
		h.advance(time.Hour)
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(2), "one retry after the gap")
		Expect(token(h.frame(1))).NotTo(Equal(token(h.frame(0))))

		h.advance(11 * time.Second)
		h.tick()
		h.advance(3 * time.Hour)
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(2), "no third attempt without a hook")

		h.stop(s1)
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(3), "a hook from the session allows another")
	})

	It("runs the idle deadline only while the session is idle", func() {
		h.setStatus(s1, session.StatusBusy)
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		h.setStatus(s1, session.StatusIdle)
		h.advance(6 * time.Second)
		h.tick()
		h.setStatus(s1, session.StatusWaiting)
		h.advance(6 * time.Second)
		h.tick()
		h.setStatus(s1, session.StatusIdle)
		h.advance(6 * time.Second)
		h.tick()
		Expect(h.status(s1).InFlight).To(Equal(1), "idle 6 s, waiting, idle again")

		h.advance(11 * time.Second)
		h.tick()
		Expect(h.status(s1).Waiting).To(Equal(1))
	})

	It("returns an undelivered frame's facts once the session has left the listing", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		h.setLive()
		h.advance(11 * time.Second)
		h.tick()

		Expect(h.status(s1).Waiting).To(Equal(1))
	})

	DescribeTable("writes nothing and spends nothing for a session the listing does not confirm",
		func(live []session.Live) {
			h.setLive(live...)
			h.offer(s1, wake(state(1, "CLOSED")))

			h.flush()

			Expect(h.sender.SendCallCount()).To(BeZero())
			Expect(h.budget.CheckWakeCallCount()).To(BeZero())
			Expect(h.status(s1).Waiting).To(Equal(1))
		},
		Entry("another pid under the session's id", []session.Live{{PID: 999, SessionID: s1, Status: session.StatusIdle}}),
		Entry("the session's pid under another id", []session.Live{{PID: pid1, SessionID: "s9", Status: session.StatusIdle}}),
		Entry("an empty listing", []session.Live{}),
	)

	It("writes nothing and spends nothing when the listing fails", func() {
		h.lister.LiveStub = nil
		h.lister.LiveReturns(nil, errors.New("claude agents failed"))
		h.offer(s1, wake(state(1, "CLOSED")))

		h.flush()

		Expect(h.sender.SendCallCount()).To(BeZero())
		Expect(h.budget.CheckWakeCallCount()).To(BeZero())
	})

	It("logs a listing that fails, at a flush and at a tick, in a closed word that quotes none of its output", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1), "a frame is open, so a tick reads the listing")
		h.lister.LiveStub = nil
		h.lister.LiveReturns(nil, errors.Join(session.ErrListing, errors.New("status zqx-hostile-output unknown")))
		h.offer(s2, wake(state(2, "CLOSED")))

		h.flush()
		h.advance(time.Minute)
		h.tick()

		out := h.logs.String()
		Expect(out).To(ContainSubstring(`"msg":"reading the live listing failed; no frame written","reason":"not_parseable"`))
		Expect(out).To(ContainSubstring(`"msg":"reading the live listing failed","reason":"not_parseable"`))
		Expect(out).NotTo(ContainSubstring("zqx-hostile"))
	})

	It("writes nothing for a session that is not registered", func() {
		h.offer("s9", wake(state(1, "CLOSED")))

		h.flush()

		Expect(h.sender.SendCallCount()).To(BeZero())
		Expect(h.lister.LiveCallCount()).To(BeZero(), "no listing is read with no candidate")
	})

	It("writes nothing to a session known to be in bypass mode; its prompt hook carries the facts", func() {
		h.hook(s1, deliver.EventPrompt, func(e *deliver.HookEvent) { e.Mode = deliver.ModeBypass })
		h.offer(s1, wake(state(1, "CLOSED")))

		h.flush()

		Expect(h.sender.SendCallCount()).To(BeZero())
		Expect(h.budget.CheckWakeCallCount()).To(BeZero())
		reply := h.hook(s1, deliver.EventPrompt, func(e *deliver.HookEvent) { e.Mode = deliver.ModeBypass })
		Expect(reply.Context).To(ContainSubstring("Closed by @alice"))
		Expect(h.status(s1).Mode).To(Equal(deliver.ModeBypass))
	})

	It("takes the registration's bypass mode until a prompt hook reports one", func() {
		r := h.regs[s1]
		r.Mode = deliver.ModeBypass
		h.regs[s1] = r
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		Expect(h.sender.SendCallCount()).To(BeZero())

		h.hook(s1, deliver.EventPrompt, func(e *deliver.HookEvent) { e.Mode = "acceptEdits" })
		h.advance(10 * time.Second)
		h.tick()
		h.offer(s1, wake(state(2, "CLOSED")))
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1))
	})

	It("checks the budget last, once per thread with waiting wake facts, with its state change when it has one", func() {
		h.offer(s1, wake(comments(1, alice, 1)), wake(state(1, "CLOSED")), hold(comments(2, bob, 1)))

		h.flush()

		Expect(h.budget.CheckWakeCallCount()).To(Equal(1))
		sess, t, f, at := h.budget.CheckWakeArgsForCall(0)
		Expect(sess).To(Equal(s1))
		Expect(t).To(Equal(ref(1)))
		Expect(f).To(Equal(woken(state(1, "CLOSED"))))
		Expect(at).To(Equal(t0))
		Expect(h.frame(0)).To(ContainSubstring(header(2)), "hold facts ride along")
		Expect(h.budget.CommitWakeCallCount()).To(Equal(1))
		sess, wakes, at := h.budget.CommitWakeArgsForCall(0)
		Expect(sess).To(Equal(s1))
		Expect(wakes).To(Equal([]policy.ThreadWake{{Thread: ref(1), Fact: woken(state(1, "CLOSED"))}}))
		Expect(at).To(Equal(t0))
	})

	It("checks the budget with a held state change's oldest wake fact instead", func() {
		h.offer(s1, hold(state(1, "CLOSED")), wake(comments(1, alice, 1)))

		h.flush()

		Expect(h.budget.CheckWakeCallCount()).To(Equal(1))
		_, _, f, _ := h.budget.CheckWakeArgsForCall(0)
		Expect(f).To(Equal(woken(comments(1, alice, 1))))
		_, wakes, _ := h.budget.CommitWakeArgsForCall(0)
		Expect(wakes).To(Equal([]policy.ThreadWake{{Thread: ref(1), Fact: woken(comments(1, alice, 1))}}))
	})

	It("passes the binding's own thread to the budget", func() {
		spelled := ref(1)
		spelled.Repo = "Octo/Repo"
		h.offer(s1, wake(differ.Fact{Kind: differ.StateChanged, Thread: spelled, Actor: alice, Value: "CLOSED"}))

		h.flush()

		_, t, _, _ := h.budget.CheckWakeArgsForCall(0)
		Expect(t).To(Equal(ref(1)))
		_, wakes, _ := h.budget.CommitWakeArgsForCall(0)
		Expect(wakes[0].Thread).To(Equal(ref(1)))
	})

	It("forms two groups of the facts of two threads differing only in space", func() {
		toy := func(space string) forge.ThreadRef {
			return forge.ThreadRef{Host: "toy.test", Repo: "fleet/east/harbor", Space: space, Number: 5}
		}
		for _, space := range []string{"issue", "change"} {
			b := subscriberBinding(s1, 0)
			b.Thread, b.NodeID = toy(space), "N_"+space
			Expect(h.reg.Bind(b)).To(Succeed())
		}
		issue := differ.Fact{Kind: differ.StateChanged, Thread: toy("issue"), Actor: alice, Value: "CLOSED"}
		change := differ.Fact{Kind: differ.StateChanged, Thread: toy("change"), Actor: alice, Value: "MERGED"}
		h.offer(s1, wake(issue), wake(change))

		h.flush()

		Expect(h.budget.CheckWakeCallCount()).To(Equal(2), "one check per group")
		_, wakes, _ := h.budget.CommitWakeArgsForCall(0)
		Expect(wakes).To(Equal([]policy.ThreadWake{
			{Thread: toy("issue"), Fact: woken(issue)},
			{Thread: toy("change"), Fact: woken(change)},
		}))
	})

	It("commits one wake for a digest that wakes three threads", func() {
		Expect(h.reg.Bind(subscriberBinding(s1, 3))).To(Succeed())
		h.offer(s1, wake(state(1, "CLOSED")), wake(state(2, "CLOSED")), wake(state(3, "CLOSED")))

		h.flush()

		Expect(h.budget.CheckWakeCallCount()).To(Equal(3))
		Expect(h.budget.CommitWakeCallCount()).To(Equal(1))
		_, wakes, _ := h.budget.CommitWakeArgsForCall(0)
		Expect(wakes).To(HaveLen(3))
	})

	It("writes nothing and commits nothing when the budget refuses every thread", func() {
		h.budget.CheckWakeReturns(false)
		h.offer(s1, wake(state(1, "CLOSED")), wake(state(2, "MERGED")))

		h.flush()

		Expect(h.budget.CheckWakeCallCount()).To(Equal(2))
		Expect(h.budget.CommitWakeCallCount()).To(BeZero())
		Expect(h.sender.SendCallCount()).To(BeZero())
		Expect(h.status(s1).Waiting).To(Equal(2))
	})

	It("composes the allowed threads first and commits only them", func() {
		h.budget.CheckWakeStub = func(_ string, t forge.ThreadRef, _ differ.Fact, _ time.Time) bool {
			return t == ref(1)
		}
		h.offer(s1, hold(comments(1, bob, 1)), wake(comments(2, alice, 1)))
		h.offer(s1, wake(state(1, "CLOSED")))

		h.flush()

		text := h.frame(0)
		Expect(strings.Index(text, header(1))).To(BeNumerically("<", strings.Index(text, header(2))),
			"the allowed thread goes ahead of a refused one with an older wake fact")
		Expect(h.status(s1).InFlight).To(Equal(3), "the refused thread's facts ride along")
		_, wakes, _ := h.budget.CommitWakeArgsForCall(0)
		Expect(wakes).To(Equal([]policy.ThreadWake{{Thread: ref(1), Fact: woken(state(1, "CLOSED"))}}))
	})

	It("sends a later digest with only new facts once the first is delivered, and one stop completes both", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		h.prompt(s1, h.frame(0))

		h.offer(s1, wake(state(2, "MERGED")))
		h.flush()

		Expect(h.sender.SendCallCount()).To(Equal(2))
		Expect(h.frame(1)).To(ContainSubstring(header(2)))
		Expect(h.frame(1)).NotTo(ContainSubstring(header(1)))
		h.prompt(s1, h.frame(1))
		h.stop(s1)
		Expect(h.onDisk(s1)).To(BeEmpty())
	})

	It("changes nothing on a stop with no digest delivered", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.stop(s1)
		Expect(h.onDisk(s1)).To(Equal([]differ.Fact{woken(state(1, "CLOSED"))}), "nothing open")

		h.flush()
		h.stop(s1)
		Expect(h.onDisk(s1)).To(Equal([]differ.Fact{woken(state(1, "CLOSED"))}), "written, not delivered")
		Expect(h.status(s1).InFlight).To(Equal(1))
	})

	DescribeTable("changes nothing on a prompt that does not hold both of an open digest's tokens",
		func(prompt func(frame string) string) {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()

			h.prompt(s1, prompt(h.frame(0)))
			h.stop(s1)

			Expect(h.onDisk(s1)).To(Equal([]differ.Fact{woken(state(1, "CLOSED"))}))
			Expect(h.status(s1).Digests).To(HaveLen(1))
			Expect(h.status(s1).Digests[0].State).To(Equal(deliver.DigestWritten))
		},
		Entry("an unknown token", func(string) string {
			return "[claude-notify AAAAAAAAAAAAAAAAAAAAAAAAAA] x [end AAAAAAAAAAAAAAAAAAAAAAAAAA]"
		}),
		Entry("a frame cut off before its end", func(frame string) string {
			return frame[:strings.Index(frame, "[end ")]
		}),
	)

	It("leaves a thread out for size waiting", func() {
		big := hold(differ.Fact{
			Kind: differ.LabelsAdded, Thread: ref(2), Actor: alice,
			Names: []string{strings.Repeat("a", 50), strings.Repeat("b", 50), strings.Repeat("c", 50)},
		})
		alone := digest.Build([]digest.Entry{{Binding: subscriberBinding(s1, 2), Facts: []differ.Fact{big.Fact}, Trusted: true}},
			h.authors, strings.Repeat("A", 26), digest.Options{AsOf: t0})
		h.opts.MaxChars = len(alone.Text) + len("More activity is waiting for a later report.\n") + 10
		h.start()
		h.offer(s1, wake(state(1, "CLOSED")), big)

		h.flush()

		Expect(h.frame(0)).To(ContainSubstring(header(1)))
		Expect(h.frame(0)).NotTo(ContainSubstring(header(2)))
		h.prompt(s1, h.frame(0))
		h.stop(s1)
		Expect(h.onDisk(s1)).To(Equal([]differ.Fact{big.Fact}))
	})

	It("returns the facts with a fault when the write fails", func() {
		h.sender.SendReturns(errors.New("connection refused"))
		h.offer(s1, wake(state(1, "CLOSED")))

		h.flush()

		Expect(h.status(s1).Waiting).To(Equal(1))
		Expect(h.status(s1).Faults).To(Equal(1))
		Expect(h.budget.CommitWakeCallCount()).To(BeZero(), "a failed write costs nothing")
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1))
		h.advance(time.Hour)
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(2))
	})

	It("offers the same facts again from a new deliverer over the same store", func() {
		h.offer(s1, wake(state(1, "CLOSED")), hold(comments(1, bob, 2)))
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1))

		h.reg = h.openStore()
		h.start()
		h.flush()

		Expect(h.sender.SendCallCount()).To(Equal(2))
		Expect(h.frame(1)).To(ContainSubstring("Closed by @alice"))
		Expect(h.frame(1)).To(ContainSubstring("2 new comments from another account"))
	})

	It("uses a new unpredictable token for every digest", func() {
		var tokens []string
		for i := range 3 {
			h.offer(s1, wake(state(1, []string{"CLOSED", "OPEN", "MERGED"}[i])))
			h.flush()
			tokens = append(tokens, token(h.frame(i)))
			h.prompt(s1, h.frame(i))
			h.stop(s1)
		}
		h.offer(s1, hold(comments(1, bob, 1)))
		tokens = append(tokens, token(h.prompt(s1, "hi").Context))

		for _, tok := range tokens {
			Expect(tok).To(MatchRegexp(`^[A-Z2-7]{26}$`))
		}
		Expect(tokens).To(HaveLen(4))
		Expect(map[string]bool{tokens[0]: true, tokens[1]: true, tokens[2]: true, tokens[3]: true}).To(HaveLen(4))
	})

	It("moves a cleared session's facts to its new id", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		Expect(h.reg.MoveSession(s1, s2)).To(Succeed())

		h.d.Moved(s1, s2)
		h.flush()

		Expect(h.sender.SendCallCount()).To(Equal(1))
		_, reg, _, _ := h.sender.SendArgsForCall(0)
		Expect(reg.ID).To(Equal(s2))
		Expect(h.status(s1).Waiting).To(BeZero())
	})

	It("answers a hook while a listing call is blocked", func() {
		release := make(chan struct{})
		h.lister.LiveStub = func(ctx context.Context) ([]session.Live, error) {
			<-release
			return nil, ctx.Err()
		}
		h.offer(s1, wake(state(1, "CLOSED")))
		flushed := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(flushed)
			h.flush()
		}()
		Eventually(h.lister.LiveCallCount).WithTimeout(wait).WithPolling(period).Should(Equal(1))

		replied := make(chan deliver.HookReply, 1)
		go func() {
			defer GinkgoRecover()
			replied <- h.prompt(s1, "hello")
		}()

		var reply deliver.HookReply
		Eventually(replied).WithTimeout(wait).WithPolling(period).Should(Receive(&reply))
		Expect(reply.Context).To(ContainSubstring("Closed by @alice"))
		close(release)
		Eventually(flushed).WithTimeout(wait).WithPolling(period).Should(BeClosed())
		Expect(h.sender.SendCallCount()).To(BeZero())
	})

	Describe("a turn that ends without a stop", func() {
		// endTurn lets the session sit idle past the confirmation period.
		endTurn := func() {
			for range 3 {
				h.advance(6 * time.Second)
				h.tick()
			}
		}

		It("allows one more frame after the gap and none after a second, until a stop", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			h.prompt(s1, h.frame(0))
			endTurn()
			Expect(h.status(s1).IncompleteTurns).To(Equal(1))

			h.flush()
			Expect(h.sender.SendCallCount()).To(Equal(1), "not before the gap")
			h.advance(time.Hour)
			h.flush()
			Expect(h.sender.SendCallCount()).To(Equal(2), "one more after the gap")
			h.prompt(s1, h.frame(1))
			endTurn()

			reply := h.prompt(s1, "a person types")
			h.ack(s1, reply)
			endTurn()
			h.advance(5 * time.Hour)
			h.flush()
			Expect(h.sender.SendCallCount()).To(Equal(2), "three ended turns, no stop")
			Expect(h.status(s1).IncompleteTurns).To(Equal(2))

			h.stop(s1)
			h.flush()
			Expect(h.sender.SendCallCount()).To(Equal(3), "a stop clears the count")
		})

		It("completes normally when the stop arrives inside the confirmation period", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			h.prompt(s1, h.frame(0))
			h.advance(6 * time.Second)
			h.tick()
			Expect(h.status(s1).InFlight).To(Equal(1), "idle seen")

			h.stop(s1)
			h.advance(time.Minute)
			h.tick()
			h.flush()

			Expect(h.onDisk(s1)).To(BeEmpty())
			Expect(h.sender.SendCallCount()).To(Equal(1), "nothing is told again")
			Expect(h.prompt(s1, "next").Context).To(BeEmpty())
			Expect(h.status(s1).IncompleteTurns).To(BeZero())
		})

		It("returns all of the session's delivered digests together, newest value kept", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			h.setStatus(s1, session.StatusBusy)
			h.prompt(s1, h.frame(0))
			h.offer(s1, wake(state(1, "OPEN")))
			h.flush()
			h.prompt(s1, h.frame(1))
			Expect(h.status(s1).Digests).To(HaveLen(2))

			h.setStatus(s1, session.StatusIdle)
			endTurn()

			Expect(h.status(s1).Digests).To(BeEmpty())
			Expect(h.reg.Pending(s1)).To(Equal([]differ.Fact{woken(state(1, "OPEN"))}))
		})
	})

	It("folds the queue it loads, newest value kept in the earliest place", func() {
		Expect(h.reg.SetPending(s1, []differ.Fact{
			woken(state(1, "CLOSED")), comments(2, bob, 1), state(1, "OPEN"),
		})).To(Succeed())

		h.start()

		Expect(h.status(s1).Waiting).To(Equal(2))
		h.flush()
		Expect(h.frame(0)).To(ContainSubstring("Reopened by @alice"))
		Expect(h.frame(0)).NotTo(ContainSubstring("Closed by"))
	})

	It("says the data was read before the daemon started until the first sweep", func() {
		h.advance(time.Hour)
		h.offer(s1, wake(state(1, "CLOSED")))

		h.flush()

		Expect(h.frame(0)).To(ContainSubstring("data read before the daemon last started; no sweep has completed since."))
		Expect(h.frame(0)).NotTo(ContainSubstring("data as of"))
	})

	It("states the time of the last sweep as the data's time, which Offer does not move", func() {
		h.d.Swept("github.com", t0.Add(-5*time.Minute))
		h.advance(time.Hour)
		h.offer(s1, wake(state(1, "CLOSED")))

		h.flush()

		Expect(h.frame(0)).To(ContainSubstring("data as of 2026-12-09 11:55 UTC."))
	})

	Describe("the data's time across hosts", func() {
		BeforeEach(func() {
			b := subscriberBinding(s1, 0)
			b.Thread, b.NodeID = toyThread(), "N_toy"
			Expect(h.reg.Bind(b)).To(Succeed())
		})

		DescribeTable("states, for the hosts of a digest's threads, the oldest sweep time since the start",
			func(swept map[string]time.Time, threads []forge.ThreadRef, want string) {
				for host, at := range swept {
					h.d.Swept(host, at)
				}
				h.advance(time.Hour)
				var decided []policy.Decision
				for _, t := range threads {
					decided = append(decided, wake(differ.Fact{Kind: differ.StateChanged, Thread: t, Actor: alice, Value: "CLOSED"}))
				}
				h.offer(s1, decided...)

				h.flush()

				Expect(h.frame(0)).To(ContainSubstring(want))
			},
			Entry("the older of two hosts' times",
				map[string]time.Time{"github.com": t0.Add(-5 * time.Minute), "toy.test": t0.Add(-10 * time.Minute)},
				[]forge.ThreadRef{ref(1), toyThread()}, "data as of 2026-12-09 11:50 UTC."),
			Entry("the swept host's time beside a host never swept",
				map[string]time.Time{"github.com": t0.Add(-5 * time.Minute)},
				[]forge.ThreadRef{ref(1), toyThread()}, "data as of 2026-12-09 11:55 UTC."),
			Entry("the before-start line when none of its hosts was swept",
				map[string]time.Time{"other.test": t0.Add(-5 * time.Minute)},
				[]forge.ThreadRef{ref(1), toyThread()}, "data read before the daemon last started; no sweep has completed since."),
			Entry("the one host's time, with a host its threads are not on swept earlier",
				map[string]time.Time{"github.com": t0.Add(-5 * time.Minute), "toy.test": t0.Add(-10 * time.Minute)},
				[]forge.ThreadRef{ref(1)}, "data as of 2026-12-09 11:55 UTC."),
		)

		It("gives the time of a host's last sweep on one host, as before hosts", func() {
			h.d.Swept("github.com", t0.Add(-10*time.Minute))
			h.d.Swept("GitHub.com", t0.Add(-5*time.Minute))
			h.advance(time.Hour)
			h.offer(s1, wake(state(1, "CLOSED")))

			h.flush()

			Expect(h.frame(0)).To(ContainSubstring("data as of 2026-12-09 11:55 UTC."))
		})
	})

	It("reports status with snake-case JSON names", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()

		raw, err := json.Marshal(h.status(s1))

		Expect(err).NotTo(HaveOccurred())
		var got map[string]any
		Expect(json.Unmarshal(raw, &got)).To(Succeed())
		Expect(got).To(HaveKeyWithValue("session", s1))
		Expect(got).To(HaveKeyWithValue("waiting_wake", BeNumerically("==", 0)))
		Expect(got).To(HaveKeyWithValue("in_flight", BeNumerically("==", 1)))
		Expect(got).To(HaveKey("incomplete_turns"))
		Expect(got["digests"]).To(ConsistOf(HaveKeyWithValue("state", "written")))
	})

	It("holds a newer value back from a hook reply while an undelivered frame carries the older one", func() {
		h.setStatus(s1, session.StatusBusy)
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		h.offer(s1, wake(state(1, "OPEN")), hold(comments(2, bob, 1)))

		early := h.prompt(s1, "a person types")

		Expect(early.Context).To(ContainSubstring(header(2)), "other facts still go")
		Expect(early.Context).NotTo(ContainSubstring("Reopened"))
		h.ack(s1, early)
		later := h.prompt(s1, h.frame(0))
		Expect(later.Context).To(ContainSubstring("Reopened by @alice"))
	})

	It("renders one thread spelled two ways as one entry and carries only what it rendered", func() {
		spelled := ref(1)
		spelled.Repo = "Octo/Repo"
		big := differ.Fact{
			Kind: differ.LabelsAdded, Thread: ref(9), Actor: alice,
			Names: []string{strings.Repeat("a", 50), strings.Repeat("b", 50), strings.Repeat("c", 50)},
		}
		Expect(h.reg.Bind(subscriberBinding(s1, 9))).To(Succeed())
		alone := digest.Build([]digest.Entry{{Binding: subscriberBinding(s1, 9), Facts: []differ.Fact{big}, Trusted: true}},
			h.authors, strings.Repeat("A", 26), digest.Options{AsOf: t0})
		h.opts.MaxChars = len(alone.Text) + len("More activity is waiting for a later report.\n") + 10
		h.start()
		h.offer(s1, wake(state(1, "CLOSED")), hold(differ.Fact{Kind: differ.ItemsAdded, Thread: spelled, Actor: bob, Count: 1, ItemKind: forge.Comment}))
		h.offer(s1, hold(big))

		h.flush()

		text := h.frame(0)
		Expect(strings.Count(text, header(1))).To(Equal(1))
		Expect(text).To(ContainSubstring("1 new comment from another account"))
		Expect(text).NotTo(ContainSubstring(header(9)))
		h.prompt(s1, text)
		h.stop(s1)
		Expect(h.onDisk(s1)).To(Equal([]differ.Fact{big}), "the entry left out for size still waits")
	})

	It("states a waiting level from the binding's current record, and carries the queued fact", func() {
		queuedLevel := differ.Fact{
			Kind: differ.LevelStated, Thread: ref(1), Value: "OPEN", Draft: true,
			HeadOID: head1, CI: differ.CIStatePending,
		}
		h.offer(s1, hold(queuedLevel))
		Expect(h.reg.SetDelivered(s1, ref(1), differ.Delivered{
			State: "OPEN", Draft: true, HeadOID: head1, FailingChecks: []string{"ext/ci"},
			HeadChecks: []string{"ext/ci"},
		})).To(Succeed())
		h.offer(s1, wake(ciFailing(1, head1, "ext/ci")))

		h.flush()

		text := h.frame(0)
		Expect(text).To(ContainSubstring(`Current level: OPEN, draft. Review decision: none. CI on head 1111111: FAILED. Failing so far: "ext/ci".`))
		Expect(text).NotTo(ContainSubstring("PENDING"))
		h.prompt(s1, text)
		h.stop(s1)
		Expect(h.onDisk(s1)).To(BeEmpty(), "the queued level statement left with the digest")
	})

	Describe("a thread's waiting facts after its binding changed", func() {
		BeforeEach(func() {
			h.offer(s1, wake(comments(1, alice, 1)), wake(state(2, "CLOSED")))
		})

		It("wake no session once the thread is muted, and are still told", func() {
			Expect(h.d.Hold(context.Background(), s1, ref(2))).To(Succeed())
			Expect(h.d.Hold(context.Background(), s1, ref(1))).To(Succeed())

			h.flush()
			Expect(h.sender.SendCallCount()).To(BeZero())
			Expect(h.onDisk(s1)).To(Equal([]differ.Fact{comments(1, alice, 1), state(2, "CLOSED")}))
			reply := h.prompt(s1, "hello")
			Expect(reply.Context).To(ContainSubstring("Closed by @alice"))
		})

		It("are dropped when the session leaves the thread, and the thread is not rendered", func() {
			Expect(h.reg.Unbind(s1, ref(2))).To(Succeed())
			Expect(h.d.Drop(context.Background(), s1, ref(2))).To(Succeed())

			h.flush()

			text := h.frame(0)
			Expect(text).To(ContainSubstring(header(1)))
			Expect(text).NotTo(ContainSubstring(header(2)))
			Expect(h.onDisk(s1)).To(Equal([]differ.Fact{woken(comments(1, alice, 1))}))
		})

		It("in flight are left to complete", func() {
			h.flush()
			text := h.frame(0)
			Expect(h.reg.Unbind(s1, ref(2))).To(Succeed())

			Expect(h.d.Drop(context.Background(), s1, ref(2))).To(Succeed())

			Expect(h.status(s1).InFlight).To(Equal(2))
			h.prompt(s1, text)
			h.stop(s1)
			Expect(h.onDisk(s1)).To(BeEmpty())
		})

		It("are never rendered without a binding, even if one is left in the queue", func() {
			Expect(h.reg.Unbind(s1, ref(2))).To(Succeed())

			h.flush()

			Expect(h.frame(0)).NotTo(ContainSubstring(header(2)))
			Expect(h.frame(0)).NotTo(ContainSubstring("did not open"))
		})
	})

	It("states a waiting level as queued when the thread has no record", func() {
		h.offer(s1, hold(differ.Fact{
			Kind: differ.LevelStated, Thread: ref(1), Value: "OPEN",
			HeadOID: head1, CI: differ.CIStateNoChecks,
		}), wake(state(2, "CLOSED")))

		h.flush()

		Expect(h.frame(0)).To(ContainSubstring("CI on head 1111111: no checks have reported on this head."))
	})
})
