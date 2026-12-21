package registry

import (
	"cmp"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// The sections of state.yaml that hold what the daemon learned, from
// version 4 on. Each is left out when empty, so a version 4 file reads as
// a version 3 one when nothing was learned, or a person deleted them.

// nodeOf names b's node as the daemon keys its read memory: its host in
// lower case and its node id.
func nodeOf(b *Binding) memoryKey { return memoryKey{strings.ToLower(b.Thread.Host), b.NodeID} }

type storedThreadMemory struct {
	Host         string    `json:"host"`
	NodeID       string    `json:"node_id"`
	ContentRead  bool      `json:"content_read,omitzero"`
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
	Fingerprint  string    `json:"fingerprint,omitzero"`
	ContentAt    time.Time `json:"content_at,omitzero"`
	Seen         bool      `json:"seen,omitzero"`
	SeenHead     string    `json:"seen_head,omitzero"`
	SeenRollup   string    `json:"seen_rollup,omitzero"`
	ChangedAt    time.Time `json:"changed_at,omitzero"`
	CIRead       bool      `json:"ci_read,omitzero"`
	CIHead       string    `json:"ci_head,omitzero"`
	CIRollup     string    `json:"ci_rollup,omitzero"`
	CIAt         time.Time `json:"ci_at,omitzero"`
	RunningSince time.Time `json:"running_since,omitzero"`
	// Check is the digest memoryCheck makes of the entry and the records of
	// its node's bindings, as they were written.
	Check string `json:"check"`
}

type storedWakes struct {
	Sessions map[string][]storedWake `json:"sessions,omitzero"`
	Threads  []storedThreadWakes     `json:"threads,omitzero"`
	Exempt   []storedExemption       `json:"exempt,omitzero"`
}

type storedWake struct {
	At     time.Time `json:"at"`
	Exempt bool      `json:"exempt,omitzero"`
}

// storedThreadWakes and storedExemption are one session's wakes and last
// exempt wake on one thread; a file of legacyKeys names no session, so an
// entry is every session's on the thread.
type storedThreadWakes struct {
	Thread  storedThread `json:"thread"`
	Session string       `json:"session" keys:"current"`
	At      []time.Time  `json:"at"`
}

type storedExemption struct {
	Thread  storedThread `json:"thread"`
	Session string       `json:"session" keys:"current"`
	At      time.Time    `json:"at"`
}

type storedPush struct {
	Host  string    `json:"host"`
	Path  string    `json:"path"`
	Login string    `json:"login"`
	At    time.Time `json:"at"`
}

type storedHold struct {
	Host  string    `json:"host"`
	Until time.Time `json:"until"`
}

type storedDigest struct {
	Token     string    `json:"token"`
	Via       string    `json:"via"`
	State     string    `json:"state"`
	At        time.Time `json:"at"`
	TurnBegun bool      `json:"turn_begun,omitzero"`
}

func storeMemory(m *ThreadMemory, check string) storedThreadMemory {
	return storedThreadMemory{
		Host: m.Host, NodeID: m.NodeID,
		ContentRead: m.ContentRead, UpdatedAt: m.UpdatedAt, Fingerprint: m.Fingerprint, ContentAt: m.ContentAt,
		Seen: m.Seen, SeenHead: m.SeenHead, SeenRollup: m.SeenRollup, ChangedAt: m.ChangedAt,
		CIRead: m.CIRead, CIHead: m.CIHead, CIRollup: m.CIRollup, CIAt: m.CIAt, RunningSince: m.RunningSince,
		Check: check,
	}
}

func (m *storedThreadMemory) memory() ThreadMemory {
	return normalMemory(ThreadMemory{
		Host: m.Host, NodeID: m.NodeID,
		ContentRead: m.ContentRead, UpdatedAt: m.UpdatedAt, Fingerprint: m.Fingerprint, ContentAt: m.ContentAt,
		Seen: m.Seen, SeenHead: m.SeenHead, SeenRollup: m.SeenRollup, ChangedAt: m.ChangedAt,
		CIRead: m.CIRead, CIHead: m.CIHead, CIRollup: m.CIRollup, CIAt: m.CIAt, RunningSince: m.RunningSince,
	})
}

// recordsByNode returns, by node, the records bindings' sessions hold of
// it in delivered, ordered by session and thread.
func recordsByNode(bindings []Binding, delivered map[deliveredKey]differ.Delivered) map[memoryKey][]storedDeliveredRecord {
	out := map[memoryKey][]storedDeliveredRecord{}
	for i := range bindings {
		b := &bindings[i]
		d, ok := delivered[deliveredKey{b.Session, b.Thread}]
		if !ok {
			continue
		}
		k := nodeOf(b)
		out[k] = append(out[k], storedDeliveredRecord{Session: b.Session, Thread: storeThread(b.Thread), Delivered: storeDelivered(&d)})
	}
	for _, recs := range out {
		slices.SortFunc(recs, compareRecords)
	}
	return out
}

// compareRecords orders records by session, then thread.
func compareRecords(a, b storedDeliveredRecord) int {
	return cmp.Or(strings.Compare(a.Session, b.Session), compareThreads(a.Thread, b.Thread))
}

// memoryCheck digests m, its check left empty, and recs, the records of
// m's node's bindings. A person who changes either by hand changes the
// digest, so the entry is dropped at the next open and its thread read
// afresh, rather than trusted beside a record it no longer describes.
func memoryCheck(m storedThreadMemory, recs []storedDeliveredRecord) string {
	m.Check = ""
	raw, err := json.Marshal(struct {
		Memory  storedThreadMemory      `json:"memory"`
		Records []storedDeliveredRecord `json:"records"`
	}{m, recs})
	if err != nil {
		// Every stored type marshals; an error leaves a check no entry
		// matches, so the entry is read afresh.
		return "unmarshalable"
	}
	h := fnv.New64a()
	_, _ = h.Write(raw)
	return fmt.Sprintf("%016x", h.Sum64())
}

// unsigned are, for each entry of a state's read memory in order, the
// positions in its delivered records of the records of the entry's node's
// bindings: what the entry's check is computed from.
type unsigned [][]int

// sign computes the check of each entry of doc's read memory. It needs no
// lock: doc holds its own copy of everything it reads.
func (u unsigned) sign(doc *storedState) {
	for i := range doc.Threads {
		// Nil when there are none, as recordsByNode gives at Open.
		var recs []storedDeliveredRecord
		for _, j := range u[i] {
			recs = append(recs, doc.Delivered[j])
		}
		doc.Threads[i].Check = memoryCheck(doc.Threads[i], recs)
	}
}

// encodeLearned adds what the daemon learned to doc, whose delivered
// records are already in place and sorted, the read memory unsigned, and
// the digests in flight as tokens on the pending facts they carry.
func (s *Store) encodeLearned(doc *storedState) unsigned {
	var out unsigned
	if len(s.memory) > 0 {
		nodes := make(map[deliveredKey]memoryKey, len(s.bindings.Bindings))
		for i := range s.bindings.Bindings {
			b := &s.bindings.Bindings[i]
			nodes[deliveredKey{b.Session, b.Thread}] = nodeOf(b)
		}
		recs := map[memoryKey][]int{}
		for j := range doc.Delivered {
			r := &doc.Delivered[j]
			if k, ok := nodes[deliveredKey{r.Session, r.Thread.ref()}]; ok {
				recs[k] = append(recs[k], j)
			}
		}
		for k := range s.memory {
			m := s.memory[k]
			doc.Threads = append(doc.Threads, storeMemory(&m, ""))
		}
		slices.SortFunc(doc.Threads, func(a, b storedThreadMemory) int {
			return cmp.Or(strings.Compare(a.Host, b.Host), strings.Compare(a.NodeID, b.NodeID))
		})
		for i := range doc.Threads {
			out = append(out, recs[memoryKey{doc.Threads[i].Host, doc.Threads[i].NodeID}])
		}
	}
	doc.Wakes = storeWakes(s.policy.Wakes)
	for p, at := range s.policy.Pushes {
		doc.Pushes = append(doc.Pushes, storedPush{Host: p.Host, Path: p.Path, Login: p.Login, At: at})
	}
	slices.SortFunc(doc.Pushes, func(a, b storedPush) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), strings.Compare(a.Path, b.Path), strings.Compare(a.Login, b.Login))
	})
	for h, until := range s.holds {
		doc.Holds = append(doc.Holds, storedHold{Host: h, Until: until})
	}
	slices.SortFunc(doc.Holds, func(a, b storedHold) int { return strings.Compare(a.Host, b.Host) })
	for id, open := range s.inflight {
		facts := doc.Pending[id]
		for _, od := range open {
			doc.Digests = setIn(doc.Digests, id, append(doc.Digests[id],
				storedDigest{Token: od.Token, Via: od.Via, State: od.State, At: od.At, TurnBegun: od.TurnBegun}))
			for _, i := range od.Facts {
				if i < len(facts) {
					facts[i].In = od.Token
				}
			}
		}
	}
	return out
}

func storeWakes(w Wakes) storedWakes {
	var out storedWakes
	for id, ws := range w.Sessions {
		stored := make([]storedWake, len(ws))
		for i, wk := range ws {
			stored[i] = storedWake(wk)
		}
		out.Sessions = setIn(out.Sessions, id, stored)
	}
	for k, ts := range w.Threads {
		out.Threads = append(out.Threads, storedThreadWakes{Thread: storeThread(k.Thread), Session: k.Session, At: ts})
	}
	slices.SortFunc(out.Threads, func(a, b storedThreadWakes) int {
		return cmp.Or(compareThreads(a.Thread, b.Thread), strings.Compare(a.Session, b.Session))
	})
	for k, at := range w.Exempt {
		out.Exempt = append(out.Exempt, storedExemption{Thread: storeThread(k.Thread), Session: k.Session, At: at})
	}
	slices.SortFunc(out.Exempt, func(a, b storedExemption) int {
		return cmp.Or(compareThreads(a.Thread, b.Thread), strings.Compare(a.Session, b.Session))
	})
	return out
}

func compareThreads(a, b storedThread) int {
	return cmp.Or(
		strings.Compare(a.Host, b.Host), strings.Compare(a.Repo, b.Repo), strings.Compare(a.Space, b.Space),
		cmp.Compare(a.Number, b.Number), strings.Compare(a.Ident, b.Ident),
	)
}

// useLearned makes what stored holds of what the daemon learned the store's,
// once the records and bindings are in place: the read memory of each node
// still bound whose check matches, and the digests in flight of each
// session still bound, each with the positions of the pending facts that
// name its token. It reports whether stored held digests in flight, which
// the file must then be written without.
func (s *Store) useLearned(stored *storedState) bool {
	if len(stored.Threads) > 0 {
		byNode := recordsByNode(s.bindings.Bindings, s.delivered)
		for i := range stored.Threads {
			st := stored.Threads[i]
			k := memoryKey{st.Host, st.NodeID}
			recs, bound := byNode[k]
			if !bound && !s.boundNode(k) || memoryCheck(st, recs) != st.Check {
				continue
			}
			s.memory[k] = st.memory()
		}
	}
	s.policy = clonePolicyMemory(loadPolicyMemory(stored, s.bindings.Bindings), func(time.Time) bool { return true })
	s.savedPushes = s.policy.Pushes
	for _, h := range stored.Holds {
		s.holds[h.Host] = normalTime(h.Until)
	}
	for id, digests := range stored.Digests {
		if !s.hasBindings(id) {
			continue
		}
		open := make([]OpenDigest, 0, len(digests))
		index := map[string]int{}
		for _, d := range digests {
			if _, dup := index[d.Token]; d.Token == "" || dup {
				continue
			}
			index[d.Token] = len(open)
			open = append(open, OpenDigest{Token: d.Token, Via: d.Via, State: d.State, At: normalTime(d.At), TurnBegun: d.TurnBegun})
		}
		for i := range stored.Pending[id] {
			if j, ok := index[stored.Pending[id][i].In]; ok {
				open[j].Facts = append(open[j].Facts, i)
			}
		}
		open = slices.DeleteFunc(open, func(od OpenDigest) bool { return len(od.Facts) == 0 })
		if len(open) > 0 && len(stored.Pending[id]) > 0 {
			s.restored[id] = open
		}
	}
	return len(stored.Digests) > 0
}

// boundNode reports whether a binding holds the node k names.
func (s *Store) boundNode(k memoryKey) bool {
	return slices.ContainsFunc(s.bindings.Bindings, func(b Binding) bool { return nodeOf(&b) == k })
}

func loadPolicyMemory(stored *storedState, bindings []Binding) PolicyMemory {
	var out PolicyMemory
	for id, ws := range stored.Wakes.Sessions {
		// An earlier release kept a budget under any id a request named.
		if !validSessionID(id) {
			continue
		}
		for _, w := range ws {
			out.Wakes.Sessions = setIn(out.Wakes.Sessions, id, append(out.Wakes.Sessions[id], Wake(w)))
		}
	}
	// In a file of legacyKeys a thread's entry names no session; it was the
	// budget of the one session that could be woken for the thread, so it
	// goes to each session bound to the thread in that role, and with none
	// it is dropped, as the daemon drops an unbound thread's.
	sessions := func(t forge.ThreadRef, id string) []string {
		if id != "" || stateKeys(stored.Version) == currentKeys {
			return []string{id}
		}
		var out []string
		for i := range bindings {
			if b := &bindings[i]; b.Role == Subscriber && b.Thread == t {
				out = append(out, b.Session)
			}
		}
		return out
	}
	for _, tw := range stored.Wakes.Threads {
		t := tw.Thread.ref()
		if len(tw.At) == 0 {
			continue
		}
		for _, id := range sessions(t, tw.Session) {
			if !validSessionID(id) {
				continue
			}
			k := WakeKey{Thread: t, Session: id}
			out.Wakes.Threads = setIn(out.Wakes.Threads, k, append(slices.Clone(out.Wakes.Threads[k]), tw.At...))
		}
	}
	for _, e := range stored.Wakes.Exempt {
		t := e.Thread.ref()
		for _, id := range sessions(t, e.Session) {
			if !validSessionID(id) {
				continue
			}
			k := WakeKey{Thread: t, Session: id}
			if was, ok := out.Wakes.Exempt[k]; !ok || e.At.After(was) {
				out.Wakes.Exempt = setIn(out.Wakes.Exempt, k, e.At)
			}
		}
	}
	for _, p := range stored.Pushes {
		out.Pushes = setIn(out.Pushes, Push{Host: p.Host, Path: p.Path, Login: p.Login}, p.At)
	}
	return out
}

// newLearned readies the store's memory of what the daemon learned, empty.
func (s *Store) newLearned() {
	s.memory = map[memoryKey]ThreadMemory{}
	s.policy = PolicyMemory{}
	s.holds = map[string]time.Time{}
	s.inflight = map[string][]OpenDigest{}
	s.restored = map[string][]OpenDigest{}
}
