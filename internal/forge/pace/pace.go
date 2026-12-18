// Package pace paces the requests sent to a host that reports no rate
// budget, and holds them back after the host answers 429.
package pace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	window = time.Minute
	// defaultHold is the hold for a 429 whose Retry-After is absent,
	// unreadable or not positive; maxHold caps any other.
	defaultHold = time.Minute
	maxHold     = time.Hour
)

var (
	// ErrHeldBack is matched by the error of a request refused because the
	// host answered 429 and its Retry-After has not passed.
	ErrHeldBack = errors.New("the host is held back after a 429")
	// ErrNoSlot is matched by the error of a request refused because its
	// context's deadline comes before the next free slot.
	ErrNoSlot = errors.New("no request slot before the deadline")
)

// Limiter starts at most a fixed number of requests in any minute, counted
// at start, and refuses every request while a 429 holds the host. It is safe
// for concurrent use.
type Limiter struct {
	perMinute int
	now       func() time.Time
	after     func(time.Duration) <-chan time.Time

	mu     sync.Mutex
	starts []time.Time // oldest first, all within the window
	held   time.Time
}

// Option configures a Limiter.
type Option func(*Limiter)

// WithClock makes the Limiter read the time from now and wait through after,
// in place of time.Now and time.After.
func WithClock(now func() time.Time, after func(time.Duration) <-chan time.Time) Option {
	return func(l *Limiter) {
		l.now = now
		l.after = after
	}
}

// New returns a Limiter that starts at most perMinute requests in any 60
// seconds. It panics when perMinute is not positive.
func New(perMinute int, opts ...Option) *Limiter {
	if perMinute < 1 {
		panic(fmt.Sprintf("pace: %d requests a minute", perMinute))
	}
	l := &Limiter{perMinute: perMinute, now: time.Now, after: time.After}
	for _, o := range opts {
		o(l)
	}
	return l
}

// PerMinute returns how many requests the Limiter starts in any minute.
func (l *Limiter) PerMinute() int { return l.perMinute }

// HeldUntil returns when the hold a 429 set ends, or the zero time when the
// host is not held.
func (l *Limiter) HeldUntil() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.now().Before(l.held) {
		return time.Time{}
	}
	return l.held
}

// HoldUntil holds the host until until, as a 429 would, unless until has
// passed or the host is already held for longer; never for more than the
// longest hold a 429 sets, an hour from now.
func (l *Limiter) HoldUntil(until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if until.After(now.Add(maxHold)) {
		until = now.Add(maxHold)
	}
	if until.After(now) && until.After(l.held) {
		l.held = until
	}
}

// Transport returns a RoundTripper that sends each request through next once
// the Limiter gives it a slot, and cuts it, its response body included, when
// it runs longer than perRequest from its start. Waiting for a slot does not
// count against perRequest, which is why a client using it must set no
// Timeout of its own. A 429 holds the host for its Retry-After and is
// returned as it came.
func (l *Limiter) Transport(next http.RoundTripper, perRequest time.Duration) http.RoundTripper {
	return &transport{limiter: l, next: next, perRequest: perRequest}
}

// wait returns once a request may start, recording its start, or with the
// reason it may not: a hold, no slot before ctx's deadline, or ctx's error.
func (l *Limiter) wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		next, err := l.take(ctx)
		if err != nil || next.IsZero() {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-l.after(next.Sub(l.now())):
		}
	}
}

// take records a start and returns the zero time when a slot is free, or
// returns when the next slot frees.
func (l *Limiter) take(ctx context.Context) (time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Before(l.held) {
		return time.Time{}, fmt.Errorf("%w until %s", ErrHeldBack, stamp(l.held))
	}
	aged := 0
	for aged < len(l.starts) && !l.starts[aged].After(now.Add(-window)) {
		aged++
	}
	l.starts = append(l.starts[:0], l.starts[aged:]...)
	if len(l.starts) < l.perMinute {
		l.starts = append(l.starts, now)
		return time.Time{}, nil
	}
	next := l.starts[0].Add(window)
	if deadline, ok := ctx.Deadline(); ok && !deadline.After(next) {
		return time.Time{}, fmt.Errorf("%w: the next is at %s", ErrNoSlot, stamp(next))
	}
	return next, nil
}

// hold holds the host for retryAfter, whole seconds or an HTTP date, unless
// it is already held for longer.
func (l *Limiter) hold(retryAfter string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if until := now.Add(holdFor(retryAfter, now)); until.After(l.held) {
		l.held = until
	}
}

func holdFor(retryAfter string, now time.Time) time.Duration {
	retryAfter = strings.TrimSpace(retryAfter)
	var d time.Duration
	if n, err := strconv.ParseInt(retryAfter, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		// A value beyond any integer saturates either way; neither end may
		// reach the multiply, where it would overflow.
		if n <= 0 {
			return defaultHold
		}
		d = time.Duration(min(n, int64(maxHold/time.Second))) * time.Second
	} else if t, err := http.ParseTime(retryAfter); err == nil {
		d = t.Sub(now)
	}
	if d <= 0 {
		return defaultHold
	}
	return min(d, maxHold)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

type transport struct {
	limiter    *Limiter
	next       http.RoundTripper
	perRequest time.Duration
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.limiter.wait(req.Context()); err != nil {
		// A RoundTripper closes the request's body even when it sends nothing.
		if req.Body != nil {
			err = errors.Join(err, req.Body.Close())
		}
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	expired := t.limiter.after(t.perRequest)
	stop := make(chan struct{})
	tooLong := fmt.Errorf("request ran longer than %s: %w", t.perRequest, context.DeadlineExceeded)
	// Ends when the bound passes, the request's own context ends, or stop
	// closes: on a failed round trip, or when the body is closed.
	go func() {
		select {
		case <-expired:
			cancel(tooLong)
		case <-ctx.Done():
		case <-stop:
		}
	}()
	done := func() {
		close(stop)
		cancel(nil)
	}

	resp, err := t.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		done()
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		t.limiter.hold(resp.Header.Get("Retry-After"))
	}
	resp.Body = &boundBody{ReadCloser: resp.Body, done: sync.OnceFunc(done)}
	return resp, nil
}

// boundBody ends its request's bound when it is closed.
type boundBody struct {
	io.ReadCloser
	done func()
}

func (b *boundBody) Close() error {
	err := b.ReadCloser.Close()
	b.done()
	return err
}
