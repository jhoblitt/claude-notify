package policy

import (
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

const day = 24 * time.Hour

// wake is one wake a session was allowed; an exempt one counts toward the
// daily budget only.
type wake struct {
	at     time.Time
	exempt bool
}

// ThreadWake is one thread a digest carried, with the fact its wake was
// checked for.
type ThreadWake struct {
	Thread forge.ThreadRef
	Fact   differ.Fact
}

// CheckWake reports whether a wake for f on thread t may go to session at
// now, by the thread's budget and the session's. It records nothing. The
// first StateChanged fact per thread in any Budgets.ExemptWindow is exempt
// from the hourly budgets, not from the daily one. Thread budgets are
// keyed by t as given, so pass the binding's own Thread: the same thread
// spelled differently has a budget of its own.
func (p *Policy) CheckWake(session string, t forge.ThreadRef, f differ.Fact, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	bs := p.cfg.Budgets
	daily, hourly := 0, 0
	for _, w := range p.sessions[session] {
		if now.Sub(w.at) < day {
			daily++
			if !w.exempt && now.Sub(w.at) < time.Hour {
				hourly++
			}
		}
	}
	switch {
	case daily >= bs.SessionPerDay:
		return false
	case p.exemptOpen(t, f, now):
		return true
	}
	threadHourly := 0
	for _, at := range p.threads[t] {
		if now.Sub(at) < time.Hour {
			threadHourly++
		}
	}
	return threadHourly < bs.ThreadPerHour && hourly < bs.SessionPerHour
}

// CommitWake records one digest that went to session at now carrying
// wakes, the threads whose check allowed them: one wake against the
// session's budgets and one against each thread. A thread whose fact is
// exempt uses its exemption instead of its hourly budget; the session's
// wake is exempt from the hourly budgets only when every thread's was.
// With no wakes it records nothing. now must not run backwards.
func (p *Policy) CommitWake(session string, wakes []ThreadWake, now time.Time) {
	if len(wakes) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	allExempt := true
	for i := range wakes {
		t := wakes[i].Thread
		if p.exemptOpen(t, wakes[i].Fact, now) {
			p.exempt[t] = now
			continue
		}
		allExempt = false
		p.threads[t] = append(recent(p.threads[t], now, time.Hour), now)
	}
	p.sessions[session] = append(recentWakes(p.sessions[session], now, day), wake{at: now, exempt: allExempt})
}

// exemptOpen reports whether f on t may use t's exemption at now. p.mu
// must be held.
func (p *Policy) exemptOpen(t forge.ThreadRef, f differ.Fact, now time.Time) bool {
	if f.Kind != differ.StateChanged {
		return false
	}
	last, used := p.exempt[t]
	return !used || now.Sub(last) >= p.cfg.Budgets.ExemptWindow
}

// expireBudgets drops what no budget window covers any longer. p.mu must
// be held.
func (p *Policy) expireBudgets(now time.Time) {
	for s, ws := range p.sessions {
		if ws = recentWakes(ws, now, day); len(ws) == 0 {
			delete(p.sessions, s)
		} else {
			p.sessions[s] = ws
		}
	}
	for t, ts := range p.threads {
		if ts = recent(ts, now, time.Hour); len(ts) == 0 {
			delete(p.threads, t)
		} else {
			p.threads[t] = ts
		}
	}
	for t, at := range p.exempt {
		if now.Sub(at) >= p.cfg.Budgets.ExemptWindow {
			delete(p.exempt, t)
		}
	}
}

// recent returns the times in ts less than window before now.
func recent(ts []time.Time, now time.Time, window time.Duration) []time.Time {
	return slices.DeleteFunc(ts, func(at time.Time) bool { return now.Sub(at) >= window })
}

func recentWakes(ws []wake, now time.Time, window time.Duration) []wake {
	return slices.DeleteFunc(ws, func(w wake) bool { return now.Sub(w.at) >= window })
}
