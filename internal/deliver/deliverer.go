// Package deliver gets facts to Claude Code sessions and learns whether
// they arrived. Each session has a durable queue of facts; a fact leaves it
// only when a digest that carried it completes. Digests go over the
// session's socket, written only by Flush, or back through the session's
// own hooks; receipts come from those hooks.
package deliver

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

//go:generate go tool counterfeiter -generate

// Sender writes one frame to a session's socket.
//
//counterfeiter:generate . Sender
type Sender interface {
	Send(ctx context.Context, r session.Registration, from, text string) error
}

// Lister reads the live-session listing.
//
//counterfeiter:generate . Lister
type Lister interface {
	Live(ctx context.Context) ([]session.Live, error)
}

// Sessions finds a registered session: *session.Directory.
//
//counterfeiter:generate . Sessions
type Sessions interface {
	Get(id string) (session.Registration, bool)
}

// Budget checks wakes against the wake budgets and records the ones that
// went out: *policy.Policy.
//
//counterfeiter:generate . Budget
type Budget interface {
	CheckWake(session string, t forge.ThreadRef, f differ.Fact, now time.Time) bool
	CommitWake(session string, wakes []policy.ThreadWake, now time.Time)
}

// Trust says whether a path on a host is trusted: *policy.Policy.
//
//counterfeiter:generate . Trust
type Trust interface {
	Trusted(host, path string) bool
}

// Store is the part of *registry.Store the deliverer uses. Delivered is
// the observed record, read only for level statements. SetInFlight and
// TakeInFlight carry the digests in flight across a clean restart
// (inflight.go).
//
//counterfeiter:generate . Store
type Store interface {
	Bindings() []registry.Binding
	Delivered(session string, t forge.ThreadRef) (differ.Delivered, bool)
	Pending(session string) []differ.Fact
	SetPending(session string, facts []differ.Fact) error
	SetInFlight(session string, facts []differ.Fact, open []registry.OpenDigest) error
	TakeInFlight(session string) []registry.OpenDigest
}

// Clock tells the time.
//
//counterfeiter:generate . Clock
type Clock interface {
	Now() time.Time
}

// From is the sender name every frame carries.
const From = "claude-notify"

// The hook events OnHook accepts.
const (
	EventSessionStart = "session-start"
	EventPrompt       = "user-prompt-submit"
	EventStop         = "stop"
	// EventAck: the hook printed the context of the reply whose Token the
	// event carries as AckToken.
	EventAck = "ack"
)

// ModeBypass is the permission mode that never gets a socket digest.
const ModeBypass = "bypassPermissions"

// HookEvent is one hook run reported to the daemon. Mode is set on a
// prompt event, Source on a session-start event, AckToken on an ack event;
// At is when the hook ran.
type HookEvent struct {
	Session, Event, Prompt, Mode, Source, AckToken string
	At                                             time.Time
}

// HookReply is what a hook prints. An empty Context prints nothing. A
// non-empty Token is what the hook acknowledges with an ack event once it
// has printed Context.
type HookReply struct {
	Context, Token string
}

// Options are the deliverer's deadlines and limits. A zero field takes its
// value from DefaultOptions.
type Options struct {
	// IdleDeadline: a written frame not delivered after the session has
	// been seen idle this long is undelivered.
	IdleDeadline time.Duration
	// RetryGap: after one undelivered frame, or one turn that ended without
	// a stop, the one more frame allowed waits this long.
	RetryGap time.Duration
	// EndConfirm: a session in a turn with a digest of ours must be seen
	// idle on every status check for this long before the turn is taken as
	// ended without a stop. It must exceed the hook command's 2 s
	// deadline, so a stop on its way is not overtaken.
	EndConfirm time.Duration
	// StartGrace: a session-start digest's wake facts go to the socket when
	// no turn has begun this long after it was acknowledged.
	StartGrace time.Duration
	// AckDeadline: a hook reply not acknowledged this long after it was
	// made gives its facts back.
	AckDeadline time.Duration
	// StatusInterval: how often a session with a digest open is checked in
	// the live listing.
	StatusInterval time.Duration
	// SendTimeout bounds one frame write; ListTimeout one listing read.
	SendTimeout time.Duration
	ListTimeout time.Duration
	// MaxChars caps a digest's length, on both paths.
	MaxChars int
}

// DefaultOptions returns the starting values.
func DefaultOptions() Options {
	return Options{
		IdleDeadline:   10 * time.Second,
		RetryGap:       time.Hour,
		EndConfirm:     10 * time.Second,
		StartGrace:     2 * time.Minute,
		AckDeadline:    5 * time.Second,
		StatusInterval: 5 * time.Second,
		SendTimeout:    5 * time.Second,
		ListTimeout:    10 * time.Second,
		MaxChars:       8000,
	}
}

func (o Options) withDefaults() Options {
	d := DefaultOptions()
	pick := func(v *time.Duration, def time.Duration) {
		if *v <= 0 {
			*v = def
		}
	}
	pick(&o.IdleDeadline, d.IdleDeadline)
	pick(&o.RetryGap, d.RetryGap)
	pick(&o.EndConfirm, d.EndConfirm)
	pick(&o.StartGrace, d.StartGrace)
	pick(&o.AckDeadline, d.AckDeadline)
	pick(&o.StatusInterval, d.StatusInterval)
	pick(&o.SendTimeout, d.SendTimeout)
	pick(&o.ListTimeout, d.ListTimeout)
	if o.MaxChars <= 0 {
		o.MaxChars = d.MaxChars
	}
	return o
}

// Deps are the deliverer's collaborators. A nil Clock reads the system
// clock; a nil Logger is slog.Default().
type Deps struct {
	Sender   Sender
	Lister   Lister
	Sessions Sessions
	Budget   Budget
	Trust    Trust
	Store    Store
	Clock    Clock
	Authors  digest.Authors
	Logger   *slog.Logger
	// Events, when set, records what the deliverer does.
	Events Events
}

// Deliverer holds every session's queue and open digests. It is safe for
// concurrent use; OnHook never waits on the lister, the sender or the
// budget.
type Deliverer struct {
	deps Deps
	o    Options
	log  *slog.Logger

	mu       sync.Mutex
	sessions map[string]*sessionState
	// asOf holds, by host in lower case, the time of the host's last
	// successful detection read, from Swept.
	asOf map[string]time.Time
	// names are the names the last live listing read gave sessions, by id;
	// noListing is set once a flush's failed listing read was recorded,
	// until a read succeeds.
	names     map[string]string
	noListing bool
}

// sessionState is one session's queue, open digests and socket state. In
// memory only, except the queue's facts, which the store mirrors.
type sessionState struct {
	queue   []queued
	digests []*openDigest
	// returned holds the tokens of the latest socket digests given back, so
	// a prompt that arrives holding one gets a superseded reply.
	returned []string
	mode     string // last reported by a prompt hook
	// undelivered counts frames never delivered; any hook clears it.
	undelivered retry
	// turns counts consecutive turns that ended without a stop while a
	// digest of ours was open in them; only a stop clears it.
	turns      retry
	lastStatus time.Time
	// turnOpen: a prompt began a turn while a digest of ours was open in
	// it (a frame it delivered, a hook reply, the session-start digest),
	// and no stop has ended it.
	turnOpen bool
	// idleFrom is when the session was first seen idle, on every status
	// check since, while turnOpen; zero otherwise.
	idleFrom time.Time
	// noted and notedUntil are the last reason recorded for the session's
	// wake facts getting no frame; budgetNoted the threads whose refusal by
	// the wake budget was recorded. Each is forgotten once its state ends.
	noted       monitor.Note
	notedUntil  time.Time
	budgetNoted map[forge.ThreadRef]bool
}

const maxReturned = 16

// New returns a deliverer over deps. Every fact the store holds for a
// bound session starts waiting, folded.
func New(deps Deps, o Options) *Deliverer {
	if deps.Clock == nil {
		deps.Clock = systemClock{}
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	d := &Deliverer{
		deps: deps, o: o.withDefaults(), log: log, sessions: map[string]*sessionState{}, asOf: map[string]time.Time{},
	}
	for _, b := range deps.Store.Bindings() {
		d.session(context.Background(), b.Session)
	}
	return d
}

// session returns id's state, loading its queue from the store the first
// time, waiting and settled but for the facts of the digests in flight the
// last clean stop kept (takeInFlight): the store can hold a fact that was
// in flight and a later one with the same key. d.mu must be held.
func (d *Deliverer) session(ctx context.Context, id string) *sessionState {
	s, ok := d.sessions[id]
	if !ok {
		facts := d.deps.Store.Pending(id)
		loaded := make([]queued, len(facts))
		for i := range facts {
			loaded[i].fact = facts[i]
		}
		s = &sessionState{queue: loaded}
		d.sessions[id] = s
		d.takeInFlight(id, s)
		d.settle(ctx, id, s, facts)
	}
	return s
}

// Swept records at as the time of host's last successful detection read.
// A digest states as its data's time the oldest of those of its threads'
// hosts, or of every host for a digest with no thread, that have been
// swept; nothing else moves it. While none of them has been, a digest says
// its data was read before the daemon started.
func (d *Deliverer) Swept(host string, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asOf[strings.ToLower(host)] = at
}

// sweptAt returns the oldest time Swept recorded for the hosts of gs'
// threads, or for every host when gs is empty, and whether any of them has
// been swept. d.mu must be held.
func (d *Deliverer) sweptAt(gs []*group) (time.Time, bool) {
	hosts := slices.Collect(maps.Keys(d.asOf))
	if len(gs) > 0 {
		hosts = hosts[:0]
		for _, g := range gs {
			hosts = append(hosts, strings.ToLower(g.key.Host))
		}
	}
	var oldest time.Time
	found := false
	for _, h := range hosts {
		if at, ok := d.asOf[h]; ok && (!found || at.Before(oldest)) {
			oldest, found = at, true
		}
	}
	return oldest, found
}

// Offer queues one binding's decided facts for session, folded into what
// waits, and has them in the store before it returns. Wake and hold
// decisions set Fact.Wake; a suppressed fact removes the waiting fact it
// would have replaced. On error the queue is as it was.
func (d *Deliverer) Offer(ctx context.Context, sessionID string, decided []policy.Decision) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.session(ctx, sessionID)
	next := slices.Clone(s.queue)
	for i := range decided {
		dec := &decided[i]
		f := dec.Fact
		f.Names = slices.Clone(f.Names)
		if dec.Disposition == policy.Suppress {
			next = suppress(next, f)
			continue
		}
		// An unknown disposition holds: a fact is never dropped by mistake.
		f.Wake = dec.Disposition == policy.Wake
		next = fold(next, f)
	}
	if sameFacts(s.queue, next) {
		return nil
	}
	if err := d.save(sessionID, next); err != nil {
		return fmt.Errorf("queueing facts: %w", err)
	}
	s.queue = next
	return nil
}

// Hold clears the wake mark on session's waiting facts for thread t, so a
// muted thread's facts already queued wait for the session's next digest
// instead of waking it. Facts in flight are left as they are, and lose the
// mark if they are given back. On error the queue is as it was.
func (d *Deliverer) Hold(ctx context.Context, sessionID string, t forge.ThreadRef) error {
	return d.rewrite(ctx, sessionID, func(q []queued) []queued {
		for i := range q {
			if q[i].waiting() && forge.SameThread(q[i].fact.Thread, t) {
				q[i].fact.Wake = false
			}
		}
		return q
	})
}

// Drop removes session's waiting facts for thread t, which the session is
// no longer bound to. Facts in flight are left to complete, and are
// discarded if they are given back. On error the queue is as it was.
func (d *Deliverer) Drop(ctx context.Context, sessionID string, t forge.ThreadRef) error {
	return d.rewrite(ctx, sessionID, func(q []queued) []queued {
		return slices.DeleteFunc(q, func(e queued) bool { return e.waiting() && forge.SameThread(e.fact.Thread, t) })
	})
}

// rewrite applies change to a copy of session's queue and saves the result
// when its facts changed.
func (d *Deliverer) rewrite(ctx context.Context, sessionID string, change func([]queued) []queued) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.session(ctx, sessionID)
	next := change(slices.Clone(s.queue))
	if sameFacts(s.queue, next) {
		return nil
	}
	if err := d.save(sessionID, next); err != nil {
		return fmt.Errorf("saving the queue: %w", err)
	}
	s.queue = next
	return nil
}

// save sets q as session's queue in the store, which the daemon flushes.
func (d *Deliverer) save(sessionID string, q []queued) error {
	return d.deps.Store.SetPending(sessionID, factsOf(q))
}

// settle readies s's waiting facts after some came back or left, or before
// a digest is composed from them: it refolds them, takes the wake mark off
// those of threads the session has muted, and discards those of threads it
// is not bound to but a binding change, which is told once in a block of
// its own. It saves the queue when its facts changed. A failed save is
// logged: the queue in memory stands, and the next save carries it.
func (d *Deliverer) settle(ctx context.Context, sessionID string, s *sessionState, before []differ.Fact) {
	if gone := s.tidy(sessionID, d.deps.Store.Bindings()); gone > 0 {
		d.log.InfoContext(ctx, "facts of threads the session is not bound to discarded",
			slog.String("session", sessionID), slog.Int("facts", gone))
	}
	if reflect.DeepEqual(before, factsOf(s.queue)) {
		return
	}
	if err := d.save(sessionID, s.queue); err != nil {
		d.log.ErrorContext(ctx, "saving queue failed", slog.String("session", sessionID), slog.Any("error", err))
	}
}

// tidy is settle's change to s's queue, in memory only, against bindings;
// it returns how many facts it discarded.
func (s *sessionState) tidy(sessionID string, bindings []registry.Binding) (discarded int) {
	s.queue = refold(s.queue)
	n := len(s.queue)
	s.queue = slices.DeleteFunc(s.queue, func(e queued) bool {
		_, bound := bindingOf(bindings, sessionID, e.fact.Thread)
		return e.waiting() && !bound && e.fact.Kind != differ.BindingChanged
	})
	for i := range s.queue {
		if b, ok := bindingOf(bindings, sessionID, s.queue[i].fact.Thread); ok && b.Muted && s.queue[i].waiting() {
			s.queue[i].fact.Wake = false
		}
	}
	return n - len(s.queue)
}

// Flush writes at most one digest to each session that has waiting wake
// facts and may take one: registered, not known to be in bypass mode, no
// frame written and not yet delivered, allowed by both its retry counts,
// and confirmed by pid and id in the live listing just before the write.
// The budget is checked last, once per thread with waiting wake facts;
// nothing is written when it allows none, and the one wake is committed
// only once the frame is written.
func (d *Deliverer) Flush(ctx context.Context) {
	now := d.deps.Clock.Now()
	type candidate struct {
		id  string
		reg session.Registration
	}
	var cands []candidate
	d.mu.Lock()
	for _, id := range slices.Sorted(maps.Keys(d.sessions)) {
		s := d.sessions[id]
		if !s.wantsSocket(now) {
			d.noteHeldBack(id, s, now)
			continue
		}
		if reg, ok := d.deps.Sessions.Get(id); ok && !s.bypass(reg) {
			cands = append(cands, candidate{id, reg})
		} else {
			d.noteUnregistered(id, s, ok)
		}
	}
	d.mu.Unlock()
	if len(cands) == 0 {
		return
	}
	live, err := d.list(ctx)
	if err != nil {
		d.log.WarnContext(ctx, "reading the live listing failed; no frame written",
			slog.String("reason", session.ListingFailure(err)))
		d.noteNoListing(len(cands))
		return
	}
	for i := range cands {
		d.flushSession(ctx, cands[i].id, cands[i].reg, live)
	}
}

func (d *Deliverer) flushSession(ctx context.Context, id string, reg session.Registration, live []session.Live) {
	note := monitor.NoteNone
	defer func() { d.noteFlushed(id, note) }()
	entry, ok := liveEntry(live, id, reg.PID)
	if !ok || entry.PID != reg.PID {
		d.log.InfoContext(ctx, "session not confirmed in the live listing; no frame written",
			slog.String("session", id), slog.Int("pid", reg.PID))
		note = monitor.NoteNotListed
		return
	}
	now := d.deps.Clock.Now()
	d.mu.Lock()
	s := d.sessions[id]
	if s == nil || !s.wantsSocket(now) || s.bypass(reg) {
		d.mu.Unlock()
		return
	}
	asks := s.budgetAsks(id, d.deps.Store.Bindings())
	d.mu.Unlock()
	if len(asks) == 0 {
		// Only facts of threads no longer bound wait to wake it.
		return
	}

	allowed := map[forge.ThreadRef]bool{}
	for i := range asks {
		if d.deps.Budget.CheckWake(id, asks[i].Thread, asks[i].Fact, now) {
			allowed[asks[i].Thread] = true
		}
	}
	d.noteBudget(id, asks, allowed)
	if len(allowed) == 0 {
		d.log.InfoContext(ctx, "wake budget refused every thread; no frame written", slog.String("session", id))
		return
	}

	d.mu.Lock()
	s = d.sessions[id]
	if s == nil || !s.wantsSocket(now) || s.bypass(reg) {
		d.mu.Unlock()
		return
	}
	od := &openDigest{kind: viaSocket, state: DigestWritten, at: now}
	if entry.Status == session.StatusIdle {
		od.idleSince = now
	}
	text, included, n := d.compose(ctx, id, s, od, composition{allowed: allowed})
	var wakes []policy.ThreadWake
	for i := range asks {
		if t := asks[i].Thread; allowed[t] && slices.Contains(included, t) {
			wakes = append(wakes, asks[i])
		}
	}
	if n == 0 || len(wakes) == 0 {
		s.release(od)
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()

	sendCtx, cancel := context.WithTimeout(ctx, d.o.SendTimeout)
	err := d.deps.Sender.Send(sendCtx, reg, From, text)
	cancel()
	if err == nil {
		d.deps.Budget.CommitWake(id, wakes, now)
		d.log.InfoContext(ctx, "frame written", slog.String("session", id), slog.Int("facts", n))
		d.emit(monitor.Event{Kind: monitor.Sent, Session: id, Count: n, Via: viaSocket.String()})
		return
	}
	// The error names the socket's path, which the session's hook gave.
	d.log.DebugContext(ctx, "writing a frame", slog.String("session", id), slog.Any("error", err))
	d.log.WarnContext(ctx, "writing frame failed", slog.String("session", id), forge.Classify(err).Attr())
	note = monitor.NoteWriteFailed
	d.mu.Lock()
	defer d.mu.Unlock()
	if s = d.sessions[id]; s != nil && s.isOpen(od) && od.state == DigestWritten {
		before := factsOf(s.queue)
		s.giveBack(od)
		s.undelivered.fault(d.deps.Clock.Now(), d.o.RetryGap)
		d.settle(ctx, id, s, before)
	}
}

func (d *Deliverer) list(ctx context.Context) ([]session.Live, error) {
	ctx, cancel := context.WithTimeout(ctx, d.o.ListTimeout)
	defer cancel()
	live, err := d.deps.Lister.Live(ctx)
	if err == nil {
		d.listed(live)
	}
	return live, err
}

// liveEntry finds id in live, preferring the entry with pid.
func liveEntry(live []session.Live, id string, pid int) (session.Live, bool) {
	var found session.Live
	ok := false
	for _, l := range live {
		if l.SessionID != id {
			continue
		}
		if l.PID == pid {
			return l, true
		}
		found, ok = l, true
	}
	return found, ok
}

// wantsSocket: waiting wake facts, no frame written and undelivered, and
// both retry counts allow one.
func (s *sessionState) wantsSocket(now time.Time) bool {
	return slices.ContainsFunc(s.queue, func(e queued) bool { return e.waiting() && e.fact.Wake }) &&
		!slices.ContainsFunc(s.digests, func(od *openDigest) bool { return od.state == DigestWritten }) &&
		s.undelivered.allows(now) && s.turns.allows(now)
}

// bypass: the last mode a prompt hook reported, or else the registration's,
// is bypass.
func (s *sessionState) bypass(reg session.Registration) bool {
	mode := s.mode
	if mode == "" {
		mode = reg.Mode
	}
	return mode == ModeBypass
}

// bindingOf returns session id's binding to t.
func bindingOf(bindings []registry.Binding, id string, t forge.ThreadRef) (registry.Binding, bool) {
	for i := range bindings {
		if bindings[i].Session == id && forge.SameThread(bindings[i].Thread, t) {
			return bindings[i], true
		}
	}
	return registry.Binding{}, false
}

// group is the waiting facts one digest entry would carry: those of one
// binding, or of one unbound thread, however each fact spells it. An
// unbound thread's group holds only binding changes once settled, and is
// rendered as the one line saying the session is no longer bound to it.
type group struct {
	key     forge.ThreadRef // the binding's Thread, or the first spelling seen
	binding registry.Binding
	bound   bool // the session has a binding to the thread
	facts   []differ.Fact
	idx     []int // the facts' positions in the queue
	first   int   // queue position of the first fact
	// firstWake is the queue position of the first wake fact; -1 if none.
	firstWake int
}

// groups collects s's waiting facts that may go into a new digest, by
// entry: each binding or unbound thread has exactly one group, so a
// digest's included threads name its entries one to one. A fact held back
// by an undelivered frame is left out.
func (s *sessionState) groups(id string, bindings []registry.Binding) []*group {
	return s.groupsOf(id, bindings, func(e *queued) bool { return e.waiting() && !s.heldBack(e) })
}

// groupsOf collects, by entry as groups does, the facts of s's queue that
// take accepts.
func (s *sessionState) groupsOf(id string, bindings []registry.Binding, take func(*queued) bool) []*group {
	var out []*group
	find := func(t forge.ThreadRef) *group {
		key, b := t, registry.Binding{Thread: t, Session: id}
		bound, ok := bindingOf(bindings, id, t)
		if ok {
			key, b = bound.Thread, bound
		}
		for _, g := range out {
			if forge.SameThread(g.key, key) {
				return g
			}
		}
		g := &group{key: key, binding: b, bound: ok, first: -1, firstWake: -1}
		out = append(out, g)
		return g
	}
	for i := range s.queue {
		e := &s.queue[i]
		if !take(e) {
			continue
		}
		g := find(e.fact.Thread)
		if g.first < 0 {
			g.first = i
		}
		if e.fact.Wake && g.firstWake < 0 {
			g.firstWake = i
		}
		g.facts = append(g.facts, e.fact)
		g.idx = append(g.idx, i)
	}
	return out
}

// heldBack reports whether waiting fact e would fold with a fact of a
// frame written and not yet delivered. Such a fact goes into no other
// digest until that frame is delivered or given back, so a newer value is
// never told before the older one the frame still carries.
func (s *sessionState) heldBack(e *queued) bool {
	k, rule := keyOf(&e.fact)
	if rule == appendOnly {
		return false
	}
	return slices.ContainsFunc(s.queue, func(o queued) bool {
		if o.in == nil || o.in.state != DigestWritten {
			return false
		}
		ok, _ := keyOf(&o.fact)
		return ok == k
	})
}

// eligible reports whether any waiting fact may go into a new digest.
func (s *sessionState) eligible() bool {
	for i := range s.queue {
		if e := &s.queue[i]; e.waiting() && !s.heldBack(e) {
			return true
		}
	}
	return false
}

// budgetAsks returns, per bound entry with waiting wake facts, oldest wake
// fact first, what to check the budget with: the binding's own Thread, and
// the entry's waiting state change when it is a wake fact, else its oldest
// waiting wake fact.
func (s *sessionState) budgetAsks(id string, bindings []registry.Binding) []policy.ThreadWake {
	gs := slices.DeleteFunc(s.groups(id, bindings), func(g *group) bool { return g.firstWake < 0 || !g.bound })
	slices.SortStableFunc(gs, func(a, b *group) int { return a.firstWake - b.firstWake })
	out := make([]policy.ThreadWake, 0, len(gs))
	for _, g := range gs {
		ask := s.queue[g.firstWake].fact
		for i := range g.facts {
			if g.facts[i].Kind == differ.StateChanged && g.facts[i].Wake {
				ask = g.facts[i]
				break
			}
		}
		out = append(out, policy.ThreadWake{Thread: g.key, Fact: ask})
	}
	return out
}

// composition is what a digest carries besides the waiting facts.
type composition struct {
	// allowed entries, by key, go first, oldest wake fact first among them.
	allowed map[forge.ThreadRef]bool
	// levels are stated after their thread's waiting facts.
	levels     []differ.Fact
	superseded bool
	// preview renders the body only, as a preview shows it.
	preview bool
}

// compose settles s's waiting facts, renders the eligible ones as od under
// a fresh token, opens od, and puts in it exactly the facts of the entries
// the digest included. It returns the text, the included entries' keys,
// and how many queued facts od carries; od is open only when that is not
// zero. d.mu must be held.
func (d *Deliverer) compose(ctx context.Context, id string, s *sessionState, od *openDigest, c composition,
) (text string, included []forge.ThreadRef, carried int) {
	d.settle(ctx, id, s, factsOf(s.queue))
	bindings := d.deps.Store.Bindings()
	od.token = rand.Text()
	dg, gs := d.render(id, s.groups(id, bindings), bindings, c, od.token)
	for _, g := range gs {
		if !slices.Contains(dg.Included, g.key) {
			continue
		}
		included = append(included, g.key)
		for _, i := range g.idx {
			s.queue[i].in = od
			carried++
		}
	}
	if carried > 0 {
		s.digests = append(s.digests, od)
	}
	return dg.Text, included, carried
}

// render orders gs as a digest takes them, the allowed entries of c first,
// adds c's levels, and builds the digest under token. It returns the digest
// and the groups in the order it took them; it changes nothing else.
func (d *Deliverer) render(id string, gs []*group, bindings []registry.Binding, c composition, token string,
) (digest.Digest, []*group) {
	rank := func(g *group) int {
		switch {
		case g.firstWake >= 0 && c.allowed[g.key]:
			return 0
		case g.firstWake >= 0:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(gs, func(a, b *group) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if rank(a) < 2 {
			return a.firstWake - b.firstWake
		}
		return a.first - b.first
	})
	d.currentLevels(id, gs)
	for i := range c.levels {
		l := c.levels[i]
		gi := slices.IndexFunc(gs, func(g *group) bool { return forge.SameThread(g.key, l.Thread) })
		if gi < 0 {
			b, ok := bindingOf(bindings, id, l.Thread)
			if !ok {
				continue
			}
			gs = append(gs, &group{key: b.Thread, binding: b, bound: true})
			gi = len(gs) - 1
		}
		gs[gi].facts = append(gs[gi].facts, l)
	}
	entries := make([]digest.Entry, 0, len(gs))
	for _, g := range gs {
		entries = append(entries, d.entry(g, bindings))
	}
	asOf, swept := d.sweptAt(gs)
	return digest.Build(entries, d.deps.Authors, token, digest.Options{
		AsOf: asOf, BeforeStart: !swept, MaxChars: d.o.MaxChars, Superseded: c.superseded,
		BodyOnly: c.preview,
	}), gs
}

// currentLevels shows each waiting level statement as the binding's
// observed record now states it: a level waits until some digest goes, and
// the level it was queued with may be long out of date by then. The
// queued fact is still what the digest carries; with no record it is
// shown as queued.
func (d *Deliverer) currentLevels(id string, gs []*group) {
	for _, g := range gs {
		for i := range g.facts {
			if g.facts[i].Kind != differ.LevelStated {
				continue
			}
			if rec, ok := d.deps.Store.Delivered(id, g.key); ok && rec.State != "" {
				g.facts[i] = differ.Level(g.key, rec)
			}
		}
	}
}

// entry is g's digest entry.
func (d *Deliverer) entry(g *group, bindings []registry.Binding) digest.Entry {
	if !g.bound {
		return digest.Entry{Binding: g.binding, Facts: g.facts, Unbound: true}
	}
	e := digest.Entry{Binding: g.binding, Facts: g.facts, Trusted: d.deps.Trust.Trusted(g.key.Host, g.key.Repo)}
	if e.Binding.Role == registry.Watcher {
		e.Subscribers = subscribersOf(&g.binding, bindings)
	}
	return e
}

// subscribersOf counts the sessions with a subscriber binding of w's node,
// under any name of the thread, muted or not.
func subscribersOf(w *registry.Binding, bindings []registry.Binding) int {
	sessions := map[string]bool{}
	for i := range bindings {
		b := &bindings[i]
		if b.Role == registry.Subscriber && b.NodeID == w.NodeID && strings.EqualFold(b.Thread.Host, w.Thread.Host) {
			sessions[b.Session] = true
		}
	}
	return len(sessions)
}

// Moved follows the registry's move of a cleared session's records from
// from to to. The daemon calls it when the session-start event of to
// reports the move, before handing that event to OnHook. Both ids' open
// digests are dropped without a fault (their facts are in the store, which
// moved them, and nothing will complete them), their remembered frame
// tokens and retry counts are forgotten, and to's queue is read again from
// the store, all waiting and folded. The permission mode carries over.
func (d *Deliverer) Moved(from, to string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	mode := ""
	if s := d.sessions[from]; s != nil {
		mode = s.mode
	}
	if s := d.sessions[to]; s != nil && s.mode != "" {
		mode = s.mode
	}
	delete(d.sessions, from)
	delete(d.sessions, to)
	d.session(context.Background(), to).mode = mode
}

// SessionStatus is one session's delivery state.
type SessionStatus struct {
	Session string `json:"session"`
	Mode    string `json:"mode,omitzero"`
	// Waiting and WaitingWake count waiting facts; InFlight counts facts in
	// an open digest.
	Waiting     int            `json:"waiting"`
	WaitingWake int            `json:"waiting_wake"`
	InFlight    int            `json:"in_flight"`
	Digests     []DigestStatus `json:"digests,omitzero"`
	// Faults counts undelivered frames: 1 while the one retry waits for
	// RetryAt, 2 while no frame goes until a hook is heard.
	Faults  int       `json:"faults"`
	RetryAt time.Time `json:"retry_at,omitzero"`
	// IncompleteTurns counts consecutive turns that ended without a stop
	// while a digest of ours was open in them: 1 while the one more frame
	// waits for TurnRetryAt, 2 while no frame goes until a stop is heard.
	IncompleteTurns int       `json:"incomplete_turns"`
	TurnRetryAt     time.Time `json:"turn_retry_at,omitzero"`
	// Preview is set by StatusPreviewing for a session it previews.
	Preview *Preview `json:"-"`
}

// DigestStatus is one open digest.
type DigestStatus struct {
	State DigestState `json:"state"`
	Via   string      `json:"via"` // "socket", "prompt hook" or "session-start hook"
	Facts int         `json:"facts"`
	Since time.Time   `json:"since"`
}

// Status reports every session the deliverer holds, by id.
func (d *Deliverer) Status() []SessionStatus { return d.StatusPreviewing(nil) }

// StatusPreviewing is Status with the Preview of each session previewed
// accepts that has facts waiting or in flight, taken under the same lock as
// the counts, so the two agree. Like Status, it changes nothing.
func (d *Deliverer) StatusPreviewing(previewed func(id string) bool) []SessionStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	var bindings []registry.Binding
	if previewed != nil {
		bindings = d.deps.Store.Bindings()
	}
	out := make([]SessionStatus, 0, len(d.sessions))
	for _, id := range slices.Sorted(maps.Keys(d.sessions)) {
		s := d.sessions[id]
		st := SessionStatus{
			Session: id, Mode: s.mode,
			Faults: s.undelivered.faults, IncompleteTurns: s.turns.faults,
		}
		if s.undelivered.faults == 1 {
			st.RetryAt = s.undelivered.at
		}
		if s.turns.faults == 1 {
			st.TurnRetryAt = s.turns.at
		}
		for i := range s.queue {
			e := &s.queue[i]
			switch {
			case !e.waiting():
				st.InFlight++
			case e.fact.Wake:
				st.Waiting++
				st.WaitingWake++
			default:
				st.Waiting++
			}
		}
		for _, od := range s.digests {
			st.Digests = append(st.Digests, DigestStatus{
				State: od.state, Via: od.kind.String(), Facts: s.count(od), Since: od.at,
			})
		}
		if previewed != nil && previewed(id) && st.Waiting+st.InFlight > 0 {
			st.Preview = new(d.preview(id, s, bindings))
		}
		out = append(out, st)
	}
	return out
}

// SocketSender writes frames with session.WriteFrame.
type SocketSender struct{}

// Send writes text to r's socket as one frame from the sender named from,
// after an auth line carrying r's token when it has one.
func (SocketSender) Send(ctx context.Context, r session.Registration, from, text string) error {
	return session.WriteFrame(ctx, r.Socket, r.Token, from, text)
}

// LiveLister reads the live listing with session.ListLive.
type LiveLister struct {
	Run session.CommandRunner
}

// Live runs `claude agents --json` through l.Run and parses it.
func (l LiveLister) Live(ctx context.Context) ([]session.Live, error) {
	return session.ListLive(ctx, l.Run)
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }
