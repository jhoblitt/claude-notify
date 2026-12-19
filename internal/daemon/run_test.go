package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var _ = Describe("Run", func() {
	const (
		timeout = 5 * time.Second
		polling = 10 * time.Millisecond
	)

	It("serves the socket it was given, sweeps at once, reports what start found, and stops with its context",
		func(ctx SpecContext) {
			path := control.SocketPath(filepath.Join(GinkgoT().TempDir(), "rt"))
			l, err := control.Listen(ctx, path)
			Expect(err).NotTo(HaveOccurred())
			h := newHarness()
			h.pending["gone"] = []differ.Fact{{Kind: differ.BindingChanged, Thread: ref(9)}}
			deps := h.deps()
			deps.Recovery = registry.Recovery{StateReset: true}
			d, err := daemon.New(deps, h.cfg)
			Expect(err).NotTo(HaveOccurred())
			runCtx, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- d.Run(runCtx, l) }()

			Eventually(h.deliverer.FlushCallCount).WithTimeout(timeout).WithPolling(polling).
				Should(BeNumerically(">=", 1), "the first sweep runs at once")
			resp, err := control.Call(ctx, path, control.Request{Op: control.OpStatus})
			Expect(err).NotTo(HaveOccurred())
			var got daemon.StatusResult
			Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
			Expect(got.Recovery).To(Equal(daemon.RecoveryStatus{
				StateReset: true, Orphaned: []daemon.OrphanedPending{{Session: "gone", Facts: 1}},
			}))
			Expect(h.logs.String()).To(ContainSubstring(`"level":"ERROR","msg":"observed state and pending facts were lost`))
			Expect(h.logs.String()).To(ContainSubstring(`"level":"ERROR","msg":"session holds pending facts and no binding","session":"gone"`))

			_, err = control.Listen(ctx, path)
			Expect(err).To(MatchError(control.ErrAlreadyRunning), "the running daemon holds the socket")

			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
			Expect(path).NotTo(BeAnExistingFile())
		})

	It("reports facts an earlier release kept for sessions whose ids are not ones together, without the ids, in "+
		"the log and in status alike", func(ctx SpecContext) {
		path := control.SocketPath(filepath.Join(GinkgoT().TempDir(), "rt"))
		l, err := control.Listen(ctx, path)
		Expect(err).NotTo(HaveOccurred())
		h := newHarness()
		h.pending[hostileWord] = []differ.Fact{{Kind: differ.BindingChanged, Thread: ref(9)}}
		h.pending["my session"] = []differ.Fact{
			{Kind: differ.BindingChanged, Thread: ref(8)}, {Kind: differ.BindingChanged, Thread: ref(7)},
		}
		h.pending["gone"] = []differ.Fact{{Kind: differ.BindingChanged, Thread: ref(6)}}
		d, err := daemon.New(h.deps(), h.cfg)
		Expect(err).NotTo(HaveOccurred())
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- d.Run(runCtx, l) }()

		Eventually(h.logs.String).WithTimeout(timeout).WithPolling(polling).Should(ContainSubstring(
			`"level":"ERROR","msg":"sessions whose ids are not session ids hold pending facts and no binding",` +
				`"sessions":2,"facts":3`))
		Expect(h.logs.String()).To(ContainSubstring(
			`"level":"ERROR","msg":"session holds pending facts and no binding","session":"gone","facts":1`))
		st := statusOf(ctx, d)
		Expect(st.Recovery.Orphaned).To(Equal([]daemon.OrphanedPending{{Session: "gone", Facts: 1}}))
		Expect(st.Recovery.OrphanedUnnamed).To(Equal(daemon.OrphanedUnnamed{Sessions: 2, Facts: 3}))
		Expect(st.Orphaned).To(Equal([]daemon.OrphanedPending{{Session: "gone", Facts: 1}}))
		Expect(st.OrphanedUnnamed).To(Equal(daemon.OrphanedUnnamed{Sessions: 2, Facts: 3}))
		stop()
		Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		expectNoHostileWord(h.logs.String())
	})

	It("returns the server's error, and stops its loops", func(ctx SpecContext) {
		h := newHarness()
		l := &daemonfakes.FakeListener{}
		l.ServeReturns(errors.New("accept failed"))

		Expect(h.d.Run(ctx, l)).To(MatchError(ContainSubstring("accept failed")))
	})
})

var _ = Describe("New", func() {
	It("refuses a configuration that fails validation", func() {
		cfg := daemon.Defaults()
		cfg.Interval = 0
		_, err := daemon.New(daemon.Deps{}, cfg)
		Expect(err).To(MatchError(daemon.ErrInvalidConfig))
	})

	It("refuses a sweep timeout shorter than the interval", func() {
		cfg := daemon.Defaults()
		cfg.SweepTimeout = cfg.Interval / 2
		_, err := daemon.New(daemon.Deps{}, cfg)
		Expect(err).To(MatchError(daemon.ErrInvalidConfig))
	})

	It("accepts the defaults", func() {
		Expect(daemon.Defaults().Validate()).To(Succeed())
	})

	It("caps a session's inferred bindings at 1000 by default, and its inference reads a run at four times "+
		"the cap unless set", func() {
		cfg := daemon.Defaults()
		Expect(cfg.MaxInferredPerSession).To(Equal(1000))
		d, err := daemon.New(newHarness().deps(), cfg)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.ReadsPerSession()).To(Equal(4000))

		cfg.MaxReadsPerSession = 7
		d, err = daemon.New(newHarness().deps(), cfg)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.ReadsPerSession()).To(Equal(7))
	})

	DescribeTable("refuses an inference setting it cannot run with",
		func(change func(*daemon.Config), want string) {
			cfg := daemon.Defaults()
			change(&cfg)
			_, err := daemon.New(daemon.Deps{}, cfg)
			Expect(err).To(MatchError(daemon.ErrInvalidConfig))
			Expect(err).To(MatchError(ContainSubstring(want)))
		},
		Entry("a zero period", func(c *daemon.Config) { c.InferEvery = 0 }, "infer period 0s is not positive"),
		Entry("no reads a round", func(c *daemon.Config) { c.MaxInferReads = 0 }, "inference reads per round 0"),
		Entry("a zero cap", func(c *daemon.Config) { c.MaxInferredPerSession = 0 }, "inferred bindings per session 0"),
		Entry("a negative read bound", func(c *daemon.Config) { c.MaxReadsPerSession = -1 }, "inference reads per session -1"),
		Entry("a zero lookup timeout", func(c *daemon.Config) { c.LookupTimeout = 0 }, "lookup timeout 0s is not positive"),
	)
})
