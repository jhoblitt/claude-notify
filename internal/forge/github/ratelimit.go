package github

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// The longest hold, and the hold after the first of a run of rate-limited
// answers that name no time, doubled for each one after it.
const (
	maxHold   = time.Hour
	firstHold = time.Minute
)

// errHeld is the cause of an advisory read not made while advisory reads
// are held after a rate limit, or not made after one in the same call.
var errHeld = errors.New("advisory reads are held after a rate limit")

// errBelowFloor is the cause of an advisory read not made while the REST
// budget is below the client's floor.
var errBelowFloor = errors.New("the rest budget is below the floor")

// rateHeader is what an answer's header, read at now, says of GitHub's REST
// limits: the requests remaining; when they reset, at most maxHold from now
// (zero when not given); whether it has a retry-after; and the wait that
// retry-after asks for, at most maxHold, when it can be read.
type rateHeader struct {
	remaining                       int
	reset                           time.Time
	retry                           time.Duration
	hasRemaining, hasRetry, retryOK bool
}

// readRateHeader reads h's x-ratelimit-remaining, x-ratelimit-reset and
// retry-after at now, ignoring a remaining or a reset that is not a
// non-negative integer, and a reset of zero. A reset more than maxHold
// ahead, GitHub's window, is taken as maxHold ahead: no later answer
// replaces a REST budget below the floor, since none is asked for.
func readRateHeader(h http.Header, now time.Time) rateHeader {
	var r rateHeader
	if n, err := strconv.Atoi(h.Get("X-Ratelimit-Remaining")); err == nil && n >= 0 {
		r.remaining, r.hasRemaining = n, true
	}
	if n, err := strconv.ParseInt(h.Get("X-Ratelimit-Reset"), 10, 64); err == nil && n > 0 {
		r.reset = now.Add(maxHold).UTC()
		if n < r.reset.Unix() {
			r.reset = time.Unix(n, 0).UTC()
		}
	}
	r.hasRetry = len(h.Values("Retry-After")) > 0
	r.retry, r.retryOK = retryAfter(h.Get("Retry-After"), now)
	return r
}

// retryAfter reads v, a retry-after, as a number of seconds or an HTTP date,
// and returns the wait from now it asks for, never below zero nor above
// maxHold; ok is false when v is neither, a negative number included.
func retryAfter(v string, now time.Time) (wait time.Duration, ok bool) {
	if n, err := strconv.ParseInt(v, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		if n < 0 {
			return 0, false
		}
		return time.Duration(min(n, int64(maxHold/time.Second))) * time.Second, true
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	return min(max(at.Sub(now), 0), maxHold), true
}

// noteAnswer takes what an advisory answer of status, with header h, says
// of GitHub's REST budget and limits: the remaining requests and their
// reset, when it gives both, become the client's REST budget; a 429, or a
// 403 with retry-after or no requests remaining, holds advisory reads
// (hold), never ending a hold already in force sooner, and is reported
// limited; a 200 or 304 ends a run of rate-limited answers. An answer that
// never came, status 0, changes nothing.
func (c *Client) noteAnswer(status int, h http.Header) (limited bool) {
	if status == 0 {
		return false
	}
	now := c.now()
	r := readRateHeader(h, now)
	limited = status == http.StatusTooManyRequests ||
		status == http.StatusForbidden && (r.hasRetry || r.hasRemaining && r.remaining == 0)

	c.mu.Lock()
	defer c.mu.Unlock()
	if r.hasRemaining && !r.reset.IsZero() {
		c.rest = forge.Budget{Remaining: r.remaining, ResetAt: r.reset}
	}
	switch {
	case limited:
		c.limited++
		if until := now.Add(c.hold(now, r)); until.After(c.heldUntil) {
			c.heldUntil = until
		}
	case status == http.StatusOK || status == http.StatusNotModified:
		c.limited = 0
	}
	return limited
}

// hold is how long a rate-limited answer whose header says r holds advisory
// reads from now: retry-after when it can be read; else, with no requests
// remaining, until the reset when it is ahead; else firstHold doubled for
// each rate-limited answer in a row before this one; never more than
// maxHold. c.mu is held.
func (c *Client) hold(now time.Time, r rateHeader) time.Duration {
	switch {
	case r.retryOK:
		return r.retry
	case r.hasRemaining && r.remaining == 0 && r.reset.After(now):
		return min(r.reset.Sub(now), maxHold)
	}
	return min(firstHold<<min(c.limited-1, 6), maxHold)
}

// held reports whether advisory reads are held now.
func (c *Client) held() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Before(c.heldUntil)
}

// restAhead returns the REST budget, and whether its reset is still ahead.
// c.mu is held.
func (c *Client) restAhead() (forge.Budget, bool) {
	return c.rest, c.now().Before(c.rest.ResetAt)
}

// belowFloor reports whether the REST budget, its reset ahead, is below the
// client's floor.
func (c *Client) belowFloor() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	rest, ok := c.restAhead()
	return ok && rest.Remaining < c.floor
}

// lower returns graphQL, the budget a detection query reported, or the REST
// budget when its reset is ahead and it is lower.
func (c *Client) lower(graphQL forge.Budget) forge.Budget {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rest, ok := c.restAhead(); ok && rest.Remaining < graphQL.Remaining {
		return rest
	}
	return graphQL
}
