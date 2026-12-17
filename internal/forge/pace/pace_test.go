package pace_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge/pace"
)

// fakeClock is a clock a spec advances by hand. Waiting counts the timers
// not yet fired that were asked for a given duration, so a spec can see a
// request waiting without counting the per-request bounds of earlier ones.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
}

type fakeTimer struct {
	at time.Time
	d  time.Duration
	ch chan time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, fakeTimer{at: c.now.Add(d), d: d, ch: ch})
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	pending := c.timers[:0]
	for _, t := range c.timers {
		if t.at.After(c.now) {
			pending = append(pending, t)
			continue
		}
		t.ch <- c.now
	}
	c.timers = pending
}

func (c *fakeClock) Waiting(d time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if t.d == d {
			n++
		}
	}
	return n
}

// host is a local server that counts the requests it was sent and answers
// each with the spec's handler, 200 until a spec sets one.
type host struct {
	srv     *httptest.Server
	count   atomic.Int32
	mu      sync.Mutex
	handler http.HandlerFunc
}

func newHost() *host {
	h := &host{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.count.Add(1)
		h.mu.Lock()
		handler := h.handler
		h.mu.Unlock()
		if handler == nil {
			w.WriteHeader(http.StatusOK)
			return
		}
		handler(w, r)
	}))
	DeferCleanup(h.srv.Close)
	return h
}

func (h *host) answer(f http.HandlerFunc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handler = f
}

func (h *host) started() int32 { return h.count.Load() }

// stall returns a handler that answers 200 only once release is closed,
// and a release that DeferCleanup closes before the server is closed.
func stall() (http.HandlerFunc, chan struct{}) {
	release := make(chan struct{})
	DeferCleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}, release
}

// tooMany answers as the disposable GitLab's throttle did: 429, a plain
// "Retry later" body and RateLimit headers, which the limiter must ignore.
func tooMany(retryAfter string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("RateLimit-Name", "throttle_authenticated_api")
		w.Header().Set("RateLimit-Limit", "3")
		w.Header().Set("RateLimit-Remaining", "0")
		w.Header().Set("RateLimit-Reset", "1797352080")
		w.Header().Set("RateLimit-ResetTime", "Tue, 15 Dec 2026 16:28:00 GMT")
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, "Retry later\n")
	}
}

type result struct {
	status int
	err    error
}

func get(ctx context.Context, c *http.Client, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, errors.Join(err, resp.Body.Close())
}

func getAsync(ctx context.Context, c *http.Client, url string) <-chan result {
	done := make(chan result, 1)
	go func() {
		status, err := get(ctx, c, url)
		done <- result{status, err}
	}()
	return done
}

func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

var _ = Describe("Limiter", func() {
	const (
		poll    = 10 * time.Millisecond
		settle  = 200 * time.Millisecond
		timeout = 5 * time.Second
		// unbounded is a per-request bound no spec reaches unless it means to.
		unbounded = 24 * time.Hour
	)

	var (
		clk *fakeClock
		h   *host
		t0  time.Time
	)

	BeforeEach(func() {
		// Real time, to the second: a context deadline is compared with the
		// limiter's clock, and Retry-After dates carry whole seconds.
		t0 = time.Now().Truncate(time.Second)
		clk = &fakeClock{now: t0}
		h = newHost()
	})

	newLimiter := func(perMinute int) *pace.Limiter {
		return pace.New(perMinute, pace.WithClock(clk.Now, clk.After))
	}

	clientOf := func(l *pace.Limiter, perRequest time.Duration) *http.Client {
		return &http.Client{Transport: l.Transport(h.srv.Client().Transport, perRequest)}
	}

	It("starts 60 a minute, and the 61st once the first has left the window", func(ctx SpecContext) {
		l := newLimiter(60)
		Expect(l.PerMinute()).To(Equal(60))
		c := clientOf(l, unbounded)

		Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusOK))
		clk.Advance(10 * time.Second)
		for range 59 {
			Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusOK))
		}

		done := getAsync(ctx, c, h.srv.URL)
		Eventually(func() int { return clk.Waiting(50 * time.Second) }).
			WithTimeout(timeout).WithPolling(poll).Should(Equal(1))
		clk.Advance(49 * time.Second)
		Consistently(h.started).WithTimeout(settle).WithPolling(poll).Should(Equal(int32(60)))

		clk.Advance(time.Second)
		Eventually(done).WithTimeout(timeout).WithPolling(poll).Should(Receive(Equal(result{status: http.StatusOK})))
		Expect(h.started()).To(Equal(int32(61)))
	})

	It("starts exactly as many concurrent requests as it has slots", func(ctx SpecContext) {
		c := clientOf(newLimiter(5), unbounded)
		reqCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		var results []<-chan result
		for range 10 {
			results = append(results, getAsync(reqCtx, c, h.srv.URL))
		}
		Eventually(func() int { return clk.Waiting(time.Minute) }).
			WithTimeout(timeout).WithPolling(poll).Should(Equal(5))
		Eventually(h.started).WithTimeout(timeout).WithPolling(poll).Should(Equal(int32(5)))
		Consistently(h.started).WithTimeout(settle).WithPolling(poll).Should(Equal(int32(5)))

		cancel()
		var ok, canceled int
		for _, done := range results {
			var r result
			Eventually(done).WithTimeout(timeout).WithPolling(poll).Should(Receive(&r))
			if r.err == nil {
				ok++
				continue
			}
			Expect(r.err).To(MatchError(context.Canceled))
			canceled++
		}
		Expect([]int{ok, canceled}).To(Equal([]int{5, 5}), "started, canceled")
		Expect(h.started()).To(Equal(int32(5)))
	})

	It("returns the context's error when it is canceled while waiting", func(ctx SpecContext) {
		c := clientOf(newLimiter(1), unbounded)
		Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusOK))

		reqCtx, cancel := context.WithCancel(ctx)
		done := getAsync(reqCtx, c, h.srv.URL)
		Eventually(func() int { return clk.Waiting(time.Minute) }).
			WithTimeout(timeout).WithPolling(poll).Should(Equal(1))
		cancel()

		var r result
		Eventually(done).WithTimeout(timeout).WithPolling(poll).Should(Receive(&r))
		Expect(r.err).To(MatchError(context.Canceled))
		Expect(h.started()).To(Equal(int32(1)))
	})

	It("fails at once with ErrNoSlot, naming the next slot, when the deadline comes first", func(ctx SpecContext) {
		c := clientOf(newLimiter(1), unbounded)
		Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusOK))

		reqCtx, cancel := context.WithDeadline(ctx, t0.Add(30*time.Second))
		defer cancel()
		_, err := get(reqCtx, c, h.srv.URL)

		Expect(err).To(MatchError(pace.ErrNoSlot))
		Expect(err.Error()).To(ContainSubstring(rfc3339(t0.Add(time.Minute))))
		Expect(clk.Waiting(time.Minute)).To(BeZero())
		Expect(h.started()).To(Equal(int32(1)))
	})

	DescribeTable("a 429 holds the host for its Retry-After, failing every request with ErrHeldBack",
		func(ctx SpecContext, retryAfter func(now time.Time) string, hold time.Duration) {
			l := newLimiter(60)
			c := clientOf(l, unbounded)
			h.answer(tooMany(retryAfter(t0)))

			Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusTooManyRequests))
			until := t0.Add(hold)
			Expect(l.HeldUntil()).To(BeTemporally("==", until))

			h.answer(nil)
			clk.Advance(hold - time.Second)
			_, err := get(ctx, c, h.srv.URL)
			Expect(err).To(MatchError(pace.ErrHeldBack))
			Expect(err.Error()).To(ContainSubstring(rfc3339(until)))
			Expect(h.started()).To(Equal(int32(1)))

			clk.Advance(time.Second)
			Expect(l.HeldUntil()).To(BeZero())
			Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusOK))
		},
		Entry("whole seconds", func(time.Time) string { return "120" }, 120*time.Second),
		Entry("as the disposable GitLab sent it", func(time.Time) string { return "34" }, 34*time.Second),
		Entry("an HTTP date", func(now time.Time) string {
			return now.Add(5 * time.Minute).UTC().Format(http.TimeFormat)
		}, 5*time.Minute),
		Entry("an HTTP date already past", func(now time.Time) string {
			return now.Add(-time.Minute).UTC().Format(http.TimeFormat)
		}, time.Minute),
		Entry("absent", func(time.Time) string { return "" }, time.Minute),
		Entry("unreadable", func(time.Time) string { return "abc" }, time.Minute),
		Entry("zero", func(time.Time) string { return "0" }, time.Minute),
		Entry("negative", func(time.Time) string { return "-5" }, time.Minute),
		Entry("negative beyond what seconds can hold", func(time.Time) string { return "-10000000000" }, time.Minute),
		Entry("negative beyond any integer",
			func(time.Time) string { return "-99999999999999999999" }, time.Minute),
		Entry("a day, capped at an hour", func(time.Time) string { return "86400" }, time.Hour),
		Entry("too large for any integer, capped at an hour",
			func(time.Time) string { return "99999999999999999999999" }, time.Hour),
	)

	DescribeTable("a later 429 only extends the hold",
		func(ctx SpecContext, first, second string, want time.Duration) {
			l := newLimiter(60)
			c := clientOf(l, unbounded)
			releaseFirst, releaseSecond := make(chan struct{}), make(chan struct{})
			h.answer(func(w http.ResponseWriter, r *http.Request) {
				retryAfter, release := second, releaseSecond
				if r.URL.Path == "/first" {
					retryAfter, release = first, releaseFirst
				}
				select {
				case <-release:
					tooMany(retryAfter)(w, r)
				case <-r.Context().Done():
				}
			})

			doneFirst := getAsync(ctx, c, h.srv.URL+"/first")
			doneSecond := getAsync(ctx, c, h.srv.URL+"/second")
			Eventually(h.started).WithTimeout(timeout).WithPolling(poll).Should(Equal(int32(2)))

			close(releaseFirst)
			Eventually(doneFirst).WithTimeout(timeout).WithPolling(poll).
				Should(Receive(Equal(result{status: http.StatusTooManyRequests})))
			close(releaseSecond)
			Eventually(doneSecond).WithTimeout(timeout).WithPolling(poll).
				Should(Receive(Equal(result{status: http.StatusTooManyRequests})))

			Expect(l.HeldUntil()).To(BeTemporally("==", t0.Add(want)))
		},
		Entry("a longer one extends it", "30", "120", 120*time.Second),
		Entry("a shorter one does not shorten it", "120", "30", 120*time.Second),
	)

	It("holds nothing for a 500, even with a Retry-After", func(ctx SpecContext) {
		l := newLimiter(60)
		c := clientOf(l, unbounded)
		h.answer(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusInternalServerError)
		})

		Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusInternalServerError))
		Expect(l.HeldUntil()).To(BeZero())
		Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusInternalServerError))
		Expect(h.started()).To(Equal(int32(2)))
	})

	It("does not count a request's wait for a slot against its bound", func(ctx SpecContext) {
		c := clientOf(newLimiter(1), 30*time.Second)
		Expect(get(ctx, c, h.srv.URL)).To(Equal(http.StatusOK))
		handler, release := stall()
		h.answer(handler)

		clk.Advance(10 * time.Second)
		done := getAsync(ctx, c, h.srv.URL)
		Eventually(func() int { return clk.Waiting(50 * time.Second) }).
			WithTimeout(timeout).WithPolling(poll).Should(Equal(1))
		clk.Advance(50 * time.Second)
		Eventually(h.started).WithTimeout(timeout).WithPolling(poll).Should(Equal(int32(2)))

		clk.Advance(29 * time.Second)
		Consistently(done).WithTimeout(settle).WithPolling(poll).ShouldNot(Receive())
		close(release)
		Eventually(done).WithTimeout(timeout).WithPolling(poll).Should(Receive(Equal(result{status: http.StatusOK})))
	})

	It("cuts a started request that stalls past its bound", func(ctx SpecContext) {
		c := clientOf(newLimiter(60), 30*time.Second)
		handler, _ := stall()
		h.answer(handler)

		done := getAsync(ctx, c, h.srv.URL)
		Eventually(h.started).WithTimeout(timeout).WithPolling(poll).Should(Equal(int32(1)))
		clk.Advance(30 * time.Second)

		var r result
		Eventually(done).WithTimeout(timeout).WithPolling(poll).Should(Receive(&r))
		Expect(r.err).To(MatchError(context.DeadlineExceeded))
	})

	It("cuts a response whose body stalls past the bound", func(ctx SpecContext) {
		c := clientOf(newLimiter(60), 30*time.Second)
		release := make(chan struct{})
		DeferCleanup(func() { close(release) })
		h.answer(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "part")
			Expect(http.NewResponseController(w).Flush()).To(Succeed())
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.srv.URL, nil)
		Expect(err).NotTo(HaveOccurred())
		resp, err := c.Do(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.StatusCode).To(Equal(http.StatusOK))

		read := make(chan error, 1)
		go func() {
			_, err := io.ReadAll(resp.Body)
			read <- err
		}()
		Consistently(read).WithTimeout(settle).WithPolling(poll).ShouldNot(Receive())
		clk.Advance(30 * time.Second)

		var readErr error
		Eventually(read).WithTimeout(timeout).WithPolling(poll).Should(Receive(&readErr))
		Expect(readErr).To(MatchError(context.DeadlineExceeded))
		Expect(resp.Body.Close()).To(Succeed())
	})
})
