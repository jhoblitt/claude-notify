package forge

import (
	"context"
	"strings"
	"time"
	"unicode"
)

//go:generate go tool counterfeiter -generate

// TokenSource supplies the token each request is sent with.
//
//counterfeiter:generate . TokenSource
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// CommandRunner runs a program and returns its standard output.
//
//counterfeiter:generate . CommandRunner
type CommandRunner interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

// maxToken is the longest token ValidToken accepts, in bytes.
const maxToken = 4096

// ValidToken reports whether s can be a token: 1 to 4096 bytes with no
// whitespace or control character.
func ValidToken(s string) bool {
	return s != "" && len(s) <= maxToken &&
		!strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// CachedToken returns a TokenSource that keeps the token src returns for ttl
// from when src returned it, reading the time from now. A failure is
// returned as src's error and not kept, so the next call asks src again.
// Callers that arrive while src is being asked wait their turn: a success is
// shared with them, a failure is not, so after one each waiting caller asks
// src in turn.
func CachedToken(src TokenSource, ttl time.Duration, now func() time.Time) TokenSource {
	return &cachedToken{src: src, ttl: ttl, now: now, turn: make(chan struct{}, 1)}
}

type cachedToken struct {
	src TokenSource
	ttl time.Duration
	now func() time.Time

	// turn is held by the one caller that reads or asks src; a channel
	// rather than a mutex so a waiting caller honors its context.
	turn  chan struct{}
	token string
	got   time.Time
}

func (c *cachedToken) Token(ctx context.Context) (string, error) {
	select {
	case c.turn <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-c.turn }()

	if c.token != "" && c.now().Sub(c.got) < c.ttl {
		return c.token, nil
	}
	token, err := c.src.Token(ctx)
	if err != nil {
		return "", err
	}
	c.token, c.got = token, c.now()
	return token, nil
}
