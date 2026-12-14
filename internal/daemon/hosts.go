package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// ErrInvalidDeps reports Deps the daemon cannot run with.
var ErrInvalidDeps = errors.New("invalid daemon dependencies")

// hostState is one host with its declaration, and what the last sweep
// found of it.
type hostState struct {
	Host
	// key is Name in lower case.
	key  string
	decl forge.Declaration

	// outcome and budget are the last sweep's; d.mu guards them.
	outcome string
	budget  forge.Budget
}

// newHosts checks hs, reads each provider's declaration, and puts each
// host's reader behind the boundary, which logs to log.
func newHosts(hs []Host, log *slog.Logger) ([]*hostState, error) {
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
		h.Reader = boundary.Wrap(h.Name, decl, h.Reader, log)
		out = append(out, &hostState{Host: h, key: key, decl: decl, outcome: SweepNone})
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
// one the registry records commits and a basis on: the only kind owner
// inference binds as a change.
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
// digest shows it, and its space's sigil; "#" on a host not in the table
// or in a space its declaration does not declare.
func (d *Daemon) threadName(t forge.ThreadRef) string {
	sigil := "#"
	if h := d.host(t.Host); h != nil {
		if sp, ok := h.decl.SpaceOf(t.Space); ok {
			sigil = sp.Sigil
		}
	}
	return digest.Reduce(t.Host, maxNameLen) + "/" + digest.Reduce(t.Repo, maxNameLen) + sigil + strconv.Itoa(t.Number)
}
