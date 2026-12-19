package daemon_test

import (
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("status for a second account's doctor", func() {
	var h *harness

	BeforeEach(func() { h = newHarness() })

	// listing builds the daemon over a live listing showing s2 alone, or
	// failing with err.
	listing := func(err error) *daemon.Daemon {
		GinkgoHelper()
		lister := &daemonfakes.FakeLister{}
		if err != nil {
			lister.LiveReturns(nil, err)
		} else {
			lister.LiveReturns([]session.Live{{PID: 2, SessionID: s2, Status: session.StatusIdle, Name: "other work"}}, nil)
		}
		deps := h.deps()
		deps.Lister = lister
		d, err := daemon.New(deps, h.cfg)
		Expect(err).NotTo(HaveOccurred())
		return d
	}

	DescribeTable("says whether its live listing shows the session a request asks about, and nothing else of it",
		func(ctx SpecContext, asked string, readErr error, want daemon.LiveStatus) {
			got := statusWith(ctx, listing(readErr), daemon.StatusBody{InListing: asked})

			Expect(got.Live).To(Equal(want))
		},
		Entry("a session it shows", s2, nil, daemon.LiveStatus{Read: true, Interactive: 1, Asked: true, Listed: true}),
		Entry("a session it does not show", s1, nil, daemon.LiveStatus{Read: true, Interactive: 1, Asked: true}),
		Entry("no session asked about", "", nil, daemon.LiveStatus{Read: true, Interactive: 1}),
		Entry("an id no session can have is answered as not asked", s2+"\n", nil,
			daemon.LiveStatus{Read: true, Interactive: 1}),
		Entry("a listing it cannot read answers nothing", s2, errors.New("claude: not found"), daemon.LiveStatus{}),
	)

	It("leaves the rest of the answer as a request that asks about no session gets it", func(ctx SpecContext) {
		d := listing(nil)

		plain := statusOf(ctx, d)
		asked := statusWith(ctx, d, daemon.StatusBody{InListing: s1})

		asked.Live.Asked = false
		Expect(asked).To(Equal(plain))
	})

	It("reports the state directory it holds, and none when it was given none", func(ctx SpecContext) {
		deps := h.deps()
		deps.StateDir = "/home/me/.local/state/claude-notify-work"
		d, err := daemon.New(deps, h.cfg)
		Expect(err).NotTo(HaveOccurred())

		Expect(statusOf(ctx, d).StateDir).To(Equal("/home/me/.local/state/claude-notify-work"))
		Expect(statusOf(ctx, h.d).StateDir).To(BeEmpty())
	})
})
