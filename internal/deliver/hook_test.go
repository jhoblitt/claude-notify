package deliver_test

import (
	"context"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("hook digests", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.start()
	})

	Describe("the prompt hook", func() {
		It("returns nothing when nothing is waiting", func() {
			Expect(h.prompt(s1, "hello")).To(Equal(deliver.HookReply{}))
		})

		It("returns the waiting facts that are not in flight", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			h.offer(s1, hold(comments(2, bob, 1)))

			reply := h.prompt(s1, "hello")

			Expect(reply.Context).To(ContainSubstring(header(2)))
			Expect(reply.Context).NotTo(ContainSubstring(header(1)))
			Expect(reply.Token).NotTo(BeEmpty())
			Expect(reply.Token).NotTo(Equal(token(reply.Context)), "the acknowledgement token is not the printed one")
		})

		It("takes the delivery and returns the rest from one prompt", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			h.offer(s1, hold(comments(2, bob, 1)))

			reply := h.prompt(s1, h.frame(0))

			Expect(reply.Context).To(ContainSubstring(header(2)))
			Expect(h.status(s1).Digests[0].State).To(Equal(deliver.DigestDelivered))
		})

		It("puts acknowledged facts in flight until the stop completes them", func() {
			h.setStatus(s1, session.StatusBusy)
			h.offer(s1, hold(comments(1, bob, 1)))
			reply := h.prompt(s1, "hello")
			h.ack(s1, reply)

			Expect(h.prompt(s1, "again").Context).To(BeEmpty(), "in flight")
			h.advance(10 * time.Second)
			h.tick()
			Expect(h.status(s1).InFlight).To(Equal(1), "past the acknowledgement deadline")

			h.stop(s1)
			Expect(h.onDisk(s1)).To(BeEmpty())
		})

		It("returns unacknowledged facts to waiting after the deadline", func() {
			h.offer(s1, hold(comments(1, bob, 1)))
			h.prompt(s1, "hello")
			Expect(h.prompt(s1, "again").Context).To(BeEmpty(), "offered, inside the deadline")

			h.advance(6 * time.Second)
			h.tick()
			h.stop(s1)

			Expect(h.onDisk(s1)).To(HaveLen(1), "the stop completes nothing")
			Expect(h.prompt(s1, "third").Context).To(ContainSubstring("1 new comment from another account"))
		})

		It("states a waiting level from the binding's current record", func() {
			h.offer(s1, hold(differ.Fact{
				Kind: differ.LevelStated, Thread: ref(1), Value: "OPEN", HeadOID: head1, CI: differ.CIStatePending,
			}))
			Expect(h.reg.SetDelivered(s1, ref(1), differ.Delivered{
				State: "OPEN", HeadOID: head1, FailingChecks: []string{"ext/ci"}, HeadChecks: []string{"ext/ci"},
			})).To(Succeed())

			reply := h.prompt(s1, "hello")

			Expect(reply.Context).To(ContainSubstring(`Current level: OPEN. Review decision: none. CI on head 1111111: FAILED. Failing so far: "ext/ci".`))
			Expect(reply.Context).NotTo(ContainSubstring("PENDING"))
		})

		It("ignores an acknowledgement with an unknown token", func() {
			h.offer(s1, hold(comments(1, bob, 1)))
			h.prompt(s1, "hello")
			h.ack(s1, deliver.HookReply{Token: "not-a-reply"})

			h.advance(6 * time.Second)
			h.tick()

			Expect(h.status(s1).Waiting).To(Equal(1))
		})

		It("ignores an acknowledgement from another session", func() {
			h.offer(s1, hold(comments(1, bob, 1)))
			reply := h.prompt(s1, "hello")
			h.ack(s2, reply)

			h.advance(6 * time.Second)
			h.tick()

			Expect(h.status(s1).Waiting).To(Equal(1))
		})

		It("counts a turn that ended without a stop with only a hook reply in it, and holds the socket back", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.ack(s1, h.prompt(s1, "hello"))

			for range 3 {
				h.advance(6 * time.Second)
				h.tick()
			}

			Expect(h.status(s1).Waiting).To(Equal(1))
			Expect(h.status(s1).IncompleteTurns).To(Equal(1))
			h.flush()
			Expect(h.sender.SendCallCount()).To(BeZero(), "not before the long gap")
			h.advance(time.Hour)
			h.flush()
			Expect(h.sender.SendCallCount()).To(Equal(1))
		})

		It("counts a turn that ended without a stop while its reply was never acknowledged", func() {
			h.offer(s1, hold(comments(1, bob, 1)))
			h.prompt(s1, "hello")

			for range 3 {
				h.advance(6 * time.Second)
				h.tick()
			}

			Expect(h.status(s1).IncompleteTurns).To(Equal(1))
		})

		It("counts nothing for a turn that had none of our digests", func() {
			h.prompt(s1, "hello")

			for range 3 {
				h.advance(6 * time.Second)
				h.tick()
			}

			Expect(h.status(s1).IncompleteTurns).To(BeZero())
			Expect(h.lister.LiveCallCount()).To(BeZero(), "nothing to watch")
		})

		It("closes unacknowledged offers at a stop, so a late acknowledgement finds nothing", func() {
			h.offer(s1, hold(comments(1, bob, 1)))
			reply := h.prompt(s1, "hello")

			h.stop(s1)
			Expect(h.status(s1).Waiting).To(Equal(1))
			h.ack(s1, reply)

			Expect(h.status(s1).Waiting).To(Equal(1))
			Expect(h.status(s1).InFlight).To(BeZero())
		})
	})

	Describe("the session-start hook", func() {
		BeforeEach(func() {
			Expect(h.reg.SetDelivered(s1, ref(1), differ.Delivered{
				State: "OPEN", HeadOID: head1, FailingChecks: []string{"unit"},
			})).To(Succeed())
			Expect(h.reg.SetDelivered(s1, ref(2), differ.Delivered{State: "MERGED"})).To(Succeed())
		})

		It("states every bound thread's level with the waiting facts, and clears what was in flight", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			h.offer(s1, hold(comments(2, bob, 1)))

			reply := h.hook(s1, deliver.EventSessionStart, func(e *deliver.HookEvent) { e.Source = session.SourceResume })

			Expect(reply.Context).To(ContainSubstring("Current level: OPEN."))
			Expect(reply.Context).To(ContainSubstring("CI on head 1111111: FAILED."))
			Expect(reply.Context).To(ContainSubstring("Current level: MERGED."))
			Expect(reply.Context).To(ContainSubstring("Closed by @alice"))
			Expect(reply.Context).To(ContainSubstring("1 new comment from another account"))
			h.ack(s1, reply)
			h.stop(s1)
			Expect(h.onDisk(s1)).To(BeEmpty())
		})

		It("states a waiting level from the binding's current record", func() {
			h.offer(s1, hold(differ.Fact{
				Kind: differ.LevelStated, Thread: ref(1), Value: "OPEN", HeadOID: head1, CI: differ.CIStatePending,
			}))

			reply := h.hook(s1, deliver.EventSessionStart)

			Expect(reply.Context).To(ContainSubstring("Current level: OPEN. Review decision: none. CI on head 1111111: FAILED."))
			Expect(reply.Context).NotTo(ContainSubstring("PENDING"))
			Expect(strings.Count(reply.Context, "Current level: OPEN.")).To(Equal(1))
		})

		It("states the levels even with nothing waiting, and none for a thread never read", func() {
			Expect(h.reg.Bind(subscriberBinding(s1, 3))).To(Succeed())

			reply := h.hook(s1, deliver.EventSessionStart)

			Expect(reply.Context).To(ContainSubstring(header(1)))
			Expect(reply.Context).To(ContainSubstring(header(2)))
			Expect(reply.Context).NotTo(ContainSubstring(header(3)))
		})

		It("returns what was in flight without a fault", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()

			h.hook(s1, deliver.EventSessionStart)
			h.advance(6 * time.Second)
			h.tick()
			h.flush()

			Expect(h.status(s1).Faults).To(BeZero())
			Expect(h.sender.SendCallCount()).To(Equal(2), "the unacknowledged start digest's wake fact goes to the socket at once")
		})

		It("marks a reply superseded when a returned frame arrives late", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			h.ack(s1, h.hook(s1, deliver.EventSessionStart))
			h.offer(s1, hold(comments(2, bob, 1)))

			reply := h.prompt(s1, h.frame(0))

			Expect(reply.Context).To(ContainSubstring("This report replaces an older one that arrived in the same message."))
			Expect(reply.Context).To(ContainSubstring("1 new comment from another account"))
			Expect(h.status(s1).Digests).To(HaveLen(2))
			Expect(h.status(s1).Digests[0].State).To(Equal(deliver.DigestAcknowledged))
		})

		It("returns nothing for a returned frame that arrives late when nothing else waits", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			h.ack(s1, h.hook(s1, deliver.EventSessionStart))

			Expect(h.prompt(s1, h.frame(0))).To(Equal(deliver.HookReply{}))
		})

		It("sends its wake facts to the socket after the grace period when no turn began", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.ack(s1, h.hook(s1, deliver.EventSessionStart))
			h.flush()
			h.advance(time.Minute)
			h.tick()
			h.flush()
			Expect(h.sender.SendCallCount()).To(BeZero(), "inside the grace period")

			h.advance(61 * time.Second)
			h.tick()
			h.flush()

			Expect(h.sender.SendCallCount()).To(Equal(1))
			Expect(h.frame(0)).To(ContainSubstring("Closed by @alice"))
		})

		It("keeps its facts in flight past the grace period once a turn began", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			h.ack(s1, h.hook(s1, deliver.EventSessionStart))
			h.setStatus(s1, session.StatusBusy)
			h.prompt(s1, "hello")

			h.advance(3 * time.Minute)
			h.tick()
			h.flush()

			Expect(h.sender.SendCallCount()).To(BeZero())
			h.stop(s1)
			Expect(h.onDisk(s1)).To(BeEmpty())
		})

		It("states a thread's level once when a level statement is already waiting", func() {
			h.offer(s1, hold(differ.Fact{Kind: differ.LevelStated, Thread: ref(1), Value: "OPEN", HeadOID: head1}))

			reply := h.hook(s1, deliver.EventSessionStart)

			Expect(strings.Count(reply.Context, "Current level:")).To(Equal(2), "one for each bound thread")
		})

		It("counts a prompt that arrives before its acknowledgement as the turn that read it", func() {
			h.offer(s1, wake(state(1, "CLOSED")))
			start := h.hook(s1, deliver.EventSessionStart)
			h.setStatus(s1, session.StatusBusy)
			h.prompt(s1, "hello")
			h.ack(s1, start)

			h.advance(3 * time.Minute)
			h.tick()
			h.flush()

			Expect(h.sender.SendCallCount()).To(BeZero())
			Expect(h.status(s1).InFlight).To(Equal(1))
		})

		It("keeps hold facts in flight past the grace period", func() {
			h.offer(s1, hold(comments(1, bob, 1)))
			h.ack(s1, h.hook(s1, deliver.EventSessionStart))

			h.advance(3 * time.Minute)
			h.tick()

			Expect(h.status(s1).InFlight).To(Equal(1))
		})
	})
})

var _ = Describe("facts of a thread the session is no longer bound to", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.start()
	})

	bindingChanged := func(n int) differ.Fact {
		return differ.Fact{Kind: differ.BindingChanged, Thread: ref(n)}
	}

	It("tells a binding change once, in a block of its own, after the thread was assigned away", func() {
		h.offer(s1, hold(comments(2, bob, 1)))
		Expect(h.reg.Rebind(ref(2), s1, s2)).To(Succeed())
		Expect(h.d.Drop(context.Background(), s1, ref(2))).To(Succeed())
		h.offer(s1, wake(bindingChanged(2)))

		first := h.prompt(s1, "hello")

		Expect(first.Context).To(ContainSubstring("\n\nocto/repo#2 (this session is no longer bound to it)\n\nFull state"))
		Expect(strings.Count(first.Context, "octo/repo")).To(Equal(1))
		Expect(first.Context).NotTo(ContainSubstring("\n- "))
		Expect(first.Token).NotTo(BeEmpty())
		h.ack(s1, first)
		Expect(h.prompt(s1, "again")).To(Equal(deliver.HookReply{}))
		h.stop(s1)
		Expect(h.onDisk(s1)).To(BeEmpty())
	})

	It("discards a fact given back by an undelivered frame after the session left its thread", func() {
		h.offer(s1, wake(state(2, "CLOSED")))
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1))
		Expect(h.reg.Unbind(s1, ref(2))).To(Succeed())
		Expect(h.d.Drop(context.Background(), s1, ref(2))).To(Succeed())

		h.tick()
		h.advance(11 * time.Second)
		h.tick()

		Expect(h.status(s1).Faults).To(Equal(1), "the frame was given back")
		Expect(h.status(s1).Waiting).To(BeZero())
		Expect(h.onDisk(s1)).To(BeEmpty())
		Expect(h.prompt(s1, "hello")).To(Equal(deliver.HookReply{}))
	})

	It("sends nothing to a session whose only waiting fact is of such a thread", func() {
		h.offer(s1, wake(comments(2, alice, 1)))
		Expect(h.reg.Unbind(s1, ref(2))).To(Succeed())

		h.flush()

		Expect(h.sender.SendCallCount()).To(BeZero())
		Expect(h.prompt(s1, "hello")).To(Equal(deliver.HookReply{}))
		Expect(h.hook(s1, deliver.EventSessionStart)).To(Equal(deliver.HookReply{}))
		Expect(h.onDisk(s1)).To(BeEmpty())
	})

	It("discards such facts when the queue is loaded, keeping a binding change", func() {
		Expect(h.reg.SetPending(s1, []differ.Fact{comments(1, bob, 1), comments(3, bob, 2), bindingChanged(4)})).To(Succeed())

		h.start()

		Expect(h.onDisk(s1)).To(Equal([]differ.Fact{comments(1, bob, 1), bindingChanged(4)}))
		reply := h.prompt(s1, "hello")
		Expect(reply.Context).To(ContainSubstring("octo/repo#4 (this session is no longer bound to it)\n"))
		Expect(reply.Context).NotTo(ContainSubstring("octo/repo#3"))
	})

	It("takes the wake mark off a fact given back for a thread muted while it was in flight", func() {
		h.offer(s1, wake(state(2, "CLOSED")))
		h.flush()
		muted := subscriberBinding(s1, 2)
		muted.Muted = true
		Expect(h.reg.Bind(muted)).To(Succeed())
		Expect(h.d.Hold(context.Background(), s1, ref(2))).To(Succeed())

		h.tick()
		h.advance(11 * time.Second)
		h.tick()

		Expect(h.status(s1).Waiting).To(Equal(1))
		Expect(h.status(s1).WaitingWake).To(BeZero())
		Expect(h.onDisk(s1)).To(Equal([]differ.Fact{state(2, "CLOSED")}))
		h.advance(2 * time.Hour)
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1), "no second frame")
	})
})
