// Package policy decides, for each fact the differ produced, whether it
// wakes the owning session, waits for the session's next turn, or is
// dropped as the session's own echo, and it keeps the wake budgets. Its
// only I/O is through CommitFinder; it reads no clock.
package policy

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Config is what the developer lists.
type Config struct {
	TrustedRepos []string // "owner" or "owner/name"
	WakeLogins   []string // wake-eligible in every repository
	BotLogins    []string // automation accounts GitHub does not type as bots
	// WakeAssociations lists, in upper case, the author associations that
	// make an author wake-eligible in every repository, with AnyAccount and
	// AnyBot; ParseWakeAssociations checks a list. Push access counts as
	// COLLABORATOR. Empty, only the WakeLogins wake.
	WakeAssociations []string
	Budgets          Budgets
}

// Budgets limits how often wakes reach sessions. A zero field takes its
// value from DefaultBudgets; a negative one fails Validate.
type Budgets struct {
	ThreadPerHour  int
	SessionPerHour int
	SessionPerDay  int
	// ExemptWindow: the first closed, merged or reopened fact per thread in
	// any window this long is exempt from the two hourly budgets.
	ExemptWindow time.Duration
}

// DefaultBudgets returns the starting budgets.
func DefaultBudgets() Budgets {
	return Budgets{
		ThreadPerHour:  4,
		SessionPerHour: 12,
		SessionPerDay:  60,
		ExemptWindow:   6 * time.Hour,
	}
}

// ErrInvalidBudget reports a budget that cannot be applied.
var ErrInvalidBudget = errors.New("invalid budget")

// Validate rejects negative budgets: a negative count would refuse every
// wake, and a negative exempt window would exempt every state change.
func (b Budgets) Validate() error {
	for _, f := range []struct {
		name string
		val  int64
	}{
		{"thread per hour", int64(b.ThreadPerHour)},
		{"session per hour", int64(b.SessionPerHour)},
		{"session per day", int64(b.SessionPerDay)},
		{"exempt window", int64(b.ExemptWindow)},
	} {
		if f.val < 0 {
			return fmt.Errorf("%w: %s is negative", ErrInvalidBudget, f.name)
		}
	}
	return nil
}

func (b Budgets) withDefaults() Budgets {
	d := DefaultBudgets()
	if b.ThreadPerHour == 0 {
		b.ThreadPerHour = d.ThreadPerHour
	}
	if b.SessionPerHour == 0 {
		b.SessionPerHour = d.SessionPerHour
	}
	if b.SessionPerDay == 0 {
		b.SessionPerDay = d.SessionPerDay
	}
	if b.ExemptWindow == 0 {
		b.ExemptWindow = d.ExemptWindow
	}
	return b
}

// Policy applies Config for one GitHub account. It is safe for concurrent
// use.
type Policy struct {
	cfg    Config
	viewer string
	finder CommitFinder

	mu sync.Mutex
	// pushes holds when each author was last reported able to push to a
	// repository, keyed in lower case.
	pushes   map[repoLogin]time.Time
	sessions map[string][]wake
	threads  map[forge.ThreadRef][]time.Time
	exempt   map[forge.ThreadRef]time.Time
}

type repoLogin struct{ repo, login string }

// New returns a Policy for the account viewerLogin. finder is consulted
// only for ordinary pushes.
func New(cfg Config, viewerLogin string, finder CommitFinder) *Policy {
	cfg.TrustedRepos = slices.Clone(cfg.TrustedRepos)
	cfg.WakeLogins = slices.Clone(cfg.WakeLogins)
	cfg.BotLogins = slices.Clone(cfg.BotLogins)
	cfg.WakeAssociations = slices.Clone(cfg.WakeAssociations)
	cfg.Budgets = cfg.Budgets.withDefaults()
	return &Policy{
		cfg:      cfg,
		viewer:   viewerLogin,
		finder:   finder,
		pushes:   map[repoLogin]time.Time{},
		sessions: map[string][]wake{},
		threads:  map[forge.ThreadRef][]time.Time{},
		exempt:   map[forge.ThreadRef]time.Time{},
	}
}

// Trusted reports whether repo ("owner/name") is trusted: listed by owner
// or by name, or owned by the account. Names compare case-insensitively,
// as GitHub's do.
func (p *Policy) Trusted(repo string) bool {
	owner, _, _ := strings.Cut(repo, "/")
	if owner == "" {
		return false
	}
	if p.viewer != "" && strings.EqualFold(owner, p.viewer) {
		return true
	}
	return slices.ContainsFunc(p.cfg.TrustedRepos, func(t string) bool {
		return strings.EqualFold(t, owner) || strings.EqualFold(t, repo)
	})
}

// WakeAssociations returns the configured wake-associations list, never
// nil.
func (p *Policy) WakeAssociations() []string {
	return append([]string{}, p.cfg.WakeAssociations...)
}

// listed reports whether login is in logins.
func listed(logins []string, login string) bool {
	return login != "" && slices.ContainsFunc(logins, func(l string) bool {
		return strings.EqualFold(l, login)
	})
}
