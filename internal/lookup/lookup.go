// Package lookup reads, from the sessions' own transcripts, which pull
// requests each live Claude Code session links and which of them it
// created. It is the daemon's only use of the transcripts, and it passes on
// nothing else from them.
package lookup

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/jhoblitt/claude-pr/sessions"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// host is the only host claude-pr recognizes a created pull request on, and
// the only one a link is taken for.
const host = "github.com"

// Transcripts reads the transcripts under a fixed set of Claude Code
// projects directories, one read at a time.
type Transcripts struct {
	roots []string

	mu sync.Mutex
	// cur is the read under way, which every caller waits on; nil when none
	// is.
	cur *read
	// waiting counts the calls waiting on a read; only the package's specs
	// read it.
	waiting int
}

// read is one listing of the sessions: done is closed once out and err are
// set.
type read struct {
	done chan struct{}
	out  map[string][]Reference
	err  error
}

// Reference is a GitHub pull request a session's transcript links, in the
// transcript's own spelling and unvalidated.
type Reference struct {
	Ref forge.ThreadRef
	// Created is set when the session created it: one of its gh pr create
	// calls printed its URL.
	Created bool
}

// Roots returns the projects directories of the Claude Code configuration
// this process sees: $CLAUDE_CONFIG_DIR/projects when the variable is set,
// else ~/.claude/projects, leaving out one that does not exist.
func Roots() []string {
	return sessions.Roots()
}

// New returns a reader of the transcripts under roots.
func New(roots []string) *Transcripts {
	return &Transcripts{roots: roots}
}

// Linked returns, by session id, the GitHub pull requests each live
// session's transcript links, those it created marked, from one read of the
// transcripts; a session that links none is left out, and so are exited
// sessions, GitLab merge requests and links to any other host. When a
// directory could not be read the error says so, and what could be read is
// returned with it.
//
// The files cannot be read under a context, so when ctx ends first Linked
// returns its error and the read carries on; a call made while it does waits
// for it rather than starting another. The map returned is shared between
// the callers of one read and must not be changed.
func (t *Transcripts) Linked(ctx context.Context) (map[string][]Reference, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("listing sessions: %w", err)
	}
	t.mu.Lock()
	r := t.cur
	if r == nil {
		r = &read{done: make(chan struct{})}
		t.cur = r
		go t.list(r)
	}
	t.waiting++
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.waiting--
		t.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("listing sessions: %w", ctx.Err())
	case <-r.done:
		return r.out, r.err
	}
}

// list fills r from the transcripts and ends it.
func (t *Transcripts) list(r *read) {
	entries, err := sessions.List(t.roots, false)
	out := map[string][]Reference{}
	for _, e := range entries {
		for _, pr := range e.PRs {
			if onGitHub(pr) {
				out[e.ID] = append(out[e.ID], Reference{
					Ref:     forge.ThreadRef{Host: host, Repo: pr.Repo, Number: pr.Number},
					Created: pr.Created,
				})
			}
		}
	}
	r.out = out
	if err != nil {
		r.err = fmt.Errorf("listing sessions: %w", err)
	}
	t.mu.Lock()
	t.cur = nil
	t.mu.Unlock()
	close(r.done)
}

// onGitHub reports whether pr is a pull request on github.com: its recorded
// URL, when the transcript has one, is on that host.
func onGitHub(pr sessions.PRRef) bool {
	if pr.URL == "" {
		return true
	}
	u, err := url.Parse(pr.URL)
	return err == nil && strings.EqualFold(u.Hostname(), host) && !pr.IsGitLab()
}
