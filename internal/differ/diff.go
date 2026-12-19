package differ

import (
	"maps"
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Input is one thread's previous delivered state and its current state.
type Input struct {
	// Decl is the declaration of the thread's host, whose CI, states and
	// verdicts the diff follows; nil means forge.Unconfigured().
	Decl     *forge.Declaration
	Prev     Delivered
	HavePrev bool // false: baseline, produce a level statement only
	Cur      forge.Detection
	Content  *forge.Content // nil when no content read happened
	Checks   []forge.Check  // nil when no CI read happened
	// ChecksHeadOID is the head commit Checks were read for; results for
	// any other commit are discarded.
	ChecksHeadOID string
	// ChecksIncomplete is set when the head has checks Checks lacks.
	ChecksIncomplete bool
	Now              time.Time
}

// Diff compares in.Cur with in.Prev and returns the facts and the state
// the session holds once they are delivered. Pure: the only time it reads
// is in.Now.
//
// An unreadable thread yields ThreadUnreadable, even on what would have
// been its baseline; its level is stated once it can be read, before the
// changes since it was last read.
func Diff(in Input, grace, fewerChecksWait time.Duration) (facts []Fact, next Delivered) {
	if in.Cur.Err != nil {
		return unreadable(in)
	}
	// A record with no state never stated a level: the thread was
	// unreadable from the start.
	if !in.HavePrev || in.Prev.State == "" {
		return baseline(in)
	}

	d := differ{in: in, decl: declOf(in), next: in.Prev.Clone()}
	d.next.Unreadable = false
	d.state()
	d.draft()
	d.reviewDecision()
	if in.Content != nil {
		d.reviewStates()
		d.items()
	}
	d.labels()
	d.head()
	d.ci(grace, fewerChecksWait)
	if in.Prev.Unreadable {
		d.facts = append([]Fact{Level(in.Cur.Ref, d.next)}, d.facts...)
	}
	return d.facts, d.next
}

type differ struct {
	in    Input
	decl  *forge.Declaration // never nil
	next  Delivered
	facts []Fact
}

// declOf returns in.Decl, or forge.Unconfigured() when it is nil.
func declOf(in Input) *forge.Declaration {
	if in.Decl != nil {
		return in.Decl
	}
	u := forge.Unconfigured()
	return &u
}

func (d *differ) add(f Fact) {
	f.Thread = d.in.Cur.Ref
	d.facts = append(d.facts, f)
}

func unreadable(in Input) ([]Fact, Delivered) {
	next := in.Prev.Clone()
	if in.Prev.Unreadable {
		return nil, next
	}
	next.Unreadable = true
	return []Fact{{Kind: ThreadUnreadable, Thread: in.Cur.Ref}}, next
}

// baseline records the current level, CI included, and states it in one
// fact; the facts the steps produce along the way are history and are
// discarded.
func baseline(in Input) ([]Fact, Delivered) {
	in.Prev = Delivered{}
	d := differ{in: in, decl: declOf(in), next: Delivered{
		State:          in.Cur.State,
		ReviewDecision: in.Cur.ReviewDecision,
		HeadOID:        in.Cur.HeadOID,
		Draft:          in.Cur.Draft,
	}}
	if in.Content != nil {
		d.reviewStates()
		d.items()
	}
	d.next.Labels = slices.Sorted(slices.Values(in.Cur.Labels))
	d.next.LabelsUnknown = in.Cur.LabelsTruncated
	level := Fact{
		Kind:           LevelStated,
		Thread:         in.Cur.Ref,
		Value:          in.Cur.State,
		Draft:          in.Cur.Draft,
		ReviewDecision: in.Cur.ReviewDecision,
		HeadOID:        in.Cur.HeadOID,
	}
	if in.Cur.HeadOID != "" {
		level.CI = CIStateUnknown
	}
	cs, ok := d.freshChecks()
	if ok && d.neutralRollup() {
		// Nothing is judged or recorded, so the next read judges afresh.
		level.CI = CIStatePending
	} else if ok {
		l := cs.level(d.decl.CI)
		rollup := d.failingRollup()
		settled, green := d.judged(l)
		n := &d.next
		n.HeadChecks = cs.names()
		n.FailingChecks = l.failing
		n.SettledSince = since(time.Time{}, settled, in.Now)
		n.GreenSince = since(time.Time{}, green, in.Now)
		n.GreenReported = green
		switch {
		case len(l.failing) > 0:
			level.CI, level.Names, level.Count = CIStateFailing, slices.Clone(l.failing), l.inProgress
		case rollup != "":
			level.CI, level.Count = CIStateFailing, l.inProgress
			n.FailingRollup = rollup
		case green:
			level.CI, level.Count = CIStateGreen, l.awaiting
		case len(cs) == 0 && !in.ChecksIncomplete:
			level.CI = CIStateNoChecks
		default:
			level.CI = CIStatePending
		}
	}
	return []Fact{level}, d.next
}

// lastEvent returns the actor of the latest event of kind, named name when
// name is not empty, or the zero actor when the content read has none.
func (d *differ) lastEvent(kind forge.EventKind, name string) forge.Actor {
	if d.in.Content == nil {
		return forge.Actor{}
	}
	for _, e := range slices.Backward(d.in.Content.Events) {
		if e.Kind == kind && (name == "" || e.Name == name) {
			return e.Actor
		}
	}
	return forge.Actor{}
}

// state reports a change of state, naming the actor of the latest event
// the declaration ties to the new state; a state it does not declare, or
// ties to no event, has no actor.
func (d *differ) state() {
	cur := d.in.Cur.State
	d.next.State = cur
	if cur == d.in.Prev.State {
		return
	}
	var actor forge.Actor
	if s, ok := d.decl.StateOf(cur); ok && s.Event != 0 {
		actor = d.lastEvent(s.Event, "")
	}
	d.add(Fact{Kind: StateChanged, Actor: actor, Value: cur})
}

func (d *differ) draft() {
	cur := d.in.Cur.Draft
	d.next.Draft = cur
	if cur == d.in.Prev.Draft {
		return
	}
	if cur {
		d.add(Fact{Kind: DraftChanged, Actor: d.lastEvent(forge.ConvertedToDraft, ""), Value: ValueDraft})
		return
	}
	d.add(Fact{Kind: DraftChanged, Actor: d.lastEvent(forge.ReadyForReview, ""), Value: ValueReady})
}

func (d *differ) reviewDecision() {
	cur := d.in.Cur.ReviewDecision
	d.next.ReviewDecision = cur
	if cur != d.in.Prev.ReviewDecision {
		d.add(Fact{Kind: ReviewDecisionChanged, Value: cur})
	}
}

// reviewStates takes each reviewer's latest review in the window, seen
// before or not, so a dismissal of a known review is noticed. A reviewer
// with no review in the window keeps the state last delivered, unless
// withdraw moves it.
func (d *differ) reviewStates() {
	items := d.in.Content.Items
	latest := map[string]*forge.Item{}
	reviewed := map[string]bool{}
	var order []string
	for i := range items {
		it := &items[i]
		if it.Kind != forge.Review {
			continue
		}
		reviewed[it.Actor.Login] = true
		if d.unsubmitted(it) {
			continue
		}
		if _, ok := latest[it.Actor.Login]; !ok {
			order = append(order, it.Actor.Login)
		}
		latest[it.Actor.Login] = it
	}
	if len(order) > 0 && d.next.ReviewStates == nil {
		d.next.ReviewStates = map[string]string{}
	}
	for _, login := range order {
		it := latest[login]
		if d.next.ReviewStates[login] == it.ReviewState {
			continue
		}
		d.next.ReviewStates[login] = it.ReviewState
		d.add(Fact{Kind: ReviewStateChanged, Actor: it.Actor, Value: it.ReviewState, Count: it.InlineCount})
	}
	d.withdraw(reviewed)
}

// withdraw moves to the declaration's withdrawn verdict, in order of login,
// each reviewer the record holds at a verdict withdrawn by absence who has
// no review in a read that holds every review. An absence names no actor
// beyond the login.
func (d *differ) withdraw(reviewed map[string]bool) {
	w := d.decl.Withdrawal
	if w == nil || !d.in.Content.ReviewsComplete {
		return
	}
	for _, login := range slices.Sorted(maps.Keys(d.next.ReviewStates)) {
		if reviewed[login] || !slices.Contains(w.Of, d.next.ReviewStates[login]) {
			continue
		}
		d.next.ReviewStates[login] = w.As
		d.add(Fact{Kind: ReviewStateChanged, Actor: forge.Actor{Login: login}, Value: w.As})
	}
}

// unsubmitted reports a review whose verdict the declaration marks
// Unsubmitted: visible only to its author, it is not activity anyone else
// has seen.
func (d *differ) unsubmitted(it *forge.Item) bool {
	return it.Kind == forge.Review && d.decl.VerdictOf(it.ReviewState).Unsubmitted
}

// lateSubmitted reports whether the declaration says items of kind k can
// be submitted after they were created.
func (d *differ) lateSubmitted(k forge.ItemKind) bool {
	w, ok := d.decl.ItemOf(k)
	return ok && w.LateSubmitted
}

// tally groups item counts by author and kind in order of first
// appearance.
type tally struct {
	keys   []tallyKey
	counts map[tallyKey]int
	actors map[tallyKey]forge.Actor
}

type tallyKey struct {
	login string
	kind  forge.ItemKind
}

func (t *tally) count(it *forge.Item) {
	k := tallyKey{it.Actor.Login, it.Kind}
	if t.counts == nil {
		t.counts = map[tallyKey]int{}
		t.actors = map[tallyKey]forge.Actor{}
	}
	if _, ok := t.counts[k]; !ok {
		t.keys = append(t.keys, k)
		t.actors[k] = it.Actor
	}
	t.counts[k]++
}

func (t *tally) report(d *differ, kind FactKind) {
	for _, k := range t.keys {
		d.add(Fact{Kind: kind, Actor: t.actors[k], Count: t.counts[k], ItemKind: k.kind})
	}
}

// items reports new and edited items, deletions, and growth the window did
// not hold. An unseen item created after the newest item seen before is new.
// An unseen item created earlier is an older item entering the window, for
// example after a deletion or, for inline comments, which are read
// newest-updated first, after an edit.
//
// Two kinds of unseen item may be new, and where the read gives a total for
// their kind they share one budget: the growth in that total that the later
// items do not explain. Ties take it first, then older items, each in
// reverse read order, and each one taken counts as new. A tie, created in
// the same instant as the newest item seen before, may be the second of two
// items made in one second, since forge timestamps are whole seconds, or an
// item of that second entering the window. An older item of a kind the
// declaration says can be submitted late, drafted in an unsubmitted review
// and submitted later, may be new. Where the read gives no total for a kind
// nothing bounds them: every tie counts as new, as nothing tells the two
// apart, and no older item does.
//
// An unsubmitted review is ignored until submitted, in the totals as well.
func (d *differ) items() {
	c := d.in.Content
	if d.next.SeenItems == nil {
		d.next.SeenItems = map[string]time.Time{}
	}
	var added, edited tally
	addedByKind := map[forge.ItemKind]int{}
	ties := map[forge.ItemKind][]*forge.Item{}
	olderLate := map[forge.ItemKind][]*forge.Item{}
	unsubmitted := 0
	for i := range c.Items {
		it := &c.Items[i]
		if d.unsubmitted(it) {
			unsubmitted++
			continue
		}
		prevEdit, known := d.in.Prev.SeenItems[it.ID]
		switch {
		case known:
			if it.EditedAt.After(prevEdit) {
				edited.count(it)
			}
		case it.CreatedAt.After(d.in.Prev.NewestItemAt):
			added.count(it)
			addedByKind[it.Kind]++
		case d.tiedWithSeen(it):
			ties[it.Kind] = append(ties[it.Kind], it)
		case d.lateSubmitted(it.Kind):
			olderLate[it.Kind] = append(olderLate[it.Kind], it)
		}
		d.next.SeenItems[it.ID] = it.EditedAt
		if it.CreatedAt.After(d.next.NewestItemAt) {
			d.next.NewestItemAt = it.CreatedAt
		}
	}
	totals := maps.Clone(c.Totals)
	if n, ok := totals[forge.Review]; ok {
		totals[forge.Review] = max(0, n-unsubmitted)
	}
	kinds := slices.Concat(slices.Collect(maps.Keys(ties)), slices.Collect(maps.Keys(olderLate)))
	slices.Sort(kinds)
	for _, kind := range slices.Compact(kinds) {
		if _, ok := totals[kind]; !ok {
			for _, it := range ties[kind] {
				added.count(it)
				addedByKind[kind]++
			}
			continue
		}
		unexplained := totals[kind] - d.in.Prev.Totals[kind] - addedByKind[kind]
		for _, candidates := range [][]*forge.Item{ties[kind], olderLate[kind]} {
			for _, it := range slices.Backward(candidates) {
				if unexplained <= 0 {
					break
				}
				added.count(it)
				addedByKind[kind]++
				unexplained--
			}
		}
	}
	d.next.Totals = totals
	added.report(d, ItemsAdded)
	edited.report(d, ItemsEdited)

	// Per kind, a total below what was known plus what was found means
	// deletions; above it, items the window did not hold. A deletion and an
	// addition in one cycle leave the total unchanged and are both seen.
	unexamined := 0
	for _, kind := range slices.Sorted(maps.Keys(totals)) {
		gap := d.in.Prev.Totals[kind] + addedByKind[kind] - totals[kind]
		switch {
		case gap > 0:
			d.add(Fact{Kind: ItemsDeleted, Count: gap, ItemKind: kind})
		case gap < 0:
			unexamined -= gap
		}
	}
	if unexamined > 0 {
		d.add(Fact{Kind: ActivityUnexamined, Count: unexamined})
	}
}

// tiedWithSeen reports whether it was created in the same instant as the
// newest item seen before. With no item seen before there is no tie: an item
// of no known creation time, as GitLab's approvals are, is not taken for one.
func (d *differ) tiedWithSeen(it *forge.Item) bool {
	prev := d.in.Prev.NewestItemAt
	return !prev.IsZero() && it.CreatedAt.Equal(prev)
}

// labels compares the current label set with the delivered one, naming as
// actor whoever the read's timeline says last made each change. Additions
// are grouped before removals. A truncated set says nothing about the
// labels it lacks: it changes nothing and marks the delivered set unknown,
// and the next complete set replaces it silently.
func (d *differ) labels() {
	if d.in.Cur.LabelsTruncated {
		d.next.LabelsUnknown = true
		return
	}
	cur := map[string]bool{}
	for _, l := range d.in.Cur.Labels {
		cur[l] = true
	}
	d.next.Labels = slices.Sorted(maps.Keys(cur))
	if d.in.Prev.LabelsUnknown {
		d.next.LabelsUnknown = false
		return
	}
	prev := map[string]bool{}
	for _, l := range d.in.Prev.Labels {
		prev[l] = true
	}

	type group struct {
		kind  FactKind
		login string
	}
	var groups []group
	names := map[group][]string{}
	actors := map[group]forge.Actor{}
	note := func(kind FactKind, event forge.EventKind, name string) {
		actor := d.lastEvent(event, name)
		g := group{kind, actor.Login}
		if _, ok := names[g]; !ok {
			groups = append(groups, g)
			actors[g] = actor
		}
		names[g] = append(names[g], name)
	}
	for _, name := range slices.Sorted(maps.Keys(cur)) {
		if !prev[name] {
			note(LabelsAdded, forge.Labeled, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(prev)) {
		if !cur[name] {
			note(LabelsRemoved, forge.Unlabeled, name)
		}
	}
	for _, g := range groups {
		d.add(Fact{Kind: g.kind, Actor: actors[g], Names: names[g]})
	}
}

// head reports a new head commit, naming the pusher when a force-push to
// exactly that commit is recorded, and moves the CI record to the new head.
func (d *differ) head() {
	cur := d.in.Cur.HeadOID
	d.next.HeadOID = cur
	if cur == "" || cur == d.in.Prev.HeadOID {
		return
	}
	f := Fact{Kind: HeadChanged, Value: ValuePushed, HeadOID: cur}
	if d.in.Content != nil {
		for _, e := range slices.Backward(d.in.Content.Events) {
			if e.Kind == forge.ForcePushed && e.After == cur {
				f.Actor, f.Value = e.Actor, ValueForcePushed
				break
			}
		}
	}
	d.add(f)

	if len(d.in.Prev.HeadChecks) > 0 {
		d.next.PrevHeadChecks = slices.Clone(d.in.Prev.HeadChecks)
	}
	d.next.HeadChecks = nil
	d.next.FailingChecks = nil
	d.next.FailingRollup = ""
	d.next.GreenReported = false
	d.next.GreenSince = time.Time{}
	d.next.SettledSince = time.Time{}
}
