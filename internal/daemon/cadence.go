package daemon

import (
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// threadMemory is what the daemon has seen and read of one thread since it
// started. It lives in memory only, so the first sweep after a start reads
// every thread in full.
type threadMemory struct {
	contentRead bool
	updatedAt   time.Time // the thread's updatedAt at the last content read used

	// The head and rollup the last detection showed, and when either was
	// last seen to change.
	seen                 bool
	seenHead, seenRollup string
	changedAt            time.Time

	ciRead           bool
	ciHead, ciRollup string    // the detection's at the last CI read used
	ciAt             time.Time // when that read was made
	// runningSince is when a check was first seen running on ciHead; zero
	// when the last CI read showed none running.
	runningSince time.Time

	// misses counts the consecutive sweeps without a usable read.
	misses int
}

// see notes the head and rollup det shows, and when either changed.
func (m *threadMemory) see(det forge.Detection, now time.Time) {
	if m.seen && (det.HeadOID != m.seenHead || det.Rollup != m.seenRollup) {
		m.changedAt = now
	}
	m.seen, m.seenHead, m.seenRollup = true, det.HeadOID, det.Rollup
}

// readChecks notes a CI read of det's head made at now, its checks judged
// running by decl; with no CI declared, none is running.
func (m *threadMemory) readChecks(decl *forge.Declaration, det forge.Detection, checks []forge.Check, now time.Time) {
	if det.HeadOID != m.ciHead {
		m.runningSince = time.Time{}
	}
	m.ciRead, m.ciHead, m.ciRollup, m.ciAt = true, det.HeadOID, det.Rollup, now
	switch {
	case decl.CI == nil || !slices.ContainsFunc(checks, decl.CI.Running):
		m.runningSince = time.Time{}
	case m.runningSince.IsZero():
		m.runningSince = now
	}
}

// contentDue: updatedAt moved since the last content read, none was made
// since start, or a binding needs a baseline. Labels, pushes and state
// changes all move updatedAt, so none of them is diffed without content.
func (m *threadMemory) contentDue(det forge.Detection, baseline bool) bool {
	return baseline || !m.contentRead || !det.UpdatedAt.Equal(m.updatedAt)
}

// records is what a thread's bindings' observed records say about reading
// its checks.
type records struct {
	baseline bool // some binding needs a baseline
	// waitUntil is the latest time a record waits for green to be reported:
	// its green or settled time plus the longer of the two waits, plus one
	// interval, so the first sweep at or after the wait's end, the first that
	// can report, still reads.
	waitUntil time.Time
	// green: every record reports the current head green.
	green bool
}

// ciDue: a pull request's checks are read at once when its head or rollup
// changed since the last read, when none was made since start, and for a
// baseline; every sweep for FastCIWindow after the head or rollup was seen
// to change, while a check is running for at most RunningBound, and while a
// record waits for green to be reported; and otherwise every SlowCI, except
// for a head every record reports green. updatedAt does not move on check
// results, which is why CI has a cadence of its own.
func (m *threadMemory) ciDue(decl *forge.Declaration, det forge.Detection, r records, now time.Time, cfg Config) bool {
	switch {
	case !hasHead(decl, det):
		return false
	case r.baseline || !m.ciRead || det.HeadOID != m.ciHead || det.Rollup != m.ciRollup:
		return true
	case within(m.changedAt, cfg.FastCIWindow, now),
		within(m.runningSince, cfg.RunningBound, now),
		!now.After(r.waitUntil):
		return true
	case r.green:
		return false
	}
	return now.Sub(m.ciAt) >= cfg.SlowCI
}

// within reports whether now is less than d after since, a time that is set.
func within(since time.Time, d time.Duration, now time.Time) bool {
	return !since.IsZero() && now.Sub(since) < d
}

// note adds one binding's record, or its absence, to r.
func (r *records) note(rec differ.Delivered, ok bool, det forge.Detection, cfg Config) {
	if needsBaseline(rec, ok) {
		r.baseline, r.green = true, false
		return
	}
	r.green = r.green && rec.HeadOID == det.HeadOID && rec.GreenReported
	if rec.GreenReported {
		return
	}
	anchor := rec.GreenSince
	if anchor.IsZero() {
		anchor = rec.SettledSince
	}
	if anchor.IsZero() {
		return
	}
	if until := anchor.Add(max(cfg.Grace, cfg.FewerChecksWait) + cfg.Interval); until.After(r.waitUntil) {
		r.waitUntil = until
	}
}

// hasHead reports whether det is of a kind decl declares with a head, the
// only kind of thread that has checks, and has a head commit.
func hasHead(decl *forge.Declaration, det forge.Detection) bool {
	return decl.KindOf(det.Kind).Head && det.HeadOID != ""
}

// needsBaseline: no record, or one that never stated a level because the
// thread was unreadable from the start.
func needsBaseline(rec differ.Delivered, ok bool) bool {
	return !ok || rec.State == ""
}
