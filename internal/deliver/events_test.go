package deliver_test

import (
	"context"
	"errors"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// emitted returns the events of kind the deliverer emitted, oldest first,
// each with only the fields the deliverer sets.
func (h *harness) emitted(kind monitor.Kind) []monitor.Event {
	GinkgoHelper()
	m, kept, err := h.events.Attach(monitor.Keep, func(e *monitor.Event) bool { return e.Kind == kind })
	Expect(err).NotTo(HaveOccurred())
	m.Close()
	for i := range kept {
		kept[i].At = time.Time{}
	}
	return kept
}

var _ = Describe("what the deliverer tells a monitor", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.start()
	})

	It("tells of a frame written and of the digest completed", func() {
		h.offer(s1, wake(state(1, "CLOSED")), hold(comments(2, bob, 1)))
		h.flush()
		h.prompt(s1, h.frame(0))
		h.stop(s1)

		Expect(h.emitted(monitor.Sent)).To(Equal([]monitor.Event{
			{Kind: monitor.Sent, Session: s1, Count: 2, Via: "socket"},
		}))
		Expect(h.emitted(monitor.Done)).To(Equal([]monitor.Event{{Kind: monitor.Done, Session: s1, Count: 1}}))
		Expect(h.emitted(monitor.Waiting)).To(BeEmpty())
	})

	It("tells of a digest given to a prompt hook and to a session-start hook", func() {
		h.offer(s1, hold(comments(2, bob, 1)))
		h.prompt(s1, "go on")
		Expect(h.reg.Bind(subscriberBinding(s2, 3))).To(Succeed())
		h.offer(s2, hold(state(3, "OPEN")))
		h.hook(s2, deliver.EventSessionStart)

		Expect(h.emitted(monitor.Sent)).To(Equal([]monitor.Event{
			{Kind: monitor.Sent, Session: s1, Count: 1, Via: "prompt hook"},
			{Kind: monitor.Sent, Session: s2, Count: 1, Via: "session-start hook"},
		}))
	})

	DescribeTable("tells why waiting wake facts went to no socket",
		func(arrange func(*harness), want monitor.Event) {
			arrange(h)
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			Expect(h.emitted(monitor.Waiting)).To(ContainElement(want))
		},
		Entry("a session not registered", func(h *harness) {
			h.mu.Lock()
			delete(h.regs, s1)
			h.mu.Unlock()
		}, monitor.Event{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteNotRegistered}),
		Entry("a session in bypass mode", func(h *harness) {
			h.hook(s1, deliver.EventPrompt, func(e *deliver.HookEvent) { e.Mode = deliver.ModeBypass })
		}, monitor.Event{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteBypass}),
		Entry("a frame in flight", func(h *harness) {
			h.offer(s1, wake(state(2, "CLOSED")))
			h.flush()
		}, monitor.Event{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteInFlight}),
		Entry("a session not in the live listing", func(h *harness) {
			h.setLive()
		}, monitor.Event{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteNotListed}),
		Entry("a live listing that could not be read", func(h *harness) {
			h.lister.LiveStub = nil
			h.lister.LiveReturns(nil, errors.New("no claude"))
		}, monitor.Event{Kind: monitor.Waiting, Note: monitor.NoteNoListing, Count: 1}),
		Entry("the wake budget", func(h *harness) {
			h.budget.CheckWakeReturns(false)
		}, monitor.Event{Kind: monitor.Waiting, Session: s1, Thread: ref(1), Note: monitor.NoteBudget}),
		Entry("a frame that could not be written", func(h *harness) {
			h.sender.SendReturns(errors.New("gone"))
		}, monitor.Event{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteWriteFailed}),
	)

	It("tells of an undelivered frame's retry, and of no frame until a hook", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		h.tick()
		h.advance(11 * time.Second)
		h.tick()
		h.flush()
		Expect(h.emitted(monitor.Waiting)).To(Equal([]monitor.Event{
			{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteUndelivered, Until: t0.Add(11*time.Second + time.Hour)},
		}))

		h.advance(time.Hour)
		h.flush()
		h.tick()
		h.advance(11 * time.Second)
		h.tick()
		h.flush()
		Expect(h.emitted(monitor.Waiting)).To(ContainElement(
			monitor.Event{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteUndelivered}))
	})

	It("tells of a turn that ended without a stop", func() {
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		h.prompt(s1, h.frame(0))
		for range 4 {
			h.advance(6 * time.Second)
			h.tick()
		}
		Expect(h.status(s1).IncompleteTurns).To(Equal(1))

		h.flush()

		Expect(h.emitted(monitor.Waiting)).To(ContainElement(HaveField("Note", monitor.NoteIncompleteTurn)))
	})

	It("tells nothing of a session whose waiting facts are all held", func() {
		h.setStatus(s1, session.StatusBusy)
		h.offer(s1, hold(state(1, "CLOSED")))
		h.d.Flush(context.Background())
		Expect(h.emitted(monitor.Waiting)).To(BeEmpty())
	})

	Describe("a reason that lasts", func() {
		// deliverAll completes every frame written to s1 so far.
		deliverAll := func() {
			for i := range h.sender.SendCallCount() {
				h.prompt(s1, h.frame(i))
			}
			h.stop(s1)
		}
		unregister := func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			delete(h.regs, s1)
		}

		It("is told once while it lasts, again when it changes, and again when it returns after ending", func() {
			registration, listing := h.regs[s1], slices.Clone(h.live)
			unregister()
			h.offer(s1, wake(state(1, "CLOSED")))
			for range 5 {
				h.flush()
			}
			h.mu.Lock()
			h.regs[s1] = registration
			h.mu.Unlock()
			h.setLive()
			for range 3 {
				h.flush()
			}
			h.setLive(listing...)
			h.flush()
			Expect(h.sender.SendCallCount()).To(Equal(1), "the state ended: the frame went")
			deliverAll()
			unregister()
			h.offer(s1, wake(state(1, "OPEN")))
			h.flush()
			h.flush()

			Expect(h.emitted(monitor.Waiting)).To(Equal([]monitor.Event{
				{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteNotRegistered},
				{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteNotListed},
				{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteNotRegistered},
			}))
		})

		It("is told once per thread for the wake budget while it refuses, and again once it refuses anew", func() {
			h.budget.CheckWakeReturns(false)
			h.offer(s1, wake(state(1, "CLOSED")))
			for range 5 {
				h.flush()
			}
			h.offer(s1, wake(state(2, "CLOSED")))
			h.flush()
			h.flush()
			h.budget.CheckWakeReturns(true)
			h.flush()
			Expect(h.sender.SendCallCount()).To(Equal(1))
			deliverAll()
			h.budget.CheckWakeReturns(false)
			h.offer(s1, wake(state(1, "OPEN")))
			h.flush()
			h.flush()

			Expect(h.emitted(monitor.Waiting)).To(Equal([]monitor.Event{
				{Kind: monitor.Waiting, Session: s1, Thread: ref(1), Note: monitor.NoteBudget},
				{Kind: monitor.Waiting, Session: s1, Thread: ref(2), Note: monitor.NoteBudget},
				{Kind: monitor.Waiting, Session: s1, Thread: ref(1), Note: monitor.NoteBudget},
			}))
		})

		It("tells once of a thread the budget refuses while frames go for another", func() {
			h.budget.CheckWakeCalls(func(_ string, t forge.ThreadRef, _ differ.Fact, _ time.Time) bool { return t == ref(1) })
			for i, value := range []string{"CLOSED", "OPEN", "CLOSED"} {
				h.offer(s1, wake(state(1, value)), wake(state(2, value)))
				h.flush()
				h.flush()
				Expect(h.sender.SendCallCount()).To(Equal(i+1), "a frame for thread 1")
				h.prompt(s1, h.frame(i))
				h.stop(s1)
			}

			var budget []monitor.Event
			for _, e := range h.emitted(monitor.Waiting) {
				if e.Note == monitor.NoteBudget {
					budget = append(budget, e)
				}
			}
			Expect(budget).To(Equal([]monitor.Event{{Kind: monitor.Waiting, Session: s1, Thread: ref(2), Note: monitor.NoteBudget}}))
		})

		It("tells of the wake budget again after a stretch in which the session was not flushed", func() {
			registration := h.regs[s1]
			h.budget.CheckWakeReturns(false)
			h.offer(s1, wake(state(1, "CLOSED")))
			h.flush()
			unregister()
			h.flush()
			h.flush()
			h.mu.Lock()
			h.regs[s1] = registration
			h.mu.Unlock()
			h.flush()

			Expect(h.emitted(monitor.Waiting)).To(Equal([]monitor.Event{
				{Kind: monitor.Waiting, Session: s1, Thread: ref(1), Note: monitor.NoteBudget},
				{Kind: monitor.Waiting, Session: s1, Note: monitor.NoteNotRegistered},
				{Kind: monitor.Waiting, Session: s1, Thread: ref(1), Note: monitor.NoteBudget},
			}))
		})

		It("tells of a live listing that cannot be read once until one is read", func() {
			h.lister.LiveStub = nil
			h.lister.LiveReturns(nil, errors.New("no claude"))
			h.offer(s1, wake(state(1, "CLOSED")))
			for range 3 {
				h.flush()
			}
			h.lister.LiveReturns([]session.Live{{PID: pid1, SessionID: s1, Status: session.StatusIdle}}, nil)
			h.flush()
			deliverAll()
			h.lister.LiveReturns(nil, errors.New("no claude"))
			h.offer(s1, wake(state(1, "OPEN")))
			h.flush()
			h.flush()

			Expect(h.emitted(monitor.Waiting)).To(Equal([]monitor.Event{
				{Kind: monitor.Waiting, Note: monitor.NoteNoListing, Count: 1},
				{Kind: monitor.Waiting, Note: monitor.NoteNoListing, Count: 1},
			}))
		})
	})

	It("keeps the names the last live listing it read gave, and reads none to give one", func() {
		Expect(h.d.ListedName(s1)).To(BeEmpty(), "no listing read yet")
		h.offer(s1, wake(state(1, "CLOSED")))
		h.flush()
		reads := h.lister.LiveCallCount()

		Expect(h.d.ListedName(s1)).To(Equal(listedName + "-1\n"))
		Expect(h.d.ListedName(s2)).To(Equal(listedName + "-2"))
		Expect(h.d.ListedName("s3")).To(BeEmpty())
		Expect(h.lister.LiveCallCount()).To(Equal(reads))
	})
})
