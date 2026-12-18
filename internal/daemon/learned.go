package daemon

import (
	"time"

	"github.com/jhoblitt/claude-notify/internal/registry"
)

// keep hands the store what the daemon learned that a restart keeps: the
// read memory of each node still bound. It runs after a sweep's remember,
// so the memory the store holds is never newer than the records it holds.
// d.cycleMu must be held.
func (d *Daemon) keep() {
	bound := d.boundNodes()
	entries := make([]registry.ThreadMemory, 0, len(d.memory))
	for k := range d.memory {
		mem := d.memory[k]
		if m := mem.stored(k); bound[k] && m != (registry.ThreadMemory{Host: k.host, NodeID: k.node}) {
			entries = append(entries, m)
		}
	}
	d.deps.Store.SetReadMemory(entries)
}

// restoreLearned takes back what the store kept of what the daemon learned: the
// read memory of each node still bound on a host in the table, each time
// after now dropped.
func (d *Daemon) restoreLearned(now time.Time) {
	bound := d.boundNodes()
	kept := d.deps.Store.ReadMemory()
	for i := range kept {
		m := &kept[i]
		if k := keyNode(m.Host, m.NodeID); bound[k] && d.host(m.Host) != nil {
			d.memory[k] = memoryOf(m, now)
		}
	}
}

// stopped is what Run does once its loops have ended, before the store is
// closed: it hands the store what a restart keeps.
func (d *Daemon) stopped() {
	d.cycleMu.Lock()
	defer d.cycleMu.Unlock()
	d.keep()
}

func (d *Daemon) boundNodes() map[nodeKey]bool {
	out := map[nodeKey]bool{}
	for _, b := range d.deps.Store.Bindings() {
		out[boundNode(&b)] = true
	}
	return out
}

// stored is the part of m a restart keeps. The read times that order a
// host's reads, and the miss and postponement counts, start again.
func (m *threadMemory) stored(k nodeKey) registry.ThreadMemory {
	return registry.ThreadMemory{
		Host: k.host, NodeID: k.node,
		ContentRead: m.contentRead, UpdatedAt: m.updatedAt, Fingerprint: m.fingerprint, ContentAt: m.contentAt,
		Seen: m.seen, SeenHead: m.seenHead, SeenRollup: m.seenRollup, ChangedAt: m.changedAt,
		CIRead: m.ciRead, CIHead: m.ciHead, CIRollup: m.ciRollup, CIAt: m.ciAt, RunningSince: m.runningSince,
	}
}

// memoryOf is the memory m keeps, with a time after now, which would put a
// read off or keep a window open past its length, dropped. UpdatedAt is the
// forge's, compared only with the next detection's.
func memoryOf(m *registry.ThreadMemory, now time.Time) threadMemory {
	past := func(t time.Time) time.Time {
		if t.After(now) {
			return time.Time{}
		}
		return t
	}
	return threadMemory{
		contentRead: m.ContentRead, updatedAt: m.UpdatedAt, fingerprint: m.Fingerprint, contentAt: past(m.ContentAt),
		seen: m.Seen, seenHead: m.SeenHead, seenRollup: m.SeenRollup, changedAt: past(m.ChangedAt),
		ciRead: m.CIRead, ciHead: m.CIHead, ciRollup: m.CIRollup, ciAt: past(m.CIAt), runningSince: past(m.RunningSince),
	}
}
