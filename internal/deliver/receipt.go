package deliver

import (
	"context"
	"crypto/rand"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// DigestState is where an open digest stands.
type DigestState string

// The states of an open digest. A completed or returned digest is no
// longer open.
const (
	// DigestWritten: a frame was written and no prompt has shown it.
	DigestWritten DigestState = "written"
	// DigestDelivered: a prompt held both of the frame's tokens.
	DigestDelivered DigestState = "delivered"
	// DigestOffered: a hook was given the digest and has not acknowledged
	// printing it.
	DigestOffered DigestState = "offered"
	// DigestAcknowledged: the hook printed it.
	DigestAcknowledged DigestState = "acknowledged"
)

// via is the path a digest took.
type via int

const (
	viaSocket via = iota + 1
	viaPrompt
	viaStart
)

func (v via) String() string {
	switch v {
	case viaSocket:
		return "socket"
	case viaPrompt:
		return "prompt hook"
	case viaStart:
		return "session-start hook"
	}
	return "unknown"
}

// openDigest is a digest whose facts are not yet completed or given back.
type openDigest struct {
	kind  via
	state DigestState
	// token is the sequence token printed in the digest; ack the token its
	// hook acknowledges, for hook digests only.
	token, ack string
	// at is when the digest entered its state, or, for a session-start
	// digest, when its turn began.
	at time.Time
	// turnBegun: a prompt arrived after a session-start digest was
	// acknowledged.
	turnBegun bool
	// idleSince is when a written frame's session was first seen idle in
	// its current idle spell; zero while it is not.
	idleSince time.Time
	// restored: the digest was in flight at the last clean stop. The hooks
	// a session ran while the daemon was down were lost, so a restored
	// digest given back for a missing delivery or stop raises no fault.
	restored bool
}

// inThisTurn: the digest is open in the turn a prompt began: a frame the
// turn delivered, a hook reply, acknowledged or not, or a session-start
// digest the turn read. A frame not yet delivered is watched by its own
// deadline instead.
func (od *openDigest) inThisTurn() bool {
	switch od.kind {
	case viaSocket:
		return od.state == DigestDelivered
	case viaStart:
		return od.turnBegun
	}
	return true
}

// completes: a stop completes the digest.
func (od *openDigest) completes() bool {
	return od.state == DigestDelivered || od.state == DigestAcknowledged
}

func (s *sessionState) isOpen(od *openDigest) bool {
	return slices.Contains(s.digests, od)
}

func (s *sessionState) count(od *openDigest) int {
	n := 0
	for i := range s.queue {
		e := &s.queue[i]
		if e.in == od {
			n++
		}
	}
	return n
}

func (s *sessionState) carriesWake(od *openDigest) bool {
	return slices.ContainsFunc(s.queue, func(e queued) bool { return e.in == od && e.fact.Wake })
}

// release closes od and puts its facts back to waiting. The caller
// refolds.
func (s *sessionState) release(od *openDigest) {
	for i := range s.queue {
		if s.queue[i].in == od {
			s.queue[i].in = nil
		}
	}
	s.digests = slices.DeleteFunc(s.digests, func(o *openDigest) bool { return o == od })
}

// giveBack releases od and, for a frame, remembers its token so a prompt
// that later shows it is answered as superseded.
func (s *sessionState) giveBack(od *openDigest) {
	s.release(od)
	if od.kind == viaSocket {
		s.returned = append(s.returned, od.token)
		if len(s.returned) > maxReturned {
			s.returned = s.returned[len(s.returned)-maxReturned:]
		}
	}
}

// holds reports whether prompt carries the digest with token whole: its
// opening token and, after it, its closing one.
func holds(prompt, token string) bool {
	opening := "[claude-notify " + token + "]"
	i := strings.Index(prompt, opening)
	return i >= 0 && strings.Contains(prompt[i+len(opening):], "[end "+token+"]")
}

// OnHook takes one hook event from a session and returns what the hook
// prints. Any event from a session clears its undelivered count; only a
// stop clears its incomplete-turn count. It never waits on the lister, the
// sender or the budget.
func (d *Deliverer) OnHook(ctx context.Context, e HookEvent) HookReply {
	if e.Session == "" {
		return HookReply{}
	}
	now := d.deps.Clock.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.session(ctx, e.Session)
	s.undelivered.reset()
	switch e.Event {
	case EventSessionStart:
		return d.onStart(ctx, e, s, now)
	case EventPrompt:
		s.idleFrom = time.Time{}
		return d.onPrompt(ctx, e, s, now)
	case EventStop:
		s.idleFrom, s.turnOpen = time.Time{}, false
		s.turns.reset()
		d.onStop(ctx, e.Session, s)
	case EventAck:
		for _, od := range s.digests {
			if od.state == DigestOffered && od.ack != "" && od.ack == e.AckToken {
				od.state, od.at = DigestAcknowledged, now
			}
		}
	default:
		d.log.WarnContext(ctx, "unknown hook event", slog.String("session", e.Session))
	}
	return HookReply{}
}

// startSource is a session start's source as a log line gives it: one of
// the words Claude Code sends, none, or unknown for anything else the hook
// sent.
func startSource(source string) string {
	switch source {
	case "", session.SourceStartup, session.SourceResume, session.SourceClear, session.SourceCompact:
		return source
	}
	return "unknown"
}

// onStart gives back every open digest without a fault, then replies with
// every waiting fact and the level of every bound thread, from the
// observed record unless a level statement for the thread is waiting.
func (d *Deliverer) onStart(ctx context.Context, e HookEvent, s *sessionState, now time.Time) HookReply {
	before := factsOf(s.queue)
	for _, od := range slices.Clone(s.digests) {
		s.giveBack(od)
	}
	s.idleFrom, s.turnOpen = time.Time{}, false
	d.settle(ctx, e.Session, s, before)
	d.log.InfoContext(ctx, "session started", slog.String("session", e.Session), slog.String("source", startSource(e.Source)))

	var levels []differ.Fact
	for _, b := range d.deps.Store.Bindings() {
		if b.Session != e.Session || s.levelWaiting(b.Thread) {
			continue
		}
		if rec, ok := d.deps.Store.Delivered(e.Session, b.Thread); ok && rec.State != "" {
			levels = append(levels, differ.Level(b.Thread, rec))
		}
	}
	return d.reply(ctx, e.Session, s, viaStart, composition{levels: levels}, now)
}

func (s *sessionState) levelWaiting(t forge.ThreadRef) bool {
	return slices.ContainsFunc(s.queue, func(e queued) bool {
		return e.waiting() && e.fact.Kind == differ.LevelStated && forge.SameThread(e.fact.Thread, t)
	})
}

// onPrompt records the mode, takes a delivery of every written frame the
// prompt holds whole, marks the session-start digest as read by this turn
// whether or not its acknowledgement has arrived, and replies with the
// waiting facts, marked superseded when the prompt holds a frame given
// back.
func (d *Deliverer) onPrompt(ctx context.Context, e HookEvent, s *sessionState, now time.Time) HookReply {
	if e.Mode != "" {
		s.mode = e.Mode
	}
	for _, od := range s.digests {
		switch {
		case od.kind == viaSocket && od.state == DigestWritten && holds(e.Prompt, od.token):
			od.state, od.at = DigestDelivered, now
		case od.kind == viaStart && !od.turnBegun:
			od.turnBegun = true
			if od.state == DigestAcknowledged {
				od.at = now
			}
		}
	}
	superseded := slices.ContainsFunc(s.returned, func(t string) bool { return holds(e.Prompt, t) })
	r := d.reply(ctx, e.Session, s, viaPrompt, composition{superseded: superseded}, now)
	s.turnOpen = slices.ContainsFunc(s.digests, (*openDigest).inThisTurn)
	return r
}

// reply renders a hook digest of the waiting facts and c's levels. It is
// empty when nothing would be rendered, and open, awaiting
// acknowledgement, only when it carries queued facts.
func (d *Deliverer) reply(ctx context.Context, id string, s *sessionState, kind via, c composition, now time.Time) HookReply {
	if !s.eligible() && len(c.levels) == 0 {
		return HookReply{}
	}
	od := &openDigest{kind: kind, state: DigestOffered, at: now}
	text, included, n := d.compose(ctx, id, s, od, c)
	if len(included) == 0 {
		return HookReply{}
	}
	if n == 0 {
		return HookReply{Context: text}
	}
	od.ack = rand.Text()
	d.emit(monitor.Event{Kind: monitor.Sent, Session: id, Count: n, Via: kind.String()})
	return HookReply{Context: text, Token: od.ack}
}

// onStop completes every delivered or acknowledged digest, whose facts
// leave the queue, and closes every unacknowledged hook offer, whose facts
// wait again, so a late acknowledgement finds nothing. With neither open
// it changes nothing.
func (d *Deliverer) onStop(ctx context.Context, id string, s *sessionState) {
	before := factsOf(s.queue)
	done := slices.DeleteFunc(slices.Clone(s.digests), func(od *openDigest) bool { return !od.completes() })
	for _, od := range slices.Clone(s.digests) {
		if od.state == DigestOffered {
			s.release(od)
		}
	}
	s.queue = slices.DeleteFunc(s.queue, func(e queued) bool { return e.in != nil && slices.Contains(done, e.in) })
	s.digests = slices.DeleteFunc(s.digests, func(od *openDigest) bool { return slices.Contains(done, od) })
	d.settle(ctx, id, s, before)
	if len(done) > 0 {
		d.log.InfoContext(ctx, "digests completed", slog.String("session", id), slog.Int("digests", len(done)))
		d.emit(monitor.Event{Kind: monitor.Done, Session: id, Count: len(done)})
	}
}

// statusCheck is one session Tick looks up in the live listing.
type statusCheck struct {
	id  string
	pid int
}

// Tick moves digests on by the clock and the live listing: an unacknowledged
// hook reply past its deadline, and a session-start digest whose wake facts
// saw no turn within the grace period, give their facts back; a written
// frame undelivered after the idle deadline gives its facts back with an
// undelivered fault; a session seen idle through the confirmation period
// while a turn with a digest of ours is open gives back every digest of
// that turn together and raises its incomplete-turn count. It never writes
// to a socket.
func (d *Deliverer) Tick(ctx context.Context) {
	now := d.deps.Clock.Now()
	d.mu.Lock()
	var checks []statusCheck
	for _, id := range slices.Sorted(maps.Keys(d.sessions)) {
		s := d.sessions[id]
		d.expire(ctx, id, s, now)
		watched := s.turnOpen || slices.ContainsFunc(s.digests, func(od *openDigest) bool {
			return od.state == DigestWritten
		})
		if !watched {
			s.idleFrom = time.Time{}
			continue
		}
		if now.Sub(s.lastStatus) < d.o.StatusInterval {
			continue
		}
		c := statusCheck{id: id}
		if reg, ok := d.deps.Sessions.Get(id); ok {
			c.pid = reg.PID
		}
		checks = append(checks, c)
	}
	d.mu.Unlock()
	if len(checks) == 0 {
		return
	}

	live, err := d.list(ctx)
	if err != nil {
		d.log.WarnContext(ctx, "reading the live listing failed", slog.String("reason", session.ListingFailure(err)))
		return
	}
	now = d.deps.Clock.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range checks {
		if s := d.sessions[c.id]; s != nil {
			d.observe(ctx, c, s, live, now)
		}
	}
}

// expire gives back hook digests past their acknowledgement deadline, and
// session-start digests whose wake facts saw no turn within the grace
// period, without a fault. d.mu must be held.
func (d *Deliverer) expire(ctx context.Context, id string, s *sessionState, now time.Time) {
	before := factsOf(s.queue)
	changed := false
	for _, od := range slices.Clone(s.digests) {
		switch {
		case od.state == DigestOffered && now.Sub(od.at) >= d.o.AckDeadline:
			d.log.InfoContext(ctx, "hook reply not acknowledged", slog.String("session", id))
		case od.kind == viaStart && od.state == DigestAcknowledged && !od.turnBegun &&
			now.Sub(od.at) >= d.o.StartGrace && s.carriesWake(od):
			d.log.InfoContext(ctx, "no turn after session start; wake facts go to the socket", slog.String("session", id))
		default:
			continue
		}
		s.giveBack(od)
		changed = true
	}
	if changed {
		d.settle(ctx, id, s, before)
	}
}

// observe applies one session's status in the live listing, where a
// session absent from it counts as idle. Whether a turn ended is decided
// for the session, not per digest. d.mu must be held.
func (d *Deliverer) observe(ctx context.Context, c statusCheck, s *sessionState, live []session.Live, now time.Time) {
	s.lastStatus = now
	entry, found := liveEntry(live, c.id, c.pid)
	idle := !found || (c.pid != 0 && entry.PID != c.pid) || entry.Status == session.StatusIdle
	before := factsOf(s.queue)

	for _, od := range slices.Clone(s.digests) {
		if od.state != DigestWritten {
			continue
		}
		switch {
		case !idle:
			od.idleSince = time.Time{}
		case od.idleSince.IsZero():
			od.idleSince = now
		case now.Sub(od.idleSince) >= d.o.IdleDeadline:
			d.log.WarnContext(ctx, "frame undelivered", slog.String("session", c.id))
			s.giveBack(od)
			if !od.restored {
				s.undelivered.fault(now, d.o.RetryGap)
			}
		}
	}

	switch {
	case !idle || !s.turnOpen:
		s.idleFrom = time.Time{}
	case s.idleFrom.IsZero():
		s.idleFrom = now
	case now.Sub(s.idleFrom) >= d.o.EndConfirm:
		gave, restoredOnly := false, true
		for _, od := range slices.Clone(s.digests) {
			if od.inThisTurn() {
				s.giveBack(od)
				gave, restoredOnly = true, restoredOnly && od.restored
			}
		}
		s.idleFrom, s.turnOpen = time.Time{}, false
		if !gave || !restoredOnly {
			s.turns.fault(now, d.o.RetryGap)
		}
		d.log.InfoContext(ctx, "turn ended without a stop", slog.String("session", c.id))
	}
	d.settle(ctx, c.id, s, before)
}
