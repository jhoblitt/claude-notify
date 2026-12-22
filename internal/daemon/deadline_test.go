package daemon_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

var _ = Describe("a sweep of one host that runs out of time", func() {
	var (
		h *harness
		// reads counts the content reads of the sweep under way; every one
		// after the first waits for the sweep's deadline.
		reads int
	)

	BeforeEach(func() {
		h = newHarness()
		h.cfg.Interval, h.cfg.SweepTimeout = 150*time.Millisecond, 300*time.Millisecond
		h.rebuild()
		reads = 0
		h.forge.ContentStub = func(cctx context.Context, d forge.Detection, _ int) (forge.Content, error) {
			h.log("content:%s", d.NodeID)
			reads++
			if reads > 1 {
				<-cctx.Done()
				return forge.Content{}, cctx.Err()
			}
			return content(), nil
		}
		// As GitHub's client does, the CI read fails at once under a context
		// that has ended.
		checks := h.forge.ChecksStub
		h.forge.ChecksStub = func(cctx context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
			if err := cctx.Err(); err != nil {
				h.log("checks")
				return nil, err
			}
			return checks(cctx, ds)
		}
	})

	// sweep runs one sweep with the content reads counted from zero.
	sweep := func(ctx context.Context) {
		GinkgoHelper()
		reads = 0
		h.cycle(ctx)
	}

	It("keeps the baselines it read, and the next sweep reads the threads it did not reach first",
		func(ctx SpecContext) {
			for n := 1; n <= 3; n++ {
				h.bind(s1, n, registry.Subscriber)
			}

			for range 3 {
				sweep(ctx)
			}

			for n := 1; n <= 3; n++ {
				Expect(h.stored(s1, ref(n))).To(BeTrue(), "pull request %d baselined; calls %v", n, h.called())
			}
		})

	It("puts off the reads the sweep's deadline cut, makes none of the host's others that sweep, and tells no "+
		"session they could not be read", func(ctx SpecContext) {
		h.cfg.UnreadableAfter = 1
		h.rebuild()
		for n := 1; n <= 3; n++ {
			h.bind(s1, n, registry.Subscriber)
		}

		sweep(ctx)

		Expect(count(h.called(), "content:")).To(Equal(2), "calls %v", h.called())
		Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring("content read failed")))
		Expect(statusOf(ctx, h.d).Hosts[0].Skipped).To(Equal(2))
		for n := 2; n <= 3; n++ {
			Expect(toldOn(h, s1, ref(n))).To(BeEmpty(), "pull request %d", n)
		}

		h.forge.ContentStub = func(_ context.Context, d forge.Detection, _ int) (forge.Content, error) {
			h.log("content:%s", d.NodeID)
			return content(), nil
		}
		sweep(ctx)

		for n := 1; n <= 3; n++ {
			Expect(toldOn(h, s1, ref(n))).To(Equal([]differ.FactKind{differ.LevelStated}), "pull request %d", n)
		}
	})

	It("warns once, without advice github.com cannot take, when its reads were cut SkippedWarnAfter sweeps "+
		"in a row", func(ctx SpecContext) {
		h.bind(s1, 1, registry.Subscriber)
		h.bind(s1, 2, registry.Subscriber)

		for range h.cfg.SkippedWarnAfter + 1 {
			h.forge.ContentStub = func(cctx context.Context, d forge.Detection, _ int) (forge.Content, error) {
				h.log("content:%s", d.NodeID)
				<-cctx.Done()
				return forge.Content{}, cctx.Err()
			}
			sweep(ctx)
		}

		warned := slices.DeleteFunc(loudLogs(h.logs.String()), func(l string) bool {
			return !strings.Contains(l, "reads were skipped")
		})
		Expect(warned).To(HaveExactElements(ContainSubstring(
			"reads were skipped when the sweep's time for the host ran out in 5 sweeps in a row; " +
				"bind fewer threads, raise sweep-timeout, or check that the host answers promptly")))
	})

	It("reads the threads it did not reach before the one whose read it cut, and tells only that one it could "+
		"not be read, after SkippedUnreadableAfter sweeps", func(ctx SpecContext) {
		h.cfg.SkippedUnreadableAfter = 3
		h.rebuild()
		for n := 1; n <= 3; n++ {
			h.bind(s1, n, registry.Subscriber)
		}
		// Pull request 1's content read always outlasts the sweep.
		h.forge.ContentStub = func(cctx context.Context, d forge.Detection, _ int) (forge.Content, error) {
			h.log("content:%s", d.NodeID)
			if d.NodeID == node(1) {
				<-cctx.Done()
				return forge.Content{}, cctx.Err()
			}
			return content(), nil
		}

		for range 2 {
			sweep(ctx)
		}
		for n := 2; n <= 3; n++ {
			Expect(toldOn(h, s1, ref(n))).To(Equal([]differ.FactKind{differ.LevelStated}),
				"pull request %d by the second sweep; calls %v", n, h.called())
		}
		Expect(toldOn(h, s1, ref(1))).To(BeEmpty())

		sweep(ctx)

		Expect(toldOn(h, s1, ref(1))).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
		for n := 2; n <= 3; n++ {
			Expect(toldOn(h, s1, ref(n))).To(Equal([]differ.FactKind{differ.LevelStated}), "pull request %d", n)
		}
	})

	It("puts off, counting no miss, every thread whose CI read the deadline cut", func(ctx SpecContext) {
		h.cfg.UnreadableAfter = 1
		h.rebuild()
		for n := 1; n <= 3; n++ {
			h.bind(s1, n, registry.Subscriber)
		}
		failAfterDeadline := h.forge.ChecksStub
		h.forge.ChecksStub = func(cctx context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
			<-cctx.Done()
			return failAfterDeadline(cctx, ds)
		}

		sweep(ctx)

		Expect(count(h.called(), "content:")).To(BeZero(), "calls %v", h.called())
		Expect(statusOf(ctx, h.d).Hosts[0].Skipped).To(Equal(3))
		Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring("ci read failed")))
		for n := 1; n <= 3; n++ {
			Expect(toldOn(h, s1, ref(n))).To(BeEmpty(), "pull request %d", n)
		}
	})

	It("skips, counting no miss, the threads a detection read reports unread past the deadline, as GitLab's "+
		"does for the batches after a cut", func(ctx SpecContext) {
		h.cfg.UnreadableAfter = 1
		h.rebuild()
		for n := 1; n <= 3; n++ {
			h.bind(s1, n, registry.Subscriber)
		}
		// The first batch was answered; the deadline cut the read of the
		// batch after it.
		h.forge.DetectStub = func(dctx context.Context, _ []string) ([]forge.Detection, forge.Budget, error) {
			<-dctx.Done()
			cut := fmt.Errorf("%w: %w", forge.ErrBatchFailed, dctx.Err())
			return []forge.Detection{detection(1), {NodeID: node(2), Err: cut}, {NodeID: node(3), Err: cut}},
				h.budget, nil
		}

		sweep(ctx)

		Expect(statusOf(ctx, h.d).Hosts[0].Skipped).To(Equal(3), "two detections and the CI read of the first")
		Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring("detection batch failed")))
		for n := 1; n <= 3; n++ {
			Expect(toldOn(h, s1, ref(n))).To(BeEmpty(), "pull request %d", n)
		}
	})

	It("still defers, neither skips nor fails, a read the provider deferred when the deadline passed",
		func(ctx SpecContext) {
			h.cfg.UnreadableAfter = 1
			h.rebuild()
			h.bind(s1, 1, registry.Subscriber)
			h.forge.DetectStub = func(dctx context.Context, _ []string) ([]forge.Detection, forge.Budget, error) {
				<-dctx.Done()
				deferred := fmt.Errorf("reading advisory: %w: %w", forge.ErrDeferred, dctx.Err())
				return []forge.Detection{{NodeID: node(1), Err: deferred}}, h.budget, nil
			}

			sweep(ctx)

			Expect(statusOf(ctx, h.d).Hosts[0].Skipped).To(BeZero(), "deferred, which status does not count")
			Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring("thread unreadable")))
			Expect(h.offered(s1)).To(BeEmpty())
		})

	It("fails, as before, a read canceled because the daemon is stopping", func(ctx SpecContext) {
		h.cfg.UnreadableAfter = 1
		h.rebuild()
		h.bind(s1, 1, registry.Subscriber)
		run, stop := context.WithCancel(ctx)
		defer stop()
		h.forge.ContentStub = func(cctx context.Context, d forge.Detection, _ int) (forge.Content, error) {
			h.log("content:%s", d.NodeID)
			stop()
			<-cctx.Done()
			return forge.Content{}, cctx.Err()
		}

		Expect(h.d.Cycle(run)).To(Succeed())

		Expect(statusOf(ctx, h.d).Hosts[0].Skipped).To(BeZero())
		Expect(loudLogs(h.logs.String())).To(ContainElement(SatisfyAll(
			ContainSubstring("content read failed"), ContainSubstring(`"reason":"canceled"`))))
	})
})
