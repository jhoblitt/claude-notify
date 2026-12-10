package deliver

import (
	"reflect"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// queued is one fact of a session's queue. in is the open digest carrying
// it, nil while it waits.
type queued struct {
	fact differ.Fact
	in   *openDigest
}

func (q *queued) waiting() bool { return q.in == nil }

// foldRule is how a fact combines with a waiting one of the same key.
type foldRule int

const (
	appendOnly foldRule = iota // a kind this package does not know: never folded
	replace                    // the newer value wins
	add                        // counts add
	merge                      // name lists merge
)

// foldKey names the waiting fact a new fact folds into.
type foldKey struct {
	kind   differ.FactKind
	thread forge.ThreadRef
	login  string
	item   forge.ItemKind
}

// keyOf returns f's fold key and how it folds. CI facts share one key per
// thread, so the newest of the family replaces the rest.
func keyOf(f *differ.Fact) (foldKey, foldRule) {
	k := foldKey{kind: f.Kind, thread: f.Thread}
	login := strings.ToLower(f.Actor.Login)
	switch f.Kind {
	case differ.StateChanged, differ.DraftChanged, differ.ReviewDecisionChanged, differ.HeadChanged,
		differ.ThreadUnreadable, differ.LevelStated, differ.BindingChanged:
		return k, replace
	case differ.ReviewStateChanged:
		k.login = login
		return k, replace
	case differ.CIFailing, differ.CIPassed:
		k.kind = differ.CIFailing
		return k, replace
	case differ.ItemsAdded, differ.ItemsEdited:
		k.login, k.item = login, f.ItemKind
		return k, add
	case differ.ItemsDeleted:
		k.item = f.ItemKind
		return k, add
	case differ.ActivityUnexamined:
		return k, add
	case differ.LabelsAdded, differ.LabelsRemoved:
		k.login = login
		return k, merge
	}
	return k, appendOnly
}

// fold adds f to q: into the waiting fact with its key, which keeps its
// place, or else at the end. Nothing folds into a fact in a digest.
func fold(q []queued, f differ.Fact) []queued {
	q = clearStale(q, &f)
	k, rule := keyOf(&f)
	if rule != appendOnly {
		for i := range q {
			if !q[i].waiting() {
				continue
			}
			if ok, _ := keyOf(&q[i].fact); ok == k {
				q[i].fact = combine(q[i].fact, f, rule)
				return q
			}
		}
	}
	return append(q, queued{fact: f})
}

// suppress removes from q the waiting fact f would have replaced; f itself
// is never queued.
func suppress(q []queued, f differ.Fact) []queued {
	q = clearStale(q, &f)
	k, rule := keyOf(&f)
	if rule != replace {
		return q
	}
	return slices.DeleteFunc(q, func(e queued) bool {
		ek, _ := keyOf(&e.fact)
		return e.waiting() && ek == k
	})
}

// clearStale removes the waiting facts f makes moot: a head change those
// about CI on any other head, a level statement a thread-unreadable fact.
func clearStale(q []queued, f *differ.Fact) []queued {
	return slices.DeleteFunc(q, func(e queued) bool {
		g := &e.fact
		if !e.waiting() || g.Thread != f.Thread {
			return false
		}
		switch f.Kind {
		case differ.HeadChanged:
			return (g.Kind == differ.CIFailing || g.Kind == differ.CIPassed) && g.HeadOID != f.HeadOID
		case differ.LevelStated:
			return g.Kind == differ.ThreadUnreadable
		}
		return false
	})
}

// combine folds newer into older by rule. The result is a wake fact if
// either part was.
func combine(older, newer differ.Fact, rule foldRule) differ.Fact {
	out := newer
	switch rule {
	case add:
		out.Count = older.Count + newer.Count
	case merge:
		out.Names = slices.Clone(older.Names)
		for _, n := range newer.Names {
			if !slices.Contains(out.Names, n) {
				out.Names = append(out.Names, n)
			}
		}
	}
	out.Wake = older.Wake || newer.Wake
	return out
}

// refold folds the waiting facts of q into one another again, in queue
// order, after facts came back from a digest. Facts in a digest stay as
// they are.
func refold(q []queued) []queued {
	var out []queued
	for i := range q {
		if !q[i].waiting() {
			out = append(out, q[i])
			continue
		}
		out = fold(out, q[i].fact)
	}
	return out
}

func factsOf(q []queued) []differ.Fact {
	out := make([]differ.Fact, len(q))
	for i := range q {
		out[i] = q[i].fact
	}
	return out
}

func sameFacts(a, b []queued) bool {
	return len(a) == len(b) && reflect.DeepEqual(factsOf(a), factsOf(b))
}
