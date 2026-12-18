package deliver_test

import (
	"context"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("digests in flight across a clean restart", func() {
	var (
		h *harness
		// reg1 is s1's registration before the restart.
		reg1 session.Registration
	)

	BeforeEach(func() {
		h = newHarness()
		h.start()
		h.offer(s1, wake(state(1, "CLOSED")), wake(comments(2, alice, 1)))
		reg1 = h.regs[s1]
	})

	// restart stops the deliverer as the daemon does, closes its store, and
	// starts a new deliverer over the store opened again. No session is
	// registered after it, as none is in a new daemon's directory until its
	// next hook, or a live listing confirms the registration kept for it.
	restart := func() {
		GinkgoHelper()
		h.d.KeepInFlight(context.Background())
		h.reg = h.openStore()
		h.mu.Lock()
		h.regs = map[string]session.Registration{}
		h.mu.Unlock()
		h.start()
	}
	// registered registers s1 again, as its next hook or a confirmation of
	// its kept registration does.
	registered := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.regs[s1] = reg1
	}
	// tells reports whether text carries either thread's facts.
	tells := func(text string) bool {
		return strings.Contains(text, header(1)) || strings.Contains(text, header(2))
	}
	waiting := func() int {
		GinkgoHelper()
		st := h.status(s1)
		Expect(st.InFlight).To(BeZero(), "nothing in flight")
		return st.Waiting
	}

	It("keeps a frame written and not yet shown: the prompt that shows it gets none of its facts again, "+
		"and the stop completes it", func() {
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1))
		restart()

		registered()
		r := h.prompt(s1, "about this: "+h.frame(0))
		h.stop(s1)
		h.flush()

		Expect(tells(r.Context)).To(BeFalse(), "the prompt's reply")
		Expect(h.reg.Pending(s1)).To(BeEmpty(), "completed")
		Expect(h.sender.SendCallCount()).To(Equal(1), "no frame again")
	})

	It("keeps a frame a prompt showed in the turn still running, which the turn's stop completes", func() {
		h.flush()
		h.prompt(s1, h.frame(0))
		restart()

		registered()
		h.stop(s1)
		r := h.prompt(s1, "next")
		h.flush()

		Expect(h.reg.Pending(s1)).To(BeEmpty())
		Expect(tells(r.Context)).To(BeFalse())
		Expect(h.sender.SendCallCount()).To(Equal(1))
	})

	It("keeps a prompt hook's reply the hook printed, which the turn's stop completes", func() {
		r := h.prompt(s1, "go on")
		Expect(tells(r.Context)).To(BeTrue())
		h.ack(s1, r)
		restart()

		registered()
		h.stop(s1)
		next := h.prompt(s1, "next")
		h.flush()

		Expect(h.reg.Pending(s1)).To(BeEmpty())
		Expect(tells(next.Context)).To(BeFalse())
		Expect(h.sender.SendCallCount()).To(BeZero())
	})

	It("keeps a session-start reply the hook printed and a turn read, which the turn's stop completes", func() {
		r := h.hook(s1, deliver.EventSessionStart)
		Expect(tells(r.Context)).To(BeTrue())
		h.ack(s1, r)
		h.prompt(s1, "go on")
		restart()

		registered()
		h.stop(s1)
		h.flush()

		Expect(h.reg.Pending(s1)).To(BeEmpty())
		Expect(h.sender.SendCallCount()).To(BeZero())
	})

	It("keeps a session-start reply no turn has read, whose wake facts wait for the session's registration "+
		"after the start grace", func() {
		r := h.hook(s1, deliver.EventSessionStart)
		h.ack(s1, r)
		restart()

		h.flush()
		Expect(h.sender.SendCallCount()).To(BeZero(), "within the grace")
		h.advance(h.opts.StartGrace)
		h.tick()
		h.flush()
		Expect(h.sender.SendCallCount()).To(BeZero(), "not registered")
		Expect(waiting()).To(Equal(2))

		registered()
		h.flush()
		Expect(h.sender.SendCallCount()).To(Equal(1))
		Expect(tells(h.frame(0))).To(BeTrue())
	})

	It("gives back a hook reply not acknowledged, whose facts the next reply carries again", func() {
		r := h.prompt(s1, "go on")
		Expect(tells(r.Context)).To(BeTrue())
		restart()

		Expect(waiting()).To(Equal(2))
		registered()
		Expect(tells(h.prompt(s1, "next").Context)).To(BeTrue())
	})

	It("gives back every digest it kept when the session starts again, which tells the session it all", func() {
		h.flush()
		h.prompt(s1, h.frame(0))
		restart()

		registered()
		r := h.hook(s1, deliver.EventSessionStart, func(e *deliver.HookEvent) { e.Source = session.SourceResume })

		Expect(tells(r.Context)).To(BeTrue())
		Expect(h.status(s1).InFlight).To(Equal(2), "in the start reply")
		Expect(h.status(s1).Digests).To(ConsistOf(HaveField("Via", "session-start hook")))
	})

	It("does not open a digest whose time is after the start, as when the clock was set back: its facts wait", func() {
		h.flush()
		h.advance(-time.Hour)
		restart()

		Expect(waiting()).To(Equal(2))
	})

	Context("before the session is registered again", func() {
		BeforeEach(func() {
			h.setStatus(s1, session.StatusBusy)
		})

		It("sends nothing for a frame written, and keeps its facts in flight", func() {
			h.flush()
			restart()

			for range 3 {
				h.advance(h.opts.IdleDeadline)
				h.tick()
				h.flush()
			}

			Expect(h.sender.SendCallCount()).To(Equal(1), "the frame before the stop alone")
			Expect(h.status(s1).InFlight).To(Equal(2))
		})

		It("sends nothing for a frame a prompt showed, and keeps its facts in flight", func() {
			h.flush()
			h.prompt(s1, h.frame(0))
			restart()

			for range 3 {
				h.advance(h.opts.EndConfirm)
				h.tick()
				h.flush()
			}

			Expect(h.sender.SendCallCount()).To(Equal(1))
			Expect(h.status(s1).InFlight).To(Equal(2))
		})
	})

	Context("once the session's kept registration is confirmed, with no hook, and it is idle", func() {
		It("gives back a frame not yet shown after the idle deadline, with no fault, and writes its facts again",
			func() {
				h.flush()
				restart()
				registered()

				h.tick()
				h.advance(h.opts.IdleDeadline)
				h.tick()
				h.flush()

				Expect(h.status(s1).Faults).To(BeZero())
				Expect(h.sender.SendCallCount()).To(Equal(2))
				Expect(tells(h.frame(1))).To(BeTrue())
			})

		It("gives back a frame a prompt showed once its turn is seen to have ended, with no fault, "+
			"and writes its facts again", func() {
			h.flush()
			h.prompt(s1, h.frame(0))
			restart()
			registered()

			h.tick()
			h.advance(h.opts.EndConfirm)
			h.tick()
			h.flush()

			Expect(h.status(s1).IncompleteTurns).To(BeZero())
			Expect(h.sender.SendCallCount()).To(Equal(2))
			Expect(tells(h.frame(1))).To(BeTrue())
		})
	})

	Context("when the session is gone from the live listing", func() {
		It("gives back a frame not yet shown after the idle deadline, with no fault", func() {
			h.flush()
			restart()
			h.setLive()

			h.tick()
			h.advance(h.opts.IdleDeadline)
			h.tick()

			Expect(waiting()).To(Equal(2))
			Expect(h.status(s1).Faults).To(BeZero())
		})

		It("gives back the digests of its turn once it has been seen idle long enough, with no fault", func() {
			h.flush()
			h.prompt(s1, h.frame(0))
			restart()
			h.setLive()

			h.tick()
			h.advance(h.opts.EndConfirm)
			h.tick()

			Expect(waiting()).To(Equal(2))
			Expect(h.status(s1).IncompleteTurns).To(BeZero())
		})

		It("gives back a prompt reply the hook printed once the turn is seen to have ended, with no fault", func() {
			r := h.prompt(s1, "go on")
			h.ack(s1, r)
			restart()
			h.setLive()

			h.tick()
			h.advance(h.opts.EndConfirm)
			h.tick()

			Expect(waiting()).To(Equal(2))
			Expect(h.status(s1).IncompleteTurns).To(BeZero())
		})

		It("raises the fault a fresh digest of the same turn would", func() {
			h.flush()
			h.prompt(s1, h.frame(0))
			restart()
			registered()
			h.offer(s1, wake(state(1, "OPEN")))
			fresh := h.prompt(s1, "go on")
			Expect(fresh.Token).NotTo(BeEmpty())
			h.ack(s1, fresh)
			h.setLive()

			h.tick()
			h.advance(h.opts.EndConfirm)
			h.tick()

			Expect(h.status(s1).IncompleteTurns).To(Equal(1))
		})
	})

	It("keeps nothing in flight after a stop that kept none, as after a crash: every fact waits", func() {
		h.flush()
		h.reg = h.openStore()
		h.start()

		Expect(waiting()).To(Equal(2))
	})
})
