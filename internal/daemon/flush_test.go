package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// sharedStore is the store the daemon and the deliverer share.
type sharedStore interface {
	daemon.Store
	deliver.Store
}

// writeCounter is a store that counts the writes of state.yaml made inside
// each call that may write it, by the file's inode changing across the call,
// and runs after, when set, once each such call has returned. The specs that
// use it make one call at a time.
type writeCounter struct {
	*registry.Store
	path   string
	writes int
	after  func(call string)
}

func (c *writeCounter) inode() uint64 {
	GinkgoHelper()
	fi, err := os.Stat(c.path)
	Expect(err).NotTo(HaveOccurred())
	st, ok := fi.Sys().(*syscall.Stat_t)
	Expect(ok).To(BeTrue())
	return st.Ino
}

func (c *writeCounter) around(call string, fn func() error) error {
	before := c.inode()
	err := fn()
	if c.inode() != before {
		c.writes++
	}
	if c.after != nil {
		c.after(call)
	}
	return err
}

func (c *writeCounter) SetDelivered(s string, t forge.ThreadRef, d differ.Delivered) error {
	return c.around("SetDelivered", func() error { return c.Store.SetDelivered(s, t, d) })
}

func (c *writeCounter) SetPending(s string, facts []differ.Fact) error {
	return c.around("SetPending", func() error { return c.Store.SetPending(s, facts) })
}

func (c *writeCounter) Flush() error { return c.around("Flush", c.Store.Flush) }

func (c *writeCounter) Bind(b registry.Binding) error {
	return c.around("Bind", func() error { return c.Store.Bind(b) })
}

func (c *writeCounter) Unbind(s string, t forge.ThreadRef) error {
	return c.around("Unbind", func() error { return c.Store.Unbind(s, t) })
}

func (c *writeCounter) Rebind(t forge.ThreadRef, from, to string) error {
	return c.around("Rebind", func() error { return c.Store.Rebind(t, from, to) })
}

func (c *writeCounter) MoveSession(from, to string) error {
	return c.around("MoveSession", func() error { return c.Store.MoveSession(from, to) })
}

// gatedStore is a store whose Flush, unless open is set, waits for release
// after saying so on entered, as a slow write would.
type gatedStore struct {
	*registry.Store
	open    bool
	entered chan struct{}
	release chan struct{}
}

func (g *gatedStore) Flush() error {
	if !g.open {
		g.entered <- struct{}{}
		<-g.release
	}
	return g.Store.Flush()
}

// counted has the daemon and the deliverer w starts use a writeCounter over
// w's store.
func (w *watched) counted() *writeCounter {
	wc := &writeCounter{Store: w.store, path: filepath.Join(w.dir, "state.yaml")}
	w.as = wc
	return wc
}

// onDisk copies the files of w's state directory, as a crash now would leave
// them, into a directory of their own, and returns it.
func (w *watched) onDisk() string {
	GinkgoHelper()
	dir := filepath.Join(GinkgoT().TempDir(), "crashed")
	Expect(os.Mkdir(dir, 0o700)).To(Succeed())
	for _, name := range []string{"bindings.yaml", "bindings.yaml.bak", "state.yaml"} {
		raw, err := os.ReadFile(filepath.Join(w.dir, name)) //nolint:gosec // a spec's own temporary directory
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, name), raw, 0o600)).To(Succeed())
	}
	return dir
}

// restartOn starts a new deliverer and daemon, as after a restart, over a
// store opened on dir.
func (w *watched) restartOn(dir string) {
	GinkgoHelper()
	store, _, err := registry.Open(dir)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(store.Close)
	w.store, w.dir, w.as = store, dir, nil
	w.start()
}

func toyThreadBody(n int, target string) daemon.ThreadBody {
	return daemon.ThreadBody{Host: toyHost, Repo: fleet, Space: "change", Number: n, Target: target}
}

func hasKind(kind differ.FactKind) types.GomegaMatcher {
	return ContainElement(HaveField("Kind", kind))
}

var _ = Describe("writing the state file", func() {
	var w *watched

	BeforeEach(func() {
		w = newWatched()
		w.regs[sidB] = session.Registration{ID: sidB, PID: 102, Socket: "/run/cc-socks/102.sock"}
	})

	It("happens once in a sweep that changes the records of several sessions, and not in one that changes none",
		func(ctx SpecContext) {
			for n := 1; n <= 4; n++ {
				w.bindToy([]string{sidA, sidB}[n%2], n)
			}
			wc := w.counted()
			w.start()

			w.cycle(ctx)
			Expect(wc.writes).To(Equal(1), "the baseline sweep")
			Expect(w.store.Pending(sidA)).NotTo(BeEmpty())
			Expect(w.store.Pending(sidB)).NotTo(BeEmpty())

			wc.writes = 0
			w.cycle(ctx)
			Expect(wc.writes).To(BeZero(), "a sweep that changes nothing")

			for n := 1; n <= 4; n++ {
				w.finish(n)
			}
			w.cycle(ctx)
			Expect(wc.writes).To(Equal(1), "a sweep that changes four records and sends two frames")
			Expect(w.sender.SendCallCount()).To(Equal(2))
		})

	It("happens once for the hook requests that take a digest, acknowledge it and complete it", func(ctx SpecContext) {
		w.bindToy(sidA, 1)
		w.bindToy(sidA, 2)
		wc := w.counted()
		w.start()
		w.cycle(ctx)
		wc.writes = 0

		resp := w.d.Handle(ctx, request(control.OpHook, sidA, daemon.HookBody{Event: deliver.EventPrompt, Prompt: "go on"}))
		Expect(resp.OK).To(BeTrue())
		var got daemon.HookResult
		Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
		Expect(got.Token).NotTo(BeEmpty(), "the reply carries the waiting facts")
		w.d.Handle(ctx, request(control.OpHook, sidA, daemon.HookBody{Event: deliver.EventAck, AckToken: got.Token}))
		w.d.Handle(ctx, request(control.OpHook, sidA, daemon.HookBody{Event: deliver.EventStop}))

		Expect(w.store.Pending(sidA)).To(BeEmpty())
		Expect(wc.writes).To(Equal(1))
	})

	It("happens never for a bind, twice for an unbind that drops facts, and twice for an assign", func(ctx SpecContext) {
		w.bindToy(sidA, 1)
		w.bindToy(sidA, 2)
		wc := w.counted()
		w.start()
		w.cycle(ctx)

		wc.writes = 0
		w.tr.PutResolve(proposal(9), fleetDetection(9))
		Expect(w.d.Handle(ctx, request(control.OpBind, sidA, toyThreadBody(9, ""))).OK).To(BeTrue())
		Expect(wc.writes).To(BeZero(), "a bind")

		wc.writes = 0
		Expect(w.d.Handle(ctx, request(control.OpUnbind, sidA, toyThreadBody(1, ""))).OK).To(BeTrue())
		Expect(wc.writes).To(Equal(2), "the unbind's own write, then the facts it dropped")

		wc.writes = 0
		Expect(w.d.Handle(ctx, request(control.OpAssign, "", toyThreadBody(2, sidB)))).
			To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
		Expect(wc.writes).To(Equal(2), "the move's own write, then the facts dropped and the notice queued")
	})

	It("leaves every sweep partial while it fails, and the sweep after it succeeds ok, the file current",
		func(ctx SpecContext) {
			if os.Geteuid() == 0 {
				Skip("root ignores directory permissions")
			}
			w.bindToy(sidA, 1)
			w.start()
			w.cycle(ctx)
			Expect(os.Chmod(w.dir, 0o500)).To(Succeed())
			DeferCleanup(os.Chmod, w.dir, os.FileMode(0o700))

			w.finish(1)
			for i := range 3 {
				w.clock.advance(w.cfg.Interval)
				w.cycle(ctx)
				Expect(statusWith(ctx, w.d, daemon.StatusBody{}).Sweep.Outcome).To(Equal(daemon.SweepPartial), "sweep %d", i+1)
			}

			Expect(os.Chmod(w.dir, 0o700)).To(Succeed())
			w.clock.advance(w.cfg.Interval)
			w.cycle(ctx)
			Expect(statusWith(ctx, w.d, daemon.StatusBody{}).Sweep.Outcome).To(Equal(daemon.SweepOK))
			w.restartOn(w.onDisk())
			rec, ok := w.store.Delivered(sidA, proposal(1))
			Expect(ok).To(BeTrue())
			Expect(rec.State).To(Equal("done"))
		})

	It("answers a request that changed nothing without waiting for a write in progress, "+
		"and one that changed the store only once its changes are written", func(ctx SpecContext) {
		w.bindToy(sidA, 1)
		w.bindToy(sidA, 2)
		gate := &gatedStore{Store: w.store, entered: make(chan struct{}, 4), release: make(chan struct{})}
		w.as = gate
		w.start()
		gate.open = true
		w.cycle(ctx)
		gate.open = false

		Expect(w.store.SetPending(sidB, []differ.Fact{{Kind: differ.BindingChanged, Thread: proposal(2)}})).To(Succeed())
		slow := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(slow)
			Expect(gate.Flush()).To(Succeed())
		}()
		Eventually(gate.entered).Should(Receive(), "a write is in progress")

		stop := request(control.OpHook, sidA, daemon.HookBody{Event: deliver.EventStop})
		stopped := make(chan control.Response, 1)
		go func() { stopped <- w.d.Handle(ctx, stop) }()
		Eventually(stopped).Should(Receive(HaveField("OK", true)),
			"a stop with nothing open changes nothing, and is answered while the write goes on")

		unbind := request(control.OpUnbind, sidA, toyThreadBody(1, ""))
		answered := make(chan control.Response, 1)
		go func() { answered <- w.d.Handle(ctx, unbind) }()
		Eventually(gate.entered).Should(Receive(), "the unbind's flush, before its answer")
		Expect(answered).NotTo(Receive())

		close(gate.release)
		Eventually(answered).Should(Receive(HaveField("OK", true)))
		Eventually(slow).Should(BeClosed())
	})

	Context("after a crash", func() {
		It("delivers again a fact a sweep made and sent before its write", func(ctx SpecContext) {
			w.bindToy(sidA, 1)
			wc := w.counted()
			w.start()
			w.cycle(ctx)
			var crashed string
			w.sender.SendCalls(func(context.Context, session.Registration, string, string) error {
				if crashed == "" {
					crashed = w.onDisk()
				}
				return nil
			})
			w.finish(1)
			w.cycle(ctx)
			Expect(w.sender.SendCallCount()).To(Equal(1))
			_, _, _, sent := w.sender.SendArgsForCall(0)
			Expect(sent).To(ContainSubstring("Finished."))
			Expect(wc.writes).To(Equal(2), "the baseline's write and the sweep's, after the frame")

			w.restartOn(crashed)
			w.cycle(ctx)

			Expect(w.sender.SendCallCount()).To(Equal(2))
			_, _, _, again := w.sender.SendArgsForCall(1)
			Expect(again).To(ContainSubstring("Finished."))
			Expect(w.store.Pending(sidA)).To(hasKind(differ.StateChanged))
		})

		It("makes again the fact that a thread could not be read", func(ctx SpecContext) {
			w.bindToy(sidA, 1)
			wc := w.counted()
			w.start()
			w.cycle(ctx)
			Expect(w.store.Pending(sidA)).NotTo(hasKind(differ.ThreadUnreadable))
			var crashed string
			wc.after = func(call string) {
				if call == "SetDelivered" && crashed == "" {
					crashed = w.onDisk()
				}
			}
			w.tr.AnswerDetect([]forge.Detection{{NodeID: fleetNode(1), Err: errors.New("gone")}})
			w.cycle(ctx)
			Expect(w.store.Pending(sidA)).To(hasKind(differ.ThreadUnreadable))

			w.restartOn(crashed)
			Expect(w.store.Pending(sidA)).NotTo(hasKind(differ.ThreadUnreadable), "it was made after the last write")
			w.cycle(ctx)

			Expect(w.store.Pending(sidA)).To(hasKind(differ.ThreadUnreadable))
		})

		It("makes again the fact that a thread on an unavailable host could not be read", func(ctx SpecContext) {
			w.cfg.UnreadableAfter = 1
			w.bindToy(sidA, 1)
			wc := w.counted()
			w.start()
			w.cycle(ctx)
			var crashed string
			wc.after = func(call string) {
				if call == "SetDelivered" && crashed == "" {
					crashed = w.onDisk()
				}
			}
			w.host.Unavailable = true
			w.start()
			w.cycle(ctx)
			Expect(w.store.Pending(sidA)).To(hasKind(differ.ThreadUnreadable))

			w.restartOn(crashed)
			Expect(w.store.Pending(sidA)).NotTo(hasKind(differ.ThreadUnreadable), "it was made after the last write")
			w.cycle(ctx)

			Expect(w.store.Pending(sidA)).To(hasKind(differ.ThreadUnreadable))
		})

		It("keeps the binding change an assign told, which it wrote before it answered", func(ctx SpecContext) {
			w.bindToy(sidA, 1)
			w.start()
			w.cycle(ctx)

			Expect(w.d.Handle(ctx, request(control.OpAssign, "", toyThreadBody(1, sidB)))).
				To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			w.restartOn(w.onDisk())

			Expect(w.store.Pending(sidA)).To(ConsistOf(SatisfyAll(
				HaveField("Kind", differ.BindingChanged), HaveField("Thread", proposal(1)))))
		})
	})
})

var _ = Describe("a flush of the state file", func() {
	var (
		h *harness
		// changing makes each read of the store's change count differ from
		// the last, as when every call between two reads changed the store.
		changing bool
	)

	BeforeEach(func() {
		h = newHarness()
		h.bind(s1, 1, registry.Subscriber)
		h.store.FlushStub = func() error {
			h.log("store flush")
			return nil
		}
		changing = true
		var n uint64
		h.store.ChangesStub = func() uint64 {
			if changing {
				n++
			}
			return n
		}
	})

	logged := func(level, msg string) int {
		return strings.Count(h.logs.String(), `"level":"`+level+`","msg":"`+msg+`"`)
	}
	failures := func() int { return logged("ERROR", "storing record failed") }

	It("follows the deliverer's flush at the end of a sweep", func(ctx SpecContext) {
		Expect(h.d.Cycle(ctx)).To(Succeed())

		calls := h.called()
		Expect(calls[len(calls)-2:]).To(Equal([]string{"flush", "store flush"}))
		Expect(h.store.FlushCallCount()).To(Equal(1))
	})

	It("ends a sweep whose detection failed too", func(ctx SpecContext) {
		h.forge.DetectStub = nil
		h.forge.DetectReturns(nil, forge.Budget{}, errors.New("unreachable"))

		Expect(h.d.Cycle(ctx)).NotTo(Succeed())
		Expect(h.store.FlushCallCount()).To(Equal(1))
	})

	It("ends a sweep that changed nothing too, so a write that failed before is tried again", func(ctx SpecContext) {
		changing = false

		Expect(h.d.Cycle(ctx)).To(Succeed())
		Expect(h.store.FlushCallCount()).To(Equal(1))
	})

	It("follows a turn of the deliverer's clock that changed the store", func(ctx SpecContext) {
		h.deliverer.TickStub = func(context.Context) { h.log("tick") }

		h.d.Tick(ctx)

		Expect(h.called()).To(Equal([]string{"tick", "store flush"}))
	})

	It("is not made after a turn of the clock, or a request, that changed nothing", func(ctx SpecContext) {
		changing = false

		h.d.Tick(ctx)
		h.d.Handle(ctx, request(control.OpHook, s1, promptBody()))

		Expect(h.store.FlushCallCount()).To(BeZero())
	})

	Context("when it fails", func() {
		BeforeEach(func() {
			h.store.FlushStub = nil
			h.store.FlushReturns(errors.New("disk full"))
		})

		It("is logged, leaves the sweep partial, and is tried again at the next flush", func(ctx SpecContext) {
			Expect(h.d.Cycle(ctx)).To(Succeed())

			Expect(failures()).To(Equal(1))
			Expect(h.logs.String()).To(MatchRegexp(`"level":"ERROR","msg":"storing record failed","error":"disk full"`))
			st := statusWith(ctx, h.d, daemon.StatusBody{})
			Expect(st.Sweep.Outcome).To(Equal(daemon.SweepPartial))
			Expect(st.Hosts[0].Outcome).To(Equal(daemon.SweepPartial))

			h.store.FlushReturns(nil)
			h.advance(h.cfg.Interval)
			Expect(h.d.Cycle(ctx)).To(Succeed())
			Expect(h.store.FlushCallCount()).To(Equal(2))
			Expect(failures()).To(Equal(1))
			Expect(statusWith(ctx, h.d, daemon.StatusBody{}).Sweep.Outcome).To(Equal(daemon.SweepOK))
		})

		It("leaves partial a sweep that set no record, while the write goes on failing", func(ctx SpecContext) {
			Expect(h.d.Cycle(ctx)).To(Succeed())
			h.advance(h.cfg.Interval)

			Expect(h.d.Cycle(ctx)).To(Succeed())

			Expect(h.store.SetDeliveredCallCount()).To(Equal(1), "the second sweep set nothing")
			st := statusWith(ctx, h.d, daemon.StatusBody{})
			Expect(st.Sweep.Outcome).To(Equal(daemon.SweepPartial))
			Expect(st.Hosts[0].Outcome).To(Equal(daemon.SweepOK), "no record of the host's was set")
		})

		It("is logged at error when it starts and once a sweep, between at debug, and its end once at info",
			func(ctx SpecContext) {
				h.d.Tick(ctx)
				Expect(failures()).To(Equal(1), "the first failure")
				h.advance(h.cfg.TickInterval)
				h.d.Tick(ctx)
				h.d.Handle(ctx, request(control.OpHook, s1, promptBody()))
				Expect(failures()).To(Equal(1), "repeats between sweeps")
				Expect(logged("DEBUG", "storing record failed")).To(Equal(2))

				h.advance(h.cfg.TickInterval)
				Expect(h.d.Cycle(ctx)).To(Succeed())
				Expect(failures()).To(Equal(2), "a sweep's")
				h.advance(h.cfg.TickInterval)
				h.d.Tick(ctx)
				Expect(failures()).To(Equal(2))
				Expect(logged("DEBUG", "storing record failed")).To(Equal(3))

				h.store.FlushReturns(nil)
				h.advance(h.cfg.TickInterval)
				h.d.Tick(ctx)
				h.advance(h.cfg.TickInterval)
				h.d.Tick(ctx)
				Expect(logged("INFO", "storing records succeeded again")).To(Equal(1))

				h.store.FlushReturns(errors.New("disk full"))
				h.d.Tick(ctx)
				Expect(failures()).To(Equal(3), "a new run of failures")
			})

		It("is logged after a hook request, whose answer it leaves as it was", func(ctx SpecContext) {
			h.deliverer.OnHookReturns(deliver.HookReply{Context: "ctx", Token: "tok"})

			resp := h.d.Handle(ctx, request(control.OpHook, s1, promptBody()))

			Expect(resp.OK).To(BeTrue())
			Expect(resp.Body).To(MatchJSON(`{"context":"ctx","token":"tok"}`))
			Expect(failures()).To(Equal(1))
		})

		It("makes an assign say its notice could not be kept, logged once", func(ctx SpecContext) {
			h.regs[s2] = session.Registration{ID: s2, PID: 2}
			req := request(control.OpAssign, "", daemon.ThreadBody{Repo: "octo/repo", Number: 1, Target: s2})

			Expect(h.d.Handle(ctx, req)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeNoticeFailed}))
			Expect(failures()).To(Equal(1))
			Expect(h.logs.String()).NotTo(ContainSubstring("queueing binding change failed"))
		})
	})

	It("is not made for a status request", func(ctx SpecContext) {
		statusWith(ctx, h.d, daemon.StatusBody{})
		Expect(h.store.FlushCallCount()).To(BeZero())
	})
})
