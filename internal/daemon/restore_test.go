package daemon_test

import (
	"encoding/json"
	"errors"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("registrations restored at start", func() {
	var (
		h      *harness
		lister *daemonfakes.FakeLister
		live   []session.Live
		// waiting is how many restored registrations the directory holds
		// unconfirmed; confirming makes registrations of confirms' ids.
		waiting  int
		confirms []string
	)

	BeforeEach(func() {
		h = newHarness()
		live = []session.Live{{PID: 4242, SessionID: s1, Status: session.StatusIdle}}
		lister = &daemonfakes.FakeLister{}
		lister.LiveReturns(live, nil)
		waiting, confirms = 0, nil
		h.sessions.UnconfirmedStub = func() int {
			h.mu.Lock()
			defer h.mu.Unlock()
			return waiting
		}
		h.sessions.ConfirmStub = func([]session.Live) ([]string, int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			for _, id := range confirms {
				h.regs[id] = session.Registration{ID: id, PID: 4242, Mode: "default"}
			}
			dropped := waiting - len(confirms)
			waiting = 0
			return confirms, dropped
		}
		deps := h.deps()
		deps.Lister = lister
		d, err := daemon.New(deps, h.cfg)
		Expect(err).NotTo(HaveOccurred())
		h.d = d
	})

	restore := func(ids ...string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		waiting, confirms = len(ids), ids
	}

	status := func(ctx SpecContext) daemon.StatusResult {
		GinkgoHelper()
		resp := h.d.Handle(ctx, control.Request{Op: control.OpStatus})
		Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
		var got daemon.StatusResult
		Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
		return got
	}

	It("reads no listing at a sweep when nothing waits, as a daemon that restored nothing", func(ctx SpecContext) {
		h.d.SweepOnce(ctx)

		Expect(lister.LiveCallCount()).To(BeZero())
		Expect(h.sessions.ConfirmCallCount()).To(BeZero())
	})

	It("settles what waits against the listing a sweep reads, before the sweep, and logs only counts", func(ctx SpecContext) {
		restore(s1, s2)
		h.sessions.ConfirmStub = func(got []session.Live) ([]string, int) {
			Expect(got).To(Equal(live))
			Expect(h.deliverer.FlushCallCount()).To(BeZero(), "settled before the sweep flushes")
			h.mu.Lock()
			defer h.mu.Unlock()
			waiting = 0
			return []string{s1}, 1
		}

		h.d.SweepOnce(ctx)

		Expect(lister.LiveCallCount()).To(Equal(1))
		Expect(h.sessions.ConfirmCallCount()).To(Equal(1))
		Expect(h.logs.String()).To(ContainSubstring(
			`"msg":"restored session registrations settled against the live listing","confirmed":1,"dropped":1`))
		h.d.SweepOnce(ctx)
		Expect(lister.LiveCallCount()).To(Equal(1), "nothing waits any more")
	})

	It("confirms nothing and drops nothing while the listing cannot be read, and quotes none of its error",
		func(ctx SpecContext) {
			restore(s1)
			lister.LiveReturns(nil, errors.Join(session.ErrListing, errors.New("status zqx-canary unknown")))

			h.d.SweepOnce(ctx)
			h.d.SweepOnce(ctx)
			h.d.SweepOnce(ctx)

			Expect(lister.LiveCallCount()).To(Equal(3), "tried again at each sweep")
			Expect(h.sessions.ConfirmCallCount()).To(BeZero())
			Expect(strings.Count(h.logs.String(), "reading the live listing to confirm restored session registrations failed; "+
				`tried again each sweep","reason":"not_parseable"`)).To(Equal(1), "logged once, when the reads start to fail")
			Expect(h.logs.String()).NotTo(ContainSubstring("canary"))

			lister.LiveReturns(live, nil)
			h.d.SweepOnce(ctx)
			Expect(h.sessions.ConfirmCallCount()).To(Equal(1), "confirmed at a later listing")
			Expect(h.logs.String()).To(ContainSubstring(
				"reading the live listing to confirm restored session registrations succeeded again"))
		})

	It("reads a listing at a sweep while the directory holds registrations a listing could forget, once with "+
		"restored ones waiting, and none when it holds none", func(ctx SpecContext) {
		gone := 0
		h.sessions.GoneStub = func() int {
			h.mu.Lock()
			defer h.mu.Unlock()
			return gone
		}
		setGone := func(n int) {
			h.mu.Lock()
			defer h.mu.Unlock()
			gone = n
		}

		h.d.SweepOnce(ctx)
		Expect(lister.LiveCallCount()).To(BeZero(), "nothing to forget")

		setGone(2)
		h.d.SweepOnce(ctx)
		Expect(lister.LiveCallCount()).To(Equal(1))
		Expect(h.sessions.ConfirmCallCount()).To(BeZero(), "nothing waits")

		restore(s1)
		h.d.SweepOnce(ctx)
		Expect(lister.LiveCallCount()).To(Equal(2), "one listing serves both")
		Expect(h.sessions.ConfirmCallCount()).To(Equal(1))

		setGone(0)
		h.d.SweepOnce(ctx)
		Expect(lister.LiveCallCount()).To(Equal(2), "nothing left to forget")
	})

	It("logs a status request's failed listing in a closed word, quoting none of its output", func(ctx SpecContext) {
		lister.LiveReturns(nil, errors.Join(session.ErrListing, errors.New("status zqx-canary unknown")))

		status(ctx)

		Expect(h.logs.String()).To(ContainSubstring(
			`"msg":"reading the live listing for status failed","reason":"not_parseable"`))
		Expect(h.logs.String()).NotTo(ContainSubstring("canary"))
	})

	It("logs a settling only when it confirmed or dropped one", func(ctx SpecContext) {
		restore(s1)
		h.sessions.ConfirmStub = func([]session.Live) ([]string, int) { return nil, 0 }

		h.d.SweepOnce(ctx)

		Expect(h.sessions.ConfirmCallCount()).To(Equal(1))
		Expect(h.logs.String()).NotTo(ContainSubstring("settled against the live listing"))
	})

	It("settles what waits against the listing a status request reads, and shows what it confirmed as registered",
		func(ctx SpecContext) {
			restore(s1)

			got := status(ctx)

			Expect(h.sessions.ConfirmCallCount()).To(Equal(1))
			Expect(got.OtherRegistered).To(Equal(1))
			Expect(got.OtherRegisteredIDs).To(Equal([]string{s1}))
		})

	It("shows what waits as not registered, as before restoring", func(ctx SpecContext) {
		restore(s1)
		lister.LiveReturns(nil, errors.New("no listing"))

		got := status(ctx)

		Expect(got.OtherRegistered).To(BeZero())
	})

	It("makes one inference round due for every session a listing confirmed, and none at their next hooks",
		func(ctx SpecContext) {
			h.cycle(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(1), "the first round")
			restore(s1, s2)

			h.d.SweepOnce(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(2), "one round for both")

			h.d.Handle(ctx, request(control.OpHook, s1, daemon.HookBody{Event: deliver.EventPrompt}))
			h.d.Handle(ctx, request(control.OpHook, s2, daemon.HookBody{Event: deliver.EventStop}))
			h.d.SweepOnce(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(2), "their hooks are not first registrations")
		})

	It("makes no extra round when the first sweep confirms before its own round", func(ctx SpecContext) {
		restore(s1)

		h.d.SweepOnce(ctx)
		h.d.SweepOnce(ctx)

		Expect(h.lookup.LinkedCallCount()).To(Equal(1))
	})
})
