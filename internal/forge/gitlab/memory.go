package gitlab

import (
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

var _ forge.Memory = (*memory)(nil)

// Changes counts the changes to what Export returns: a read that remembered
// events, an entry dropped, and an entry that answered a read at another
// updated-at time, which it then keeps.
func (m *memory) Changes() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.changes
}

// Export returns the entries of the merge requests keep accepts, by node id.
// Of each event it keeps what forge.Remembered says: the kind, the actor's
// login, the name and the after.
func (m *memory) Export(keep func(nodeID string) bool) []forge.Remembered {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []forge.Remembered
	for node, r := range m.byNode {
		if !keep(node) {
			continue
		}
		events := make([]forge.Event, len(r.events))
		for i, e := range r.events {
			events[i] = forge.Event{Kind: e.Kind, Actor: forge.Actor{Login: e.Actor.Login}, Name: e.Name, After: e.After}
		}
		out = append(out, forge.Remembered{
			NodeID: node, UpdatedAt: r.updatedAt, State: r.state, Labels: slices.Clone(r.labels), Events: events,
		})
	}
	slices.SortFunc(out, func(a, b forge.Remembered) int { return strings.Compare(a.NodeID, b.NodeID) })
	return out
}

// Import takes the entries a previous run exported, each of which answers a
// read only while its merge request has not moved (recall). An entry of a
// merge request the memory holds is ignored, and the cap holds. Their
// actors' bot-ness is unknown, as that of every event read is.
func (m *memory) Import(entries []forge.Remembered) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range entries {
		if _, ok := m.byNode[e.NodeID]; ok || e.NodeID == "" {
			continue
		}
		events := make([]forge.Event, len(e.Events))
		for i, ev := range e.Events {
			events[i] = forge.Event{
				Kind: ev.Kind, Actor: forge.Actor{Login: ev.Actor.Login, BotUnknown: true}, Name: ev.Name, After: ev.After,
			}
		}
		m.put(e.NodeID, &remembered{
			updatedAt: e.UpdatedAt, state: e.State, labels: slices.Sorted(slices.Values(e.Labels)), events: events,
			restored: true,
		})
	}
}
