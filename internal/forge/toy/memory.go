package toy

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Memory is a reader's memory of its content reads, a forge.Memory a spec
// gives a daemon's host beside the reader, as a client that keeps one is
// given it. It models a provider that saves reads of the events: an entry
// whose state, labels and updated-at time are the detection's answers a
// read with the events it holds in place of those put; a subject it holds
// no entry for is read only while fewer than perMinute such reads were made
// in the last minute on its clock, and otherwise fails with
// forge.ErrDeferred. It differs from GitLab's memory in two ways: any entry
// whose updated-at moved, not only one a previous run kept, is read again;
// and a held entry that no longer matches is read again with no slot, where
// GitLab drops a kept one and backfills it.
type Memory struct {
	mu        sync.Mutex
	now       func() time.Time
	perMinute int
	entries   map[string]forge.Remembered
	backfills []time.Time
	changes   uint64
	deferred  int
}

var _ forge.Memory = (*Memory)(nil)

// NewMemory returns an empty memory that reads at most perMinute subjects it
// holds no entry for in any minute on now.
func NewMemory(perMinute int, now func() time.Time) *Memory {
	return &Memory{now: now, perMinute: perMinute, entries: map[string]forge.Remembered{}}
}

// SetMemory makes r read through m from now on.
func (r *Reader) SetMemory(m *Memory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.memory = m
}

// read is c, the content put for d, as m answers it.
func (m *Memory) read(d forge.Detection, c forge.Content) (forge.Content, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	labels := slices.Sorted(slices.Values(d.Labels))
	e, held := m.entries[d.NodeID]
	if held && e.State == d.State && slices.Equal(e.Labels, labels) && e.UpdatedAt.Equal(d.UpdatedAt) {
		c.Events = slices.Clone(e.Events)
		return c, nil
	}
	if !held {
		now := m.now()
		m.backfills = slices.DeleteFunc(m.backfills, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
		if len(m.backfills) >= m.perMinute {
			m.deferred++
			return forge.Content{}, forge.ErrDeferred
		}
		m.backfills = append(m.backfills, now)
	}
	m.entries[d.NodeID] = forge.Remembered{
		NodeID: d.NodeID, UpdatedAt: d.UpdatedAt, State: d.State, Labels: labels, Events: slices.Clone(c.Events),
	}
	m.changes++
	return c, nil
}

// Deferred counts the reads m deferred.
func (m *Memory) Deferred() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deferred
}

// Changes counts the reads m remembered.
func (m *Memory) Changes() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.changes
}

// Export returns the entries of the subjects keep accepts, by node id, each
// event's actor its login alone.
func (m *Memory) Export(keep func(nodeID string) bool) []forge.Remembered {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []forge.Remembered
	for id, e := range m.entries {
		if !keep(id) {
			continue
		}
		e.Events = slices.Clone(e.Events)
		for i := range e.Events {
			e.Events[i].Actor = forge.Actor{Login: e.Events[i].Actor.Login}
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b forge.Remembered) int { return strings.Compare(a.NodeID, b.NodeID) })
	return out
}

// Import takes entries, ignoring one of a subject m holds.
func (m *Memory) Import(entries []forge.Remembered) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range entries {
		if _, ok := m.entries[e.NodeID]; !ok {
			m.entries[e.NodeID] = e
		}
	}
}
