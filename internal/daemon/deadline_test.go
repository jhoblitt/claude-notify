package daemon_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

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
})
