package policy

import (
	"maps"
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// Memory returns what the policy learned that a restart keeps: each
// session's wakes, its wakes and last exempt wake on each thread, and the
// push access it remembers.
func (p *Policy) Memory() registry.PolicyMemory {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out registry.PolicyMemory
	for id, ws := range p.sessions {
		kept := make([]registry.Wake, len(ws))
		for i, w := range ws {
			kept[i] = registry.Wake{At: w.at, Exempt: w.exempt}
		}
		out.Wakes.Sessions = put(out.Wakes.Sessions, id, kept)
	}
	for k, ts := range p.threads {
		out.Wakes.Threads = put(out.Wakes.Threads, k, slices.Clone(ts))
	}
	if len(p.exempt) > 0 {
		out.Wakes.Exempt = maps.Clone(p.exempt)
	}
	for k, at := range p.pushes {
		out.Pushes = put(out.Pushes, registry.Push{Host: k.host, Path: k.path, Login: k.login}, at)
	}
	return out
}

// Restore replaces what the policy learned with m, as of now, keeping only
// what Expire would keep at now and nothing after now: wakes within their
// budget windows, exemptions within Budgets.ExemptWindow, and push access
// within Access.Remember of its host, keyed as RememberPush keys it. It
// drops a session's wakes and exemption on a thread when bound does not
// accept the session and thread, and the push access of a host the policy
// does not have or that declares no forge.Access.
func (p *Policy) Restore(m registry.PolicyMemory, now time.Time, bound func(session string, t forge.ThreadRef) bool) {
	within := func(at time.Time, window time.Duration) bool { return !at.After(now) && now.Sub(at) < window }
	sessions := map[string][]wake{}
	for id, ws := range m.Wakes.Sessions {
		for _, w := range ws {
			if within(w.At, day) {
				sessions[id] = append(sessions[id], wake{at: w.At, exempt: w.Exempt})
			}
		}
	}
	threads := map[registry.WakeKey][]time.Time{}
	for k, ts := range m.Wakes.Threads {
		if !bound(k.Session, k.Thread) {
			continue
		}
		for _, at := range ts {
			if within(at, time.Hour) {
				threads[k] = append(threads[k], at)
			}
		}
	}
	exempt := map[registry.WakeKey]time.Time{}
	for k, at := range m.Wakes.Exempt {
		if bound(k.Session, k.Thread) && within(at, p.budgets.ExemptWindow) {
			exempt[k] = at
		}
	}
	pushes := map[pushKey]time.Time{}
	for k, at := range m.Pushes {
		h := p.host(k.Host)
		if h == nil || k.Login == "" || h.Decl.Access == nil || !within(at, h.Decl.Access.Remember) {
			continue
		}
		// Entries that name the host, path or login in another case are one
		// entry, last confirmed at the latest of their times.
		key := keyPush(h.Name, k.Path, k.Login)
		if was, ok := pushes[key]; !ok || at.After(was) {
			pushes[key] = at
		}
	}
	for _, ws := range sessions {
		slices.SortStableFunc(ws, func(a, b wake) int { return a.at.Compare(b.at) })
	}
	for _, ts := range threads {
		slices.SortFunc(ts, time.Time.Compare)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessions, p.threads, p.exempt, p.pushes = sessions, threads, exempt, pushes
}

// put sets m[k] to v, making m first when it is nil, so an empty memory has
// no maps.
func put[K comparable, V any](m map[K]V, k K, v V) map[K]V {
	if m == nil {
		m = map[K]V{}
	}
	m[k] = v
	return m
}
