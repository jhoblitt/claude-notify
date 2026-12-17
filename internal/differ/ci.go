package differ

import (
	"maps"
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// checkSet is one head's checks by name, the latest result for a name
// winning. Two workflows with a job of the same name collapse into one
// check here, so the provider's rollup has the last word on failing (see
// failingRollup). Keying checks by workflow as well as name is left for
// later: it needs the GraphQL shape checked against a real re-run.
type checkSet map[string]forge.Check

func (cs checkSet) names() []string {
	return slices.Sorted(maps.Keys(cs))
}

// ciLevel is a head's checks counted by where they stand.
type ciLevel struct {
	failing    []string // sorted
	passed     int
	inProgress int
	queued     int
	// awaiting checks wait for a person. They can wait indefinitely and do
	// not block green.
	awaiting int
	// other checks completed neither passing nor failing; they block green
	// without failing.
	other int
}

func (cs checkSet) level(ci *forge.CI) ciLevel {
	var l ciLevel
	for _, name := range cs.names() {
		switch ci.Classify(cs[name]) {
		case forge.CheckPassed:
			l.passed++
		case forge.CheckFailed:
			l.failing = append(l.failing, name)
		case forge.CheckAwaiting:
			l.awaiting++
		case forge.CheckOther:
			l.other++
		case forge.CheckRunning:
			l.inProgress++
		default:
			l.queued++
		}
	}
	return l
}

// settled: nothing failed, nothing blocks, and nothing is running or
// queued. Checks awaiting approval do not unsettle a head.
func (l ciLevel) settled() bool {
	return len(l.failing) == 0 && l.other == 0 && l.inProgress == 0 && l.queued == 0
}

// failingRollup returns the current head's rollup state when the provider
// counts it failing, and "" otherwise.
func (d *differ) failingRollup() string {
	if d.decl.CI.FailingRollup(d.in.Cur.Rollup) {
		return d.in.Cur.Rollup
	}
	return ""
}

// neutralRollup reports whether the provider counts the current head's
// rollup as neither green nor failing. Call it only when the declaration
// has CI.
func (d *differ) neutralRollup() bool {
	return d.decl.CI.NeutralRollup(d.in.Cur.Rollup)
}

// judged reports whether the head counts as settled, and as green, which
// is settled with at least one check passed: l must be settled, the
// provider's rollup must not be failing, and every check must have been
// read.
func (d *differ) judged(l ciLevel) (settled, green bool) {
	settled = l.settled() && d.failingRollup() == "" && !d.in.ChecksIncomplete
	return settled, settled && l.passed > 0
}

// freshChecks returns the CI read's results when the declaration has CI and
// there was a read for the current head. Every use of the declaration's CI
// is behind it.
func (d *differ) freshChecks() (checkSet, bool) {
	if d.decl.CI == nil || d.in.Checks == nil || d.in.ChecksHeadOID != d.in.Cur.HeadOID {
		return nil, false
	}
	cs := checkSet{}
	for _, c := range d.in.Checks {
		cs[c.Name] = c
	}
	return cs, true
}

// ci reports a changed non-empty failing set at once; a failing rollup
// with no failing check read, without names, once per head and rollup
// state until a named set is reported; and green once per head since the
// last failure reported: after the head has held green for grace and
// covers the previous head's checks, or, when some of those never
// appeared, after the head has been settled for fewerChecksWait and either
// has no checks at all or has held green for grace. A head is never green
// while its rollup fails or some of its checks were not read.
// Pending is never reported. Under a neutral rollup nothing is reported and
// the record keeps the level last judged, a failed check included. Runs
// after head, which resets the record on a new head.
func (d *differ) ci(grace, fewerChecksWait time.Duration) {
	cs, ok := d.freshChecks()
	if !ok || d.neutralRollup() {
		return
	}
	l := cs.level(d.decl.CI)
	n := &d.next
	n.HeadChecks = union(n.HeadChecks, cs.names())

	failing := Fact{Kind: CIFailing, Count: l.inProgress, HeadOID: d.in.Cur.HeadOID}
	if d.in.ChecksIncomplete {
		failing.Value = ValueIncomplete
	}
	rollup := d.failingRollup()
	switch {
	case len(l.failing) > 0:
		if !slices.Equal(l.failing, n.FailingChecks) {
			failing.Names = slices.Clone(l.failing)
			d.add(failing)
			n.GreenReported = false
		}
		n.FailingRollup = ""
	case rollup != "":
		if n.FailingRollup != rollup {
			d.add(failing)
			n.GreenReported = false
		}
		n.FailingRollup = rollup
	default:
		n.FailingRollup = ""
	}
	n.FailingChecks = l.failing

	settled, green := d.judged(l)
	n.SettledSince = since(n.SettledSince, settled, d.in.Now)
	n.GreenSince = since(n.GreenSince, green, d.in.Now)
	if n.GreenReported || n.SettledSince.IsZero() {
		return
	}
	var missing []string
	for _, name := range n.PrevHeadChecks {
		if _, ok := cs[name]; !ok {
			missing = append(missing, name)
		}
	}
	switch {
	case len(missing) == 0 && green && d.in.Now.Sub(n.GreenSince) >= grace:
		d.add(Fact{Kind: CIPassed, HeadOID: d.in.Cur.HeadOID, Count: l.awaiting})
	case len(missing) > 0 && d.in.Now.Sub(n.SettledSince) >= fewerChecksWait &&
		(len(cs) == 0 || green && d.in.Now.Sub(n.GreenSince) >= grace):
		slices.Sort(missing)
		d.add(Fact{
			Kind: CIPassed, HeadOID: d.in.Cur.HeadOID, Count: l.awaiting,
			Value: ValueFewerChecks, Names: missing,
		})
	default:
		return
	}
	n.GreenReported = true
}

// since keeps the time a condition was first seen holding: unchanged while
// it holds, now when it starts, zero when it does not hold.
func since(at time.Time, holds bool, now time.Time) time.Time {
	switch {
	case !holds:
		return time.Time{}
	case at.IsZero():
		return now
	default:
		return at
	}
}

// union returns the sorted union of a and b.
func union(a, b []string) []string {
	set := map[string]bool{}
	for _, s := range a {
		set[s] = true
	}
	for _, s := range b {
		set[s] = true
	}
	return slices.Sorted(maps.Keys(set))
}
