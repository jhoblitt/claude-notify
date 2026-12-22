package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// ErrInvalidDeps reports Deps the daemon cannot run with.
var ErrInvalidDeps = errors.New("invalid daemon dependencies")

// hostState is one host with its declaration, whether its account has been
// read, and what the last sweep found of it.
type hostState struct {
	Name     string
	Provider forge.Provider
	// Reader is the host's reader behind the boundary; nothing in the
	// daemon reads the one the host was given.
	Reader Forge
	Legacy bool
	// key is Name in lower case.
	key  string
	decl forge.Declaration
	// pace, prepare and memory are the Host's Pace, Prepare and Memory.
	pace    Pacer
	prepare func(ctx context.Context) error
	memory  forge.Memory
	// memoryKept is memory's count of changes at the last write of
	// events.yaml that succeeded; set under d.cycleMu.
	memoryKept uint64
	// log takes the error line of a check of the provider's own that panics.
	log *slog.Logger
	// validRefTold, groupsTold and forkTold are set once a panic of
	// ValidRef, of DerivedGroups or of ForkSubject has been logged at error
	// level since the last sweep began (recoverCheck); Cycle clears them.
	validRefTold, groupsTold, forkTold atomic.Bool

	// d.mu guards account, unavailable, since, outcome, budget, skipped and
	// kinds. account is what the reads that name an account send;
	// unavailable is set, and since holds since when, while the account has
	// not been read; outcome, budget, skipped and kinds are the last sweep's.
	account     string
	unavailable bool
	since       time.Time
	outcome     string
	budget      forge.Budget
	skipped     int
	kinds       []KindStatus

	// skipStreak counts the consecutive sweeps that skipped a due read of
	// the host; only Cycle touches it, under d.cycleMu.
	skipStreak int
}

// newHosts checks hs, reads each provider's declaration, and puts each
// host's reader behind the boundary, which logs to log. A host passed
// Unavailable is unavailable since now, with no account.
func newHosts(hs []Host, log *slog.Logger, now time.Time) ([]*hostState, error) {
	if len(hs) == 0 {
		return nil, fmt.Errorf("no host: %w", ErrInvalidDeps)
	}
	out := make([]*hostState, 0, len(hs))
	legacy := 0
	for i, h := range hs {
		if h.Name == "" || h.Reader == nil || h.Provider == nil {
			return nil, fmt.Errorf("host %d has no name, reader or provider: %w", i, ErrInvalidDeps)
		}
		key := strings.ToLower(h.Name)
		if slices.ContainsFunc(out, func(s *hostState) bool { return s.key == key }) {
			return nil, fmt.Errorf("host %q given twice: %w", h.Name, ErrInvalidDeps)
		}
		if h.Legacy {
			legacy++
		}
		decl := h.Provider.Declaration()
		if err := decl.Validate(); err != nil {
			return nil, fmt.Errorf("host %q: %w: %w", h.Name, ErrInvalidDeps, err)
		}
		s := &hostState{
			Name: h.Name, Provider: h.Provider, Reader: boundary.Wrap(h.Name, decl, h.Reader, log), Legacy: h.Legacy,
			key: key, decl: decl, pace: h.Pace, prepare: h.Prepare, memory: h.Memory, account: h.Account, outcome: SweepNone,
			log: log,
		}
		if h.Unavailable {
			s.account, s.unavailable, s.since = "", true, now
		}
		out = append(out, s)
	}
	if legacy > 1 {
		return nil, fmt.Errorf("%d legacy hosts: %w", legacy, ErrInvalidDeps)
	}
	return out, nil
}

// host returns the host named name, without regard to case; nil when the
// table has none.
func (d *Daemon) host(name string) *hostState {
	for _, h := range d.hosts {
		if strings.EqualFold(h.Name, name) {
			return h
		}
	}
	return nil
}

// legacy returns the legacy host, nil when there is none.
func (d *Daemon) legacy() *hostState {
	for _, h := range d.hosts {
		if h.Legacy {
			return h
		}
	}
	return nil
}

// nodeKey names one thread by its host, in lower case, and its node id,
// which is unique only within a host.
type nodeKey struct{ host, node string }

func keyNode(host, node string) nodeKey { return nodeKey{strings.ToLower(host), node} }

// boundNode is b's thread as a nodeKey.
func boundNode(b *registry.Binding) nodeKey { return keyNode(b.Thread.Host, b.NodeID) }

// changeKind reports whether k is a kind decl names and marks Change, and
// one the registry records commits and a basis on: the only kind automatic
// binding binds as a change.
func changeKind(decl *forge.Declaration, k forge.ThreadKind) bool {
	return slices.ContainsFunc(decl.Kinds, func(x forge.Kind) bool { return x.Kind == k && x.Change }) &&
		registry.Binding{Kind: k, Committed: true}.IsCommitted()
}

// changeKindOf returns the kind changeKind accepts in decl, which a
// declaration with derived subjects or commit reports always has.
func changeKindOf(decl *forge.Declaration) forge.ThreadKind {
	for _, k := range decl.Kinds {
		if changeKind(decl, k.Kind) {
			return k.Kind
		}
	}
	return 0
}

// openState reports whether decl declares state v open.
func openState(decl *forge.Declaration, v string) bool {
	s, ok := decl.StateOf(v)
	return ok && s.Open
}

// threadName renders t with every part the provider named reduced, as a
// digest shows it, then its declaration's Tail of it; a host not in the
// table has the unconfigured declaration.
func (d *Daemon) threadName(t forge.ThreadRef) string {
	var decl *forge.Declaration
	if h := d.host(t.Host); h != nil {
		decl = &h.decl
	} else {
		unconfigured := forge.Unconfigured()
		decl = &unconfigured
	}
	return digest.Reduce(t.Host, maxNameLen) + "/" + digest.Reduce(t.Repo, maxNameLen) + decl.Tail(t)
}
