package differ

import (
	"maps"
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// A check has a conclusion once it has completed. A completed check that
// neither passed nor failed (STALE, say) blocks green without failing;
// ACTION_REQUIRED waits for a person and blocks nothing.
var (
	passing = map[string]bool{"SUCCESS": true, "NEUTRAL": true, "SKIPPED": true}
	failing = map[string]bool{
		"FAILURE": true, "TIMED_OUT": true,
		"CANCELLED":       true, //nolint:misspell // GitHub's CheckConclusionState spelling
		"STARTUP_FAILURE": true, "ERROR": true,
	}
)

// Running reports whether c is actually running: started and not finished.
// A check queued, requested, pending or waiting for approval has not
// started and can stay so indefinitely.
func Running(c forge.Check) bool {
	return c.Conclusion == "" && c.Status == "IN_PROGRESS"
}

// checkSet is one head's checks by name, the latest result for a name
// winning. Two workflows with a job of the same name collapse into one
// check here, so GitHub's rollup has the last word on failing (see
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
	// awaiting checks wait for a person: status WAITING, or concluded
	// ACTION_REQUIRED. They can wait indefinitely and do not block green.
	awaiting int
	// other checks completed neither passing nor failing.
	other int
}

func (cs checkSet) level() ciLevel {
	var l ciLevel
	for _, name := range cs.names() {
		c := cs[name]
		switch {
		case passing[c.Conclusion]:
			l.passed++
		case failing[c.Conclusion]:
			l.failing = append(l.failing, name)
		case c.Conclusion == "ACTION_REQUIRED":
			l.awaiting++
		case c.Conclusion != "":
			l.other++
		case Running(c):
			l.inProgress++
		case c.Status == "WAITING":
			l.awaiting++
		default:
			// QUEUED, REQUESTED and PENDING are all yet to start.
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

// failingRollups are the rollup states in which GitHub counts a head as
// failing.
var failingRollups = map[string]bool{"FAILURE": true, "ERROR": true}

// failingRollup returns the current head's rollup state when it is failing,
// and "" otherwise.
func (d *differ) failingRollup() string {
	if failingRollups[d.in.Cur.Rollup] {
		return d.in.Cur.Rollup
	}
	return ""
}

// judged reports whether the head counts as settled, and as green, which
// is settled with at least one check passed: l must be settled, GitHub's
// rollup must not be failing, and every check must have been read.
func (d *differ) judged(l ciLevel) (settled, green bool) {
	settled = l.settled() && d.failingRollup() == "" && !d.in.ChecksIncomplete
	return settled, settled && l.passed > 0
}

// freshChecks returns the CI read's results when there was one and it was
// for the current head.
func (d *differ) freshChecks() (checkSet, bool) {
	if d.in.Checks == nil || d.in.ChecksHeadOID != d.in.Cur.HeadOID {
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
// Pending is never reported. Runs after head, which resets the record on a
// new head.
func (d *differ) ci(grace, fewerChecksWait time.Duration) {
	cs, ok := d.freshChecks()
	if !ok {
		return
	}
	l := cs.level()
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
