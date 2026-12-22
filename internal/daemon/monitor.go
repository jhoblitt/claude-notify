package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// OutcomeTooManyMonitors refuses a monitor request while monitor.MaxMonitors
// monitors are attached.
const OutcomeTooManyMonitors = "too_many_monitors"

// The kinds of line a monitor shows.
const (
	LineSweep   = "sweep"
	LineFact    = "fact"
	LineQueued  = "queued"
	LineHeld    = "held"
	LineDropped = "dropped"
	LineWaiting = "waiting"
	LineSent    = "sent"
	LineDone    = "done"
	LineBound   = "bound"
	LineCap     = "cap"
	LineHost    = "host"
	LineMonitor = "monitor"
)

// MonitorBody is the body of a monitor request. Session limits the lines to
// those of the session with that id, or else the one session whose id
// begins with it, as status's does; Replay is how many recent lines come
// first, at most monitor.Keep.
type MonitorBody struct {
	Session string `json:"session,omitzero"`
	Replay  int    `json:"replay,omitzero"`
}

// MonitorFrame is one line of a monitor's stream, every word of it composed
// by the daemon: a Kind from the Line constants, the thread, session or
// host it is about, reduced, or nothing, and the fixed words of Text with
// the reduced names in it. At is when the event happened.
type MonitorFrame struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Subject string    `json:"subject,omitzero"`
	Text    string    `json:"text"`
}

// shortID is how much of a session's id a monitor shows of a session the
// live listing gives no name.
const shortID = 8

// Open answers a monitor request: it attaches a monitor to the daemon's
// event log and returns the feed of its lines, the replay first.
func (d *Daemon) Open(ctx context.Context, r control.Request) (control.Response, control.Feed) {
	var body MonitorBody
	if len(r.Body) > 0 && json.Unmarshal(r.Body, &body) != nil {
		return refuse(OutcomeBadBody), nil
	}
	var match func(*monitor.Event) bool
	if body.Session != "" {
		id, outcome := d.pick(body.Session, d.knownSessions())
		if outcome != "" {
			return refuse(outcome), nil
		}
		match = func(e *monitor.Event) bool { return e.Session == id }
	}
	m, replay, err := d.deps.Events.Attach(min(max(body.Replay, 0), monitor.Keep), match)
	if errors.Is(err, monitor.ErrFull) {
		return refuse(OutcomeTooManyMonitors), nil
	}
	if err != nil {
		d.log.ErrorContext(ctx, "attaching a monitor failed", slog.Any("error", err))
		return control.Response{Outcome: control.OutcomeInternal}, nil
	}
	return reply(OutcomeOK, nil), &feed{d: d, m: m, replay: replay}
}

// knownSessions are the sessions status knows: registered, bound, or held
// by the deliverer.
func (d *Daemon) knownSessions() map[string]bool {
	d.mu.Lock()
	ids := maps.Clone(d.registered)
	d.mu.Unlock()
	for _, b := range d.deps.Store.Bindings() {
		ids[b.Session] = true
	}
	statuses := d.deps.Deliverer.Status()
	for i := range statuses {
		ids[statuses[i].Session] = true
	}
	return ids
}

// feed is one monitor's lines: its replay, then what its monitor receives,
// each rendered only when it is to be written.
type feed struct {
	d      *Daemon
	m      *monitor.Monitor
	replay []monitor.Event
	queued []MonitorFrame
}

// Next returns the next line, waiting for one until ctx ends.
func (f *feed) Next(ctx context.Context) (any, bool) {
	for len(f.queued) == 0 {
		if len(f.replay) > 0 {
			e := f.replay[0]
			f.replay = f.replay[1:]
			f.queued = append(f.queued, f.render(&e)...)
			continue
		}
		it, ok := f.m.Next(ctx)
		if !ok {
			return nil, false
		}
		if it.Missed > 0 {
			f.queued = append(f.queued, MonitorFrame{
				At: f.d.deps.Clock.Now(), Kind: LineMonitor, Text: "missed " + count(it.Missed, "event", "events"),
			})
		}
		if it.Event != nil {
			f.queued = append(f.queued, f.render(it.Event)...)
		}
	}
	fr := f.queued[0]
	f.queued = f.queued[1:]
	return fr, true
}

// Close detaches the feed's monitor.
func (f *feed) Close() { f.m.Close() }

// render words e as the lines it shows: one, or none for an event of a
// kind it does not know, and for a fact, or its decision, that a digest
// prints no line of its own for.
func (f *feed) render(e *monitor.Event) []MonitorFrame {
	d := f.d
	fr := MonitorFrame{At: e.At}
	switch e.Kind {
	case monitor.Sweep:
		fr.Kind = LineSweep
		outcome := e.Outcome
		if _, ok := sweepRank[outcome]; !ok {
			outcome = "unknown"
		}
		fr.Text = outcome + ", " + count(e.Count, "thread", "threads") + " read"
	case monitor.Fact:
		line, ok := d.factLine(e)
		if !ok {
			return nil
		}
		fr.Kind, fr.Subject, fr.Text = LineFact, d.subject(e.Binding.Thread), line
	case monitor.Decided:
		if _, ok := d.factLine(e); !ok {
			return nil
		}
		fr.Subject = d.subject(e.Binding.Thread)
		fr.Kind, fr.Text = decided(e, f.session(e.Session))
	case monitor.Waiting:
		fr.Kind, fr.Subject, fr.Text = f.waiting(e)
	case monitor.Sent:
		fr.Kind, fr.Subject = LineSent, f.session(e.Session)
		fr.Text = count(e.Count, "fact", "facts") + ", " + viaWords(e.Via)
	case monitor.Done:
		fr.Kind, fr.Subject = LineDone, f.session(e.Session)
		fr.Text = "digest completed"
		if e.Count != 1 {
			fr.Text = strconv.Itoa(e.Count) + " digests completed"
		}
	case monitor.Bound:
		fr.Kind, fr.Subject = LineBound, f.session(e.Session)
		fr.Text = d.subject(e.Binding.Thread) + " (" + d.boundFlags(e.Binding) + ")"
	case monitor.Cap:
		fr.Kind, fr.Subject = LineCap, f.session(e.Session)
		fr.Text = "holds " + count(e.Count, "inferred binding", "inferred bindings") + "; no more are inferred"
	case monitor.Host:
		fr.Kind, fr.Subject = LineHost, digest.Reduce(e.Host, maxNameLen)
		fr.Text = "unavailable; its threads are not read until its account can be read"
		if e.Available {
			fr.Text = "available again"
		}
	default:
		return nil
	}
	return []MonitorFrame{fr}
}

// factLine renders the fact e is about, beside the facts decided with it,
// as a digest would; ok is false when a digest prints no line for it.
func (d *Daemon) factLine(e *monitor.Event) (string, bool) {
	batch, i := e.Batch, e.Index
	if batch == nil {
		batch, i = []differ.Fact{e.Fact}, 0
	}
	t := e.Binding.Thread
	return digest.Line(digest.Entry{Binding: e.Binding, Facts: batch, Trusted: d.deps.Policy.Trusted(t.Host, t.Repo)},
		i, d.deps.Policy)
}

// decided words a decision for the session named who.
func decided(e *monitor.Event, who string) (kind, text string) {
	reason := ""
	if r := e.Reason.String(); r != "" {
		reason = ": " + r
	}
	switch e.Disposition {
	case policy.Wake:
		text = "wake, for " + who
		if r := e.Reason.String(); r != "" {
			text = "wake (" + r + "), for " + who
		}
		if e.Note == monitor.NoteNotRegistered {
			text += " (not registered, waiting)"
		}
		return LineQueued, text
	case policy.Suppress:
		return LineDropped, "for " + who + reason + "; never shown"
	}
	return LineHeld, "for " + who + reason + "; waits for its next digest"
}

// waiting words why wake facts wait.
func (f *feed) waiting(e *monitor.Event) (kind, subject, text string) {
	who := f.session(e.Session)
	if e.Note == monitor.NoteBudget {
		return LineHeld, f.d.subject(e.Thread), "for " + who + ": wake budget spent; waits for the budget or its next prompt"
	}
	if e.Note == monitor.NoteNoListing {
		return LineWaiting, "", "the live listing could not be read; no frame written to " +
			count(e.Count, "session", "sessions")
	}
	why := map[monitor.Note]string{
		monitor.NoteNotRegistered: "the session is not registered",
		monitor.NoteBypass:        "its bypass-permissions mode gets no socket digest; its next prompt carries them",
		monitor.NoteInFlight:      "a frame written to it is not yet delivered",
		monitor.NoteNotListed:     "the session is not in the live listing",
		monitor.NoteWriteFailed:   "the frame could not be written",
	}[e.Note]
	switch {
	case e.Note == monitor.NoteUndelivered && e.Until.IsZero():
		why = "frames went undelivered; none goes until it runs a hook"
	case e.Note == monitor.NoteUndelivered:
		why = "a frame went undelivered; one more may go after " + e.Until.Local().Format(time.TimeOnly)
	case e.Note == monitor.NoteIncompleteTurn && e.Until.IsZero():
		why = "turns ended without a stop; none goes until one completes"
	case e.Note == monitor.NoteIncompleteTurn:
		why = "a turn ended without a stop; one more frame may go after " + e.Until.Local().Format(time.TimeOnly)
	case why == "":
		why = "for an unknown reason"
	}
	return LineWaiting, who, "wake facts wait: " + why
}

// viaWords words the path a digest took, by the deliverer's name for it.
func viaWords(via string) string {
	switch via {
	case "socket":
		return "over its socket"
	case "prompt hook":
		return "through its prompt hook"
	case "session-start hook":
		return "through its session-start hook"
	}
	return "by an unknown path"
}

// boundFlags words what kind of binding an automatic path made of b, or
// recorded a backport on, and how it was made, as status marks it.
func (d *Daemon) boundFlags(b registry.Binding) string {
	what := "not opened by the account"
	switch {
	case b.IsBackport():
		what = "backport of #" + strconv.Itoa(b.BackportOf)
		if h := d.host(b.Thread.Host); h != nil {
			if sp, ok := h.decl.SpaceOf(b.Thread.Space); ok {
				what = "backport of " + sp.Sigil + strconv.Itoa(b.BackportOf)
			}
		}
	case b.Own:
		what = "own"
	case b.IsCommitted():
		what = "committed to"
	}
	if b.Explicit() {
		return what + ", explicit"
	}
	return what + ", " + InferredMark(b.Origin.String())
}

// subject names thread t as a monitor shows it: as a digest's header names
// it, after its host, reduced, unless that is the legacy host.
func (d *Daemon) subject(t forge.ThreadRef) string {
	ref := digest.Reference(t, d.deps.Policy)
	if l := d.legacy(); l != nil && strings.EqualFold(t.Host, l.Name) {
		return ref
	}
	return digest.Reduce(t.Host, maxNameLen) + "/" + ref
}

// session names session id as a monitor shows it: by the name the
// deliverer's last live listing gave it, reduced, else by the start of its
// id, reduced; nothing for no session. It reads no listing.
func (f *feed) session(id string) string {
	if id == "" {
		return ""
	}
	if name := sessionName(f.d.deps.Deliverer.ListedName(id)); name != "" {
		return name
	}
	return digest.Reduce(id, shortID)
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// noteSwept records a sweep's outcome and how many of threads it read.
func (d *Daemon) noteSwept(outcome string, threads []*thread) {
	read := 0
	for _, t := range threads {
		if t.readable {
			read++
		}
	}
	d.deps.Events.Emit(monitor.Event{Kind: monitor.Sweep, Outcome: outcome, Count: read})
}

// noteDecided records each of decided, b's facts, then its decision and
// why, as queued for b's session, each beside the others as a digest
// words them.
func (d *Daemon) noteDecided(b registry.Binding, decided []policy.Decision) {
	reasons := d.deps.Policy.Explain(decided, b)
	var note monitor.Note
	if _, ok := d.deps.Sessions.Get(b.Session); !ok {
		note = monitor.NoteNotRegistered
	}
	batch := make([]differ.Fact, len(decided))
	for i := range decided {
		batch[i] = decided[i].Fact
		batch[i].Names = slices.Clone(batch[i].Names)
	}
	for i := range decided {
		e := monitor.Event{Session: b.Session, Thread: b.Thread, Binding: b, Fact: decided[i].Fact, Batch: batch, Index: i}
		e.Kind = monitor.Fact
		d.deps.Events.Emit(e)
		e.Kind, e.Disposition, e.Note = monitor.Decided, decided[i].Disposition, note
		if i < len(reasons) {
			e.Reason = reasons[i]
		}
		d.deps.Events.Emit(e)
	}
}

// noteCap records that session holds the most inferred bindings allowed.
func (d *Daemon) noteCap(session string) {
	d.deps.Events.Emit(monitor.Event{Kind: monitor.Cap, Session: session, Count: d.cfg.MaxInferredPerSession})
}

// noteBound records b, which inference stored when stored is set.
func (d *Daemon) noteBound(stored bool, b registry.Binding) {
	if stored {
		d.deps.Events.Emit(monitor.Event{Kind: monitor.Bound, Session: b.Session, Thread: b.Thread, Binding: b})
	}
}

// noteHost records that h became available, or unavailable.
func (d *Daemon) noteHost(h *hostState, available bool) {
	d.deps.Events.Emit(monitor.Event{Kind: monitor.Host, Host: h.Name, Available: available})
}

// noteUnavailable records each host unavailable as the daemon starts.
func (d *Daemon) noteUnavailable() {
	for _, h := range d.hosts {
		if h.unavailable {
			d.noteHost(h, false)
		}
	}
}

// SweepOutcomes returns the outcomes a sweep ends with, best first: the
// ones a monitor's sweep line shows.
func SweepOutcomes() []string {
	out := slices.Collect(maps.Keys(sweepRank))
	slices.SortFunc(out, func(a, b string) int { return sweepRank[a] - sweepRank[b] })
	return out
}

var _ control.Streamer = (*Daemon)(nil)
