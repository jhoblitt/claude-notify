// Package policy decides, for each fact the differ produced, whether it
// wakes the subscribed session, waits for the session's next turn, or is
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
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// Config is the lists the top-level keys give github.com, and the wake
// budgets.
type Config struct {
	TrustedRepos []string // "owner" or "owner/name"
	WakeLogins   []string // wake-eligible in every repository
	BotLogins    []string // automation accounts GitHub does not type as bots
	// WakeAssociations lists the author associations that make an author
	// wake-eligible in every repository, with AnyAccount and AnyBot, as
	// ParseWakeList returns them. Empty, only the WakeLogins wake.
	WakeAssociations []string
	Budgets          Budgets
}

// Budgets limits how often wakes reach sessions. A zero field takes its
// value from DefaultBudgets; a negative one fails Validate.
type Budgets struct {
	// ThreadPerHour counts each session's wakes on a thread apart, so one
	// subscriber's wakes spend none of another's.
	ThreadPerHour  int
	SessionPerHour int
	SessionPerDay  int
	// ExemptWindow: a session's first closed, merged or reopened fact on a
	// thread in any window this long is exempt from the two hourly budgets.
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

// Host is one host's rules: its declaration and the lists that configure
// it.
type Host struct {
	Name   string // compared without regard to case
	Web    string // the host's web base, never empty
	Legacy bool   // github.com, whose wake list WakeAssociations reports
	Decl   forge.Declaration
	// TrustedPaths are trusted with every path below them.
	TrustedPaths, WakeLogins, BotLogins []string
	// WakeList holds standings Decl declares, AnyAccount and AnyBot, as
	// ParseWakeList returns them.
	WakeList []string
}

// HostFromConfig returns the legacy host name, whose lists are cfg's.
func HostFromConfig(name, web string, decl forge.Declaration, cfg Config) Host {
	return Host{
		Name: name, Web: web, Legacy: true, Decl: decl,
		TrustedPaths: cfg.TrustedRepos, WakeLogins: cfg.WakeLogins, BotLogins: cfg.BotLogins,
		WakeList: cfg.WakeAssociations,
	}
}

// DefaultHost returns the host name with decl's default wake list and no
// other list.
func DefaultHost(name, web string, decl forge.Declaration) Host {
	return Host{Name: name, Web: web, Decl: decl, WakeList: slices.Clone(decl.DefaultWake)}
}

// hostRules is one host of a Policy. All but viewer is fixed in New;
// Policy.mu guards viewer.
type hostRules struct {
	Host
	viewer string
}

// Policy applies each host's rules for the account on that host. It is
// safe for concurrent use.
type Policy struct {
	hosts   []*hostRules
	budgets Budgets
	finder  CommitFinder
	// unconfigured is the declaration of a host not in hosts.
	unconfigured forge.Declaration

	mu sync.Mutex
	// pushes holds when each author was last reported able to push to a
	// path on a host that declares forge.Access, keyed by the host's name
	// as hosts holds it and the path and login in lower case.
	pushes   map[pushKey]time.Time
	sessions map[string][]wake
	threads  map[registry.WakeKey][]time.Time
	exempt   map[registry.WakeKey]time.Time
}

type pushKey struct{ host, path, login string }

// New returns a Policy over hosts, with no account on any of them until
// SetViewer. finder is consulted only for ordinary pushes.
func New(hosts []Host, budgets Budgets, finder CommitFinder) *Policy {
	rules := make([]*hostRules, len(hosts))
	for i := range hosts {
		h := hosts[i]
		h.TrustedPaths = slices.Clone(h.TrustedPaths)
		h.WakeLogins = slices.Clone(h.WakeLogins)
		h.BotLogins = slices.Clone(h.BotLogins)
		h.WakeList = slices.Clone(h.WakeList)
		rules[i] = &hostRules{Host: h}
	}
	return &Policy{
		hosts:        rules,
		budgets:      budgets.withDefaults(),
		finder:       finder,
		unconfigured: forge.Unconfigured(),
		pushes:       map[pushKey]time.Time{},
		sessions:     map[string][]wake{},
		threads:      map[registry.WakeKey][]time.Time{},
		exempt:       map[registry.WakeKey]time.Time{},
	}
}

// host returns the host named name, without regard to case; nil when the
// policy has none.
func (p *Policy) host(name string) *hostRules {
	for _, h := range p.hosts {
		if strings.EqualFold(h.Name, name) {
			return h
		}
	}
	return nil
}

// declOf returns h's declaration, or the unconfigured one for nil.
func (p *Policy) declOf(h *hostRules) *forge.Declaration {
	if h == nil {
		return &p.unconfigured
	}
	return &h.Decl
}

// SetViewer records login as the account on host; a host not in the
// policy is ignored.
func (p *Policy) SetViewer(host, login string) {
	h := p.host(host)
	if h == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	h.viewer = login
}

// viewerOf returns the account on h, empty when unknown.
func (p *Policy) viewerOf(h *hostRules) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return h.viewer
}

// Trusted reports whether path is trusted on host: its first segment is
// the account's own namespace there, or it is one of the host's trusted
// paths or below one. Names compare case-insensitively.
func (p *Policy) Trusted(host, path string) bool {
	h := p.host(host)
	if h == nil {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	if first == "" {
		return false
	}
	if v := p.viewerOf(h); v != "" && strings.EqualFold(first, v) {
		return true
	}
	return slices.ContainsFunc(h.TrustedPaths, func(t string) bool { return within(path, t) })
}

// within reports whether path is entry or below it, comparing whole
// segments without regard to case.
func within(path, entry string) bool {
	ps, es := strings.Split(path, "/"), strings.Split(entry, "/")
	if len(es) > len(ps) {
		return false
	}
	for i, e := range es {
		if !strings.EqualFold(e, ps[i]) {
			return false
		}
	}
	return true
}

// WakeAssociations returns the legacy host's wake list, never nil, and
// empty with no legacy host.
func (p *Policy) WakeAssociations() []string {
	out := []string{}
	for _, h := range p.hosts {
		if h.Legacy {
			return append(out, h.WakeList...)
		}
	}
	return out
}

// Wording returns the declaration and web base of the host named host,
// without regard to case; ok is false, with forge.Unconfigured(), for a host
// the policy does not have.
func (p *Policy) Wording(host string) (decl forge.Declaration, web string, ok bool) {
	h := p.host(host)
	if h == nil {
		return forge.Unconfigured(), "", false
	}
	return h.Decl, h.Web, true
}

// Providers returns the declaration of each provider that reads one of the
// policy's hosts, once, in the order of the provider's first host.
func (p *Policy) Providers() []forge.Declaration {
	var out []forge.Declaration
	for _, h := range p.hosts {
		if !slices.ContainsFunc(out, func(d forge.Declaration) bool { return d.Name == h.Decl.Name }) {
			out = append(out, h.Decl)
		}
	}
	return out
}

// listed reports whether login is in logins.
func listed(logins []string, login string) bool {
	return login != "" && slices.ContainsFunc(logins, func(l string) bool {
		return strings.EqualFold(l, login)
	})
}
