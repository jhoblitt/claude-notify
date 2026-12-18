package pace_test

import (
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge/pace"
)

var _ = Describe("HoldUntil", func() {
	var (
		clk *fakeClock
		t0  time.Time
		l   *pace.Limiter
	)

	BeforeEach(func() {
		t0 = time.Now().Truncate(time.Second)
		clk = &fakeClock{now: t0}
		l = pace.New(60, pace.WithClock(clk.Now, clk.After))
	})

	It("holds the host until a time still to come, refusing every request as a 429's hold does", func(ctx SpecContext) {
		h := newHost()
		c := &http.Client{Transport: l.Transport(h.srv.Client().Transport, time.Hour)}

		l.HoldUntil(t0.Add(10 * time.Minute))

		Expect(l.HeldUntil()).To(Equal(t0.Add(10 * time.Minute)))
		_, err := get(ctx, c, h.srv.URL)
		Expect(err).To(MatchError(pace.ErrHeldBack))
		Expect(h.started()).To(BeZero())
		clk.Advance(10 * time.Minute)
		Expect(l.HeldUntil()).To(BeZero())
		Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusOK))
	})

	It("does nothing for a time already past", func() {
		l.HoldUntil(t0)
		l.HoldUntil(t0.Add(-time.Minute))

		Expect(l.HeldUntil()).To(BeZero())
	})

	It("holds no longer than a 429 can, an hour from now", func() {
		l.HoldUntil(t0.Add(48 * time.Hour))

		Expect(l.HeldUntil()).To(Equal(t0.Add(time.Hour)))
	})

	It("leaves a longer hold as it is", func() {
		l.HoldUntil(t0.Add(30 * time.Minute))
		l.HoldUntil(t0.Add(10 * time.Minute))

		Expect(l.HeldUntil()).To(Equal(t0.Add(30 * time.Minute)))
	})
})
