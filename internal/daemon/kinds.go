package daemon

import (
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// unreadBy marks t left unreadable this sweep, by err's failure unless an
// earlier error of the sweep already gave one.
func (t *thread) unreadBy(err error) {
	if !t.unread {
		t.unread, t.failure = true, forge.Classify(err)
	}
}

// noteReadability keeps in the daemon's memory what the sweep found of t,
// for status: whether it left t unreadable, why, and whether t's detection
// read fewer items than t counts. A sweep that put t's reads off, or whose
// batch read of t failed without its being diffed unreadable, says nothing
// of t, and the memory keeps what an earlier sweep found; one that read t's
// detection and did not make its due content read, as below the floor, says
// nothing of whether t is unreadable.
func (d *Daemon) noteReadability(t *thread) {
	if t.postponed != notPostponed || t.batchFailed && !t.unread {
		return
	}
	m := d.memory[t.key]
	if !t.readable || !t.contentDue || t.content != nil || t.unread {
		m.unread, m.failure = t.unread, t.failure
	}
	m.partial = t.readable && t.det.Partial
	d.memory[t.key] = m
}

// forgetUnbound clears what the memory keeps for status of every node not
// among threads, the nodes bound as the sweep begins, so a node bound again
// counts as read until a sweep judges it.
func (d *Daemon) forgetUnbound(threads []*thread) {
	bound := make(map[nodeKey]bool, len(threads))
	for _, t := range threads {
		bound[t.key] = true
	}
	for k := range d.memory {
		if m := d.memory[k]; !bound[k] && (m.unread || m.partial) {
			m.unread, m.failure, m.partial = false, forge.Failure{}, false
			d.memory[k] = m
		}
	}
}

// kindCounts counts, for each host of sweeps, the nodes bound on it of each
// kind its declaration puts in a named space, in the declaration's order of
// kinds, from what the daemon's memory keeps of each; a host with none of
// them bound gets none. d.cycleMu must be held.
func (d *Daemon) kindCounts(sweeps map[*hostState]*hostSweep) map[*hostState][]KindStatus {
	out := map[*hostState][]KindStatus{}
	for h, s := range sweeps {
		var kinds []KindStatus
		for _, k := range h.decl.Kinds {
			if sp, ok := h.decl.SpaceOf(k.Space); !ok || !sp.Named {
				continue
			}
			if ks, ok := d.countKind(k.Kind, s.threads); ok {
				kinds = append(kinds, ks)
			}
		}
		if len(kinds) > 0 {
			out[h] = kinds
		}
	}
	return out
}

// countKind counts the threads of kind among threads, which are in binding
// order; ok is false when there are none.
func (d *Daemon) countKind(kind forge.ThreadKind, threads []*thread) (ks KindStatus, ok bool) {
	ks.Kind = int(kind)
	var reasons []string
	times := map[string]int{}
	for _, t := range threads {
		if t.bindings[0].Kind != kind {
			continue
		}
		ks.Bound++
		m := d.memory[t.key]
		if m.partial {
			ks.Partial++
		}
		if !m.unread {
			continue
		}
		ks.Unread++
		r := m.failure.String()
		if times[r] == 0 {
			reasons = append(reasons, r)
		}
		times[r]++
	}
	for _, r := range reasons {
		if times[r] > times[ks.Reason] {
			ks.Reason = r
		}
	}
	return ks, ks.Bound > 0
}
