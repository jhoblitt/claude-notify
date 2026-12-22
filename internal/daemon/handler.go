package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// maxNameLen caps a thread name in the status output.
const maxNameLen = 200

// maxSessionNameLen caps a session's listed name in the status output.
const maxSessionNameLen = 64

// sessionName is a session's listed name as status carries it: reduced as
// a digest reduces a name, so that only [A-Za-z0-9._/-] remains, and
// capped; empty when nothing is left.
func sessionName(listed string) string { return digest.ReduceOrEmpty(listed, maxSessionNameLen) }

// liveTimeout bounds the live-listing read a status request makes.
const liveTimeout = 5 * time.Second

// maxOtherIDs caps how many registered sessions with nothing to show a
// status result names.
const maxOtherIDs = 20

// statusLimit is the most a status result may take when encoded, leaving
// room under the control socket's size limit for the response around it.
const statusLimit = control.MaxMessageSize - 1024

// refuseSessionID refuses a request whose session id is not valid, logging
// that it did, never the id.
func (d *Daemon) refuseSessionID(ctx context.Context) control.Response {
	d.log.WarnContext(ctx, "request refused: its session id is not one a Claude Code session has")
	return refuse(OutcomeInvalid)
}

// Handle answers one control request. Its outcome is always a word from the
// closed lists in wire.go and control; no error text reaches a response. A
// request naming a session whose id is not valid is refused as invalid.
func (d *Daemon) Handle(ctx context.Context, r control.Request) control.Response {
	if r.Session != "" && !session.ValidID(r.Session) {
		return d.refuseSessionID(ctx)
	}
	switch r.Op {
	case control.OpHook:
		return d.flushedAfter(ctx, func() control.Response { return d.hook(ctx, r) })
	case control.OpBind:
		return d.flushedAfter(ctx, func() control.Response { return d.bind(ctx, r, registry.Subscriber) })
	case control.OpWatch:
		return d.flushedAfter(ctx, func() control.Response { return d.bind(ctx, r, registry.Watcher) })
	case control.OpUnbind:
		return d.flushedAfter(ctx, func() control.Response { return d.unbind(ctx, r) })
	case control.OpMute:
		return d.flushedAfter(ctx, func() control.Response { return d.mute(ctx, r, true) })
	case control.OpUnmute:
		return d.flushedAfter(ctx, func() control.Response { return d.mute(ctx, r, false) })
	case control.OpAssign:
		return d.assign(ctx, r, false)
	case control.OpAssignFrom:
		return d.assign(ctx, r, true)
	case control.OpNominate:
		return d.nominate(ctx, r)
	case control.OpStatus:
		var body StatusBody
		if len(r.Body) > 0 && json.Unmarshal(r.Body, &body) != nil {
			return refuse(OutcomeBadBody)
		}
		st, outcome := d.status(ctx, body)
		if outcome != "" {
			return refuse(outcome)
		}
		return reply(OutcomeOK, st)
	}
	return control.Response{Outcome: control.OutcomeUnknownOp}
}

// reply is a successful response carrying body.
func reply(outcome string, body any) control.Response {
	resp := control.Response{OK: true, Outcome: outcome}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return control.Response{Outcome: control.OutcomeInternal}
		}
		resp.Body = raw
	}
	return resp
}

func refuse(outcome string) control.Response {
	return control.Response{Outcome: outcome}
}

// hook registers the calling session from the body, follows a cleared
// session's move to its new id, and hands the event to the deliverer.
func (d *Daemon) hook(ctx context.Context, r control.Request) control.Response {
	if r.Session == "" {
		return refuse(OutcomeNoSession)
	}
	var body HookBody
	if err := json.Unmarshal(r.Body, &body); err != nil {
		return refuse(OutcomeBadBody)
	}
	now := d.deps.Clock.Now()
	reg := d.registration(ctx, r.Session, body)
	reg.RegisteredAt = now
	// A registration with no pid matches no process, so it moves nothing.
	from := d.deps.Sessions.Register(reg, body.Source)
	switch {
	case from != "" && reg.PID != 0:
		d.moveSession(ctx, from, r.Session)
		d.forget(from)
	case body.Source == session.SourceClear && reg.PID != 0:
		d.log.WarnContext(ctx, "cleared session's process had no earlier registration since the daemon started; "+
			"bindings its previous session held, if any, were not moved and can be moved with assign",
			slog.String("session", r.Session), slog.Int("pid", reg.PID))
	}
	d.noteRegistered(r.Session, body.Event == deliver.EventSessionStart)
	got := d.deps.Deliverer.OnHook(ctx, deliver.HookEvent{
		Session: r.Session, Event: body.Event, Prompt: body.Prompt, Mode: body.Mode,
		Source: body.Source, AckToken: body.AckToken, At: now,
	})
	return reply(OutcomeOK, HookResult{
		Context: got.Context, Token: got.Token,
		RegisterNote: body.Event == deliver.EventSessionStart && !d.cfg.RegisterNoteOff,
	})
}

// registration builds id's registration from body; a field the body leaves
// empty, or a socket whose name carries no pid, keeps its registered value.
func (d *Daemon) registration(ctx context.Context, id string, body HookBody) session.Registration {
	reg, _ := d.deps.Sessions.Get(id)
	reg.ID = id
	if body.Socket != "" {
		pid, err := session.PIDFromSocket(body.Socket)
		if err != nil {
			// Not the socket: the hook sent it, and it named no pid.
			d.log.WarnContext(ctx, "hook socket has no pid; registered socket kept", slog.String("session", id))
		} else {
			reg.Socket, reg.PID = body.Socket, pid
		}
	}
	keep := func(field *string, v string) {
		if v != "" {
			*field = v
		}
	}
	keep(&reg.Token, body.Token)
	keep(&reg.Cwd, body.Cwd)
	keep(&reg.Mode, body.Mode)
	return reg
}

// moveSession moves a cleared session's records from its old id to its new
// one, then the deliverer's. MoveSession completes a move it left half done,
// so a failure is tried once more; one that still fails leaves the deliverer
// as it was, since the records did not move, and is kept to be tried again
// at the start of each sweep. The directory has already dropped the old id,
// so no later registration would find it.
func (d *Daemon) moveSession(ctx context.Context, from, to string) {
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	err := d.deps.Store.MoveSession(from, to)
	if err != nil && !errors.Is(err, registry.ErrNotDurable) {
		d.log.WarnContext(ctx, "moving session records failed; trying again",
			slog.String("from", from), slog.String("to", to), slog.Any("error", err))
		if d.tryMove(ctx, from, to) == moveFailed {
			d.mu.Lock()
			d.moves = append(d.moves, move{from, to})
			d.mu.Unlock()
		}
		return
	}
	d.moved(from, to)
}

// moved follows a move of from's records to to: from's budgets on each
// thread go to to before its queue does, so the moved queue is judged
// against them. d.bindMu must be held.
func (d *Daemon) moved(from, to string) {
	d.deps.Policy.MoveWakes(from, to, nil)
	d.deps.Deliverer.Moved(from, to)
}

// moveResult is how one try at a move ended.
type moveResult int

const (
	moveDone moveResult = iota
	// moveFailed: the move may succeed if tried again.
	moveFailed
	// moveRefused: the store will never make the move as it stands.
	moveRefused
)

// tryMove moves from's records to to and then the deliverer's, logging a
// failure at error level with both ids. d.bindMu must be held.
func (d *Daemon) tryMove(ctx context.Context, from, to string) moveResult {
	err := d.deps.Store.MoveSession(from, to)
	switch {
	case err == nil, errors.Is(err, registry.ErrNotDurable):
		d.moved(from, to)
		return moveDone
	case errors.Is(err, registry.ErrSessionInUse), errors.Is(err, registry.ErrInvalid):
		d.log.ErrorContext(ctx, "moving session records refused; their bindings can be moved with assign",
			slog.String("from", from), slog.String("to", to), slog.Any("error", err))
		return moveRefused
	}
	d.log.ErrorContext(ctx, "moving session records failed; trying again next sweep",
		slog.String("from", from), slog.String("to", to), slog.Any("error", err))
	return moveFailed
}

// retryMoves tries again, in order, each move that failed, and keeps the
// ones that fail again.
func (d *Daemon) retryMoves(ctx context.Context) {
	d.mu.Lock()
	moves := d.moves
	d.moves = nil
	d.mu.Unlock()
	if len(moves) == 0 {
		return
	}
	d.bindMu.Lock()
	var failed []move
	for _, m := range moves {
		if d.tryMove(ctx, m.from, m.to) == moveFailed {
			failed = append(failed, m)
		}
	}
	d.bindMu.Unlock()
	d.mu.Lock()
	d.moves = append(failed, d.moves...)
	d.mu.Unlock()
}

// noteRegistered records id as registered. Its first registration since the
// daemon started, and a session start, make inference due at the next sweep; it
// never runs inside the hook request.
func (d *Daemon) noteRegistered(id string, sessionStart bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.registered[id] || sessionStart {
		d.inferDue = true
	}
	d.registered[id] = true
}

func (d *Daemon) forget(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.registered, id)
}

// threadBody decodes r's body and checks it names a thread: by its path
// and its number or identifier, or by its identifier alone, which complete
// then judges.
func threadBody(r control.Request) (ThreadBody, bool) {
	var body ThreadBody
	if err := json.Unmarshal(r.Body, &body); err != nil {
		return ThreadBody{}, false
	}
	if body.Repo == "" {
		return body, body.Ident != ""
	}
	owner, name, ok := strings.Cut(body.Repo, "/")
	return body, ok && owner != "" && name != "" && (body.Number > 0 || body.Ident != "")
}

// bind resolves the thread through its host and binds the calling session
// to it explicitly, whatever other sessions hold. Bindings are matched by
// host and node id, since a rename leaves them under the old name: a binding
// the session already has keeps its stored name, and as a subscriber binding
// its backport and committed records, so it is updated rather than doubled.
// A new binding takes the provider's name. A thread named by its
// identifier alone is completed and proved first (complete).
func (d *Daemon) bind(ctx context.Context, r control.Request, role registry.Role) control.Response {
	if r.Session == "" {
		return refuse(OutcomeNoSession)
	}
	body, ok := threadBody(r)
	if !ok {
		return refuse(OutcomeBadBody)
	}
	body, c, outcome := d.complete(ctx, body)
	if outcome != "" {
		return refuse(outcome)
	}
	det, outcome := d.resolveCompleted(ctx, body, c)
	if outcome != "" {
		return refuse(outcome)
	}
	k := keyNode(det.Ref.Host, det.NodeID)
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	nb := registry.Binding{
		Thread:  det.Ref,
		NodeID:  det.NodeID,
		RepoID:  det.RepoID,
		Kind:    det.Kind,
		Own:     det.ViewerIsAuthor,
		Session: r.Session,
		Role:    role,
		Origin:  registry.OriginCommand,
	}
	for _, b := range d.deps.Store.Bindings() {
		if boundNode(&b) != k || b.Session != r.Session {
			continue
		}
		nb.Thread = b.Thread
		if role == registry.Subscriber {
			nb.BackportOf, nb.Basis = b.BackportOf, b.Basis
			nb.Committed = b.Committed && !nb.Own
		}
	}
	return c.carried(d.boundFor(r.Session, d.stored(ctx, d.deps.Store.Bind(nb))))
}

// boundFor adds to resp, when it is a success, whether id is a session that
// is not registered.
func (d *Daemon) boundFor(id string, resp control.Response) control.Response {
	if !resp.OK {
		return resp
	}
	if _, ok := d.deps.Sessions.Get(id); ok {
		return resp
	}
	return reply(resp.Outcome, BindResult{NotRegistered: true})
}

// route returns the host body names, the legacy host when it names none, or
// the outcome that refuses it: wrong_host for a host not in the table, or
// for no host named on a daemon with no legacy host, and bad_body for a
// thread the host's declaration does not find well formed: in a space it
// does not declare, or named by a number in a named space or by an
// identifier in a numbered one; and for one in a named space whose
// identifier the host's provider would not give.
func (d *Daemon) route(ctx context.Context, body ThreadBody) (h *hostState, outcome string) {
	if body.Host == "" {
		h = d.legacy()
	} else {
		h = d.host(body.Host)
	}
	if h == nil {
		return nil, OutcomeWrongHost
	}
	ref := body.ref(h.Name)
	if !h.decl.WellFormed(ref) {
		return nil, OutcomeBadBody
	}
	if sp, _ := h.decl.SpaceOf(ref.Space); sp.Named && !h.validRef(ctx, ref) {
		return nil, OutcomeBadBody
	}
	return h, ""
}

// resolve reads the thread body names through its host's reader, under the
// host's own name, within ResolveTimeout; a host route refuses is not read,
// a failure, a timeout included, is an outcome, and the provider's text
// goes only to the debug log. A thread the reader answers on another host than
// the one read is wrong_host, whether or not body named the host, and one
// in another space or with another identifier than asked is unresolved. A host that is
// unavailable is read all the same.
func (d *Daemon) resolve(ctx context.Context, body ThreadBody) (det forge.Detection, outcome string) {
	h, outcome := d.route(ctx, body)
	if outcome != "" {
		return forge.Detection{}, outcome
	}
	ctx, cancel := context.WithTimeout(ctx, d.cfg.ResolveTimeout)
	defer cancel()
	asked := body.ref(h.Name)
	det, err := h.Reader.Resolve(ctx, asked)
	if err != nil {
		thread := slog.String("thread", d.threadName(asked))
		d.log.DebugContext(ctx, "resolving a thread", thread, slog.Any("error", err))
		d.log.WarnContext(ctx, "resolving thread failed", thread, forge.Classify(err).Attr())
		if errors.Is(err, forge.ErrNotFound) {
			return forge.Detection{}, OutcomeNotFound
		}
		return forge.Detection{}, OutcomeUnresolved
	}
	if !strings.EqualFold(h.Name, det.Ref.Host) {
		return forge.Detection{}, OutcomeWrongHost
	}
	if det.Ref.Space != asked.Space {
		d.log.WarnContext(ctx, "resolved thread is in another number space",
			slog.String("host", h.Name), slog.String("thread", d.threadName(asked)))
		return forge.Detection{}, OutcomeUnresolved
	}
	if det.Ref.Ident != asked.Ident {
		d.log.WarnContext(ctx, "resolved thread has another identifier than asked",
			slog.String("host", h.Name), slog.String("thread", d.threadName(asked)))
		return forge.Detection{}, OutcomeUnresolved
	}
	return det, ""
}

// stored maps a registry write's error to an outcome.
func (d *Daemon) stored(ctx context.Context, err error) control.Response {
	switch {
	case err == nil:
		return reply(OutcomeOK, nil)
	case errors.Is(err, registry.ErrNotDurable):
		d.log.WarnContext(ctx, "binding change written but not synced", slog.Any("error", err))
		return reply(OutcomeOK, nil)
	case errors.Is(err, registry.ErrNotBound):
		return refuse(OutcomeNotBound)
	case errors.Is(err, registry.ErrInvalid):
		// The registry's errors name no session and no thread.
		d.log.WarnContext(ctx, "binding change refused as not valid", slog.Any("error", err))
		return refuse(OutcomeInvalid)
	}
	d.log.ErrorContext(ctx, "binding change failed", slog.Any("error", err))
	return refuse(OutcomeStoreFailed)
}

// nodeOf returns the host and node id of the thread body names, on the
// legacy host when it names none: those of a binding stored under the name,
// comparing host and repository without case, and space, number and
// identifier exactly (forge.SameThread), else the
// ones its host resolves the name to, so a name typed after a rename finds
// a binding stored under the old one. A body naming no host on a daemon
// with no legacy host matches no binding, and resolve refuses it. A name c
// completed is proved when it is resolved (resolveCompleted).
func (d *Daemon) nodeOf(ctx context.Context, body ThreadBody, c completion) (node nodeKey, outcome string) {
	host := body.Host
	if l := d.legacy(); host == "" && l != nil {
		host = l.Name
	}
	for _, b := range d.deps.Store.Bindings() {
		if host != "" && forge.SameThread(b.Thread, body.ref(host)) {
			return boundNode(&b), ""
		}
	}
	det, outcome := d.resolveCompleted(ctx, body, c)
	return keyNode(det.Ref.Host, det.NodeID), outcome
}

// target checks r names a session and a thread, and returns the thread's
// host and node id, and the completion of a thread named by its identifier
// alone.
func (d *Daemon) target(ctx context.Context, r control.Request) (node nodeKey, c completion, outcome string) {
	if r.Session == "" {
		return nodeKey{}, completion{}, OutcomeNoSession
	}
	body, ok := threadBody(r)
	if !ok {
		return nodeKey{}, completion{}, OutcomeBadBody
	}
	body, c, outcome = d.complete(ctx, body)
	if outcome != "" {
		return nodeKey{}, completion{}, outcome
	}
	node, outcome = d.nodeOf(ctx, body, c)
	return node, c, outcome
}

// bindingTo returns id's binding to node. d.bindMu must be held.
func (d *Daemon) bindingTo(id string, node nodeKey) (registry.Binding, bool) {
	bs := d.deps.Store.Bindings()
	i := slices.IndexFunc(bs, func(b registry.Binding) bool { return boundNode(&b) == node && b.Session == id })
	if i < 0 {
		return registry.Binding{}, false
	}
	return bs[i], true
}

func (d *Daemon) unbind(ctx context.Context, r control.Request) (resp control.Response) {
	node, c, outcome := d.target(ctx, r)
	if outcome != "" {
		return refuse(outcome)
	}
	defer func() { resp = c.carried(resp) }()
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	b, ok := d.bindingTo(r.Session, node)
	if !ok {
		return refuse(OutcomeNotBound)
	}
	resp = d.stored(ctx, d.deps.Store.Unbind(b.Session, b.Thread))
	if resp.OK {
		d.dropQueued(ctx, b)
	}
	return resp
}

// dropQueued drops the waiting facts of b's thread from b's session, which
// is no longer bound to it. A failure is logged: the binding change stands.
func (d *Daemon) dropQueued(ctx context.Context, b registry.Binding) {
	if err := d.deps.Deliverer.Drop(ctx, b.Session, b.Thread); err != nil {
		d.log.ErrorContext(ctx, "dropping the facts of a thread left failed",
			slog.String("session", b.Session), slog.String("thread", d.threadName(b.Thread)), slog.Any("error", err))
	}
}

// mute parks or resumes the calling session's binding by binding it again
// with Muted changed.
func (d *Daemon) mute(ctx context.Context, r control.Request, muted bool) (resp control.Response) {
	node, c, outcome := d.target(ctx, r)
	if outcome != "" {
		return refuse(outcome)
	}
	defer func() { resp = c.carried(resp) }()
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	b, ok := d.bindingTo(r.Session, node)
	if !ok {
		return refuse(OutcomeNotBound)
	}
	b.Muted = muted
	resp = d.stored(ctx, d.deps.Store.Bind(b))
	if resp.OK && muted {
		if err := d.deps.Deliverer.Hold(ctx, b.Session, b.Thread); err != nil {
			d.log.ErrorContext(ctx, "holding the facts of a muted thread failed",
				slog.String("session", b.Session), slog.String("thread", d.threadName(b.Thread)), slog.Any("error", err))
		}
	}
	return resp
}

// assign moves one session's binding of a thread, as it is, to body.Target:
// the binding of body.From when named, which only an assign_from carries,
// else the binding of the only session bound to the thread. It drops the
// moved-from session's waiting facts for the thread, under each name the
// move removed, and tells it: its binding was moved by a request naming
// another session. The notice is written before the answer, since nothing
// would make it again after a crash; when it cannot be, the answer says so.
// A move to the session that already holds the binding changes nothing.
func (d *Daemon) assign(ctx context.Context, r control.Request, named bool) (resp control.Response) {
	body, ok := threadBody(r)
	if !ok || body.Target == "" || named != (body.From != "") {
		return refuse(OutcomeBadBody)
	}
	if !session.ValidID(body.Target) || named && !session.ValidID(body.From) {
		return d.refuseSessionID(ctx)
	}
	body, c, outcome := d.complete(ctx, body)
	if outcome != "" {
		return refuse(outcome)
	}
	defer func() { resp = c.carried(resp) }()
	node, outcome := d.nodeOf(ctx, body, c)
	if outcome != "" {
		return refuse(outcome)
	}
	d.bindMu.Lock()
	defer d.bindMu.Unlock()
	var bound []registry.Binding
	for _, b := range d.deps.Store.Bindings() {
		if boundNode(&b) == node {
			bound = append(bound, b)
		}
	}
	moving, outcome := pickMoved(bound, body.From)
	if outcome != "" {
		return refuse(outcome)
	}
	if moving.Session == body.Target {
		return d.boundFor(body.Target, reply(OutcomeOK, nil))
	}
	if resp := d.stored(ctx, d.deps.Store.Rebind(moving.Thread, moving.Session, body.Target)); !resp.OK {
		return resp
	}
	d.deps.Policy.MoveWakes(moving.Session, body.Target, &moving.Thread)
	if moving.Muted || moving.Role == registry.Watcher {
		d.holdMoved(ctx, body.Target, moving.Thread, bound)
	}
	for _, b := range bound {
		if b.Session == moving.Session {
			d.dropQueued(ctx, b)
		}
	}
	if err := d.tellBindingChanged(ctx, moving); err != nil {
		d.log.ErrorContext(ctx, "queueing binding change failed",
			slog.String("session", moving.Session), slog.String("thread", d.threadName(moving.Thread)), slog.Any("error", err))
		d.flushState(ctx, false)
		return d.boundFor(body.Target, reply(OutcomeNoticeFailed, nil))
	}
	if !d.flushState(ctx, false) {
		return d.boundFor(body.Target, reply(OutcomeNoticeFailed, nil))
	}
	return d.boundFor(body.Target, reply(OutcomeOK, nil))
}

// pickMoved returns, of bound, the bindings of one node, the one an assign
// moves: from's when from is named, else the binding of the only session
// bound; or the outcome that refuses the assign.
func pickMoved(bound []registry.Binding, from string) (moved registry.Binding, outcome string) {
	if from != "" {
		i := slices.IndexFunc(bound, func(b registry.Binding) bool { return b.Session == from })
		if i < 0 {
			return registry.Binding{}, OutcomeNotBound
		}
		return bound[i], ""
	}
	switch {
	case len(bound) == 0:
		return registry.Binding{}, OutcomeNoBinding
	case slices.ContainsFunc(bound, func(b registry.Binding) bool { return b.Session != bound[0].Session }):
		return registry.Binding{}, OutcomeSeveralBound
	}
	return bound[0], ""
}

// holdMoved holds target's waiting facts of the node a moved binding of
// thread t holds, under t and under every other name target was bound to it
// by (bound), as a mute holds them: they were decided under target's old
// binding, and the one it now holds is muted or never wakes. A failure is
// logged: the move stands.
func (d *Daemon) holdMoved(ctx context.Context, target string, t forge.ThreadRef, bound []registry.Binding) {
	names := []forge.ThreadRef{t}
	for _, b := range bound {
		if b.Session == target && !slices.Contains(names, b.Thread) {
			names = append(names, b.Thread)
		}
	}
	for _, name := range names {
		if err := d.deps.Deliverer.Hold(ctx, target, name); err != nil {
			d.log.ErrorContext(ctx, "holding the facts of a thread moved to a session failed",
				slog.String("session", target), slog.String("thread", d.threadName(name)), slog.Any("error", err))
		}
	}
}

// tellBindingChanged offers b's session a binding-changed fact, decided by
// the policy against the binding as it was.
func (d *Daemon) tellBindingChanged(ctx context.Context, b registry.Binding) error {
	dir := ""
	if reg, ok := d.deps.Sessions.Get(b.Session); ok {
		dir = reg.Cwd
	}
	facts := []differ.Fact{{Kind: differ.BindingChanged, Thread: b.Thread}}
	return d.deps.Deliverer.Offer(ctx, b.Session, d.deps.Policy.DecideAll(ctx, facts, b, dir))
}

// status reports the sessions with something to show, counts the other
// registered ones and names the most recently registered of them, and
// reports the daemon's own live listing, read first and outside every lock.
// req.Pending adds the previews; req.Session limits the answer to the one
// session it picks, shown whatever it has to show, and is refused with an
// outcome when it picks none.
func (d *Daemon) status(ctx context.Context, req StatusBody) (st StatusResult, outcome string) {
	live, listed := d.readLive(ctx)
	bindings := d.deps.Store.Bindings()
	delivery := map[string]deliver.SessionStatus{}
	var statuses []deliver.SessionStatus
	if req.Pending {
		// Previewed with the counts, so the two agree; a session --session
		// cannot pick is never previewed.
		statuses = d.deps.Deliverer.StatusPreviewing(func(id string) bool { return strings.HasPrefix(id, req.Session) })
	} else {
		statuses = d.deps.Deliverer.Status()
	}
	for i := range statuses {
		delivery[statuses[i].Session] = statuses[i]
	}
	now := d.deps.Clock.Now()
	d.mu.Lock()
	out := StatusResult{Sweep: d.sweep, Recovery: d.started, Hosts: d.hostStatuses(now)}
	ids := maps.Clone(d.registered)
	l := d.legacy()
	legacyRead := l != nil && !l.unavailable
	d.mu.Unlock()
	out.WakeAssociations = []string{}
	if legacyRead {
		out.WakeAssociations = append(out.WakeAssociations, d.deps.Policy.WakeAssociations()...)
	}
	for _, b := range bindings {
		ids[b.Session] = true
	}
	for id := range delivery {
		ids[id] = true
	}
	if req.Session != "" {
		id, refused := d.pick(req.Session, ids)
		if refused != "" {
			return StatusResult{}, refused
		}
		ids, out.Session = map[string]bool{id: true}, id
	}
	out.Live, out.StateDir = live, d.deps.StateDir
	if session.ValidID(req.InListing) && listed != nil {
		_, out.Live.Listed = listed[req.InListing]
		out.Live.Asked = true
	}
	var shown []SessionStatus
	var others []session.Registration
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		s := SessionStatus{Session: id, Name: sessionName(listed[id]), Delivery: deliveryStatus(delivery[id])}
		reg, registered := d.deps.Sessions.Get(id)
		if registered {
			s.Registered, s.PID, s.Mode = true, reg.PID, reg.Mode
		}
		if m := delivery[id].Mode; m != "" {
			s.Mode = m
		}
		for _, b := range bindings {
			if b.Session == id {
				s.Bindings = append(s.Bindings, d.bindingStatus(b))
			}
		}
		if _, ok := listed[id]; s.Registered && len(s.Bindings) > 0 && listed != nil && !ok {
			out.Live.Missing = append(out.Live.Missing, id)
		}
		if weight(s) == 0 && out.Session == "" {
			if s.Registered {
				reg.ID = id
				others = append(others, reg)
			}
			continue
		}
		shown = append(shown, s)
	}
	out.OtherRegistered = len(others)
	slices.SortStableFunc(others, func(a, b session.Registration) int { return b.RegisteredAt.Compare(a.RegisteredAt) })
	for _, r := range others[:min(len(others), maxOtherIDs)] {
		out.OtherRegisteredIDs = append(out.OtherRegisteredIDs, r.ID)
		if name := sessionName(listed[r.ID]); name != "" {
			if out.OtherRegisteredNames == nil {
				out.OtherRegisteredNames = map[string]string{}
			}
			out.OtherRegisteredNames[r.ID] = name
		}
	}
	out.Orphaned, out.OrphanedUnnamed = d.orphaned(bindings)
	if out.Session != "" {
		out.Orphaned = slices.DeleteFunc(out.Orphaned, func(o OrphanedPending) bool { return o.Session != out.Session })
		out.OrphanedUnnamed = OrphanedUnnamed{}
	}
	if req.Pending {
		out.Pending = true
		for i := range shown {
			if p := delivery[shown[i].Session].Preview; p != nil {
				shown[i].Preview = pendingPreview(p)
			}
		}
		shown = fitPreviews(out, shown)
	}
	out.Sessions, out.LeftOut = fit(out, shown)
	if out.LeftOut > 0 && out.OtherRegisteredIDs != nil {
		out.OtherRegisteredIDs, out.OtherRegisteredNames = nil, nil
		out.Sessions, out.LeftOut = fit(out, shown)
	}
	return out, ""
}

// pick returns the session given names among ids and the sessions holding
// facts: the one whose id it is, else the only one whose id begins with it;
// with none, or more than one, the outcome that says so.
func (d *Daemon) pick(given string, ids map[string]bool) (id, outcome string) {
	known := maps.Clone(ids)
	for _, holder := range d.deps.Store.PendingSessions() {
		known[holder] = true
	}
	if known[given] {
		return given, ""
	}
	var found []string
	for k := range known {
		if strings.HasPrefix(k, given) {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		return "", OutcomeNoMatch
	case 1:
		return found[0], ""
	}
	return "", OutcomeAmbiguous
}

func pendingPreview(p *deliver.Preview) *PendingPreview {
	out := &PendingPreview{Waiting: p.Waiting, Omitted: p.Omitted}
	for _, f := range p.InFlight {
		out.InFlight = append(out.InFlight, InFlightPreview{Via: f.Via, Since: f.Since, Text: f.Text})
	}
	return out
}

// fitPreviews returns shown with as few previews left out, the largest
// first, as keep out within statusLimit, each one left out so marked, or
// all of them when that is not enough; fit leaves out sessions only after.
// A preview with no text is never left out: the mark would take more room.
func fitPreviews(out StatusResult, shown []SessionStatus) []SessionStatus {
	var order []int
	for i := range shown {
		if shown[i].Preview != nil && previewSize(shown[i].Preview) > 0 {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return previewSize(shown[b].Preview) - previewSize(shown[a].Preview) })
	without := func(n int) []SessionStatus {
		kept := slices.Clone(shown)
		for _, i := range order[:n] {
			kept[i].Preview, kept[i].PreviewLeftOut = nil, true
		}
		return kept
	}
	n := sort.Search(len(order), func(n int) bool {
		out.Sessions = without(n)
		return fits(out)
	})
	return without(n)
}

func previewSize(p *PendingPreview) int {
	n := len(p.Waiting)
	for _, f := range p.InFlight {
		n += len(f.Text)
	}
	return n
}

// fits reports whether out, encoded, keeps within statusLimit.
func fits(out StatusResult) bool {
	raw, err := json.Marshal(out)
	return err == nil && len(raw) <= statusLimit
}

// readLive reads the daemon's own live listing within liveTimeout, settles
// the restored registrations that wait against it, and returns what status
// shows of it and, by the id of each session it lists, that session's name;
// nil when it could not be read.
func (d *Daemon) readLive(ctx context.Context) (status LiveStatus, listed map[string]string) {
	if d.deps.Lister == nil {
		return LiveStatus{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	live, err := d.deps.Lister.Live(ctx)
	if err != nil {
		d.log.WarnContext(ctx, "reading the live listing for status failed",
			slog.String("reason", session.ListingFailure(err)))
		return LiveStatus{}, nil
	}
	d.confirm(ctx, live)
	names := make(map[string]string, len(live))
	for _, l := range live {
		if names[l.SessionID] == "" {
			names[l.SessionID] = l.Name
		}
	}
	return LiveStatus{Read: true, Interactive: len(live)}, names
}

// weight is how much a session has to show; zero for nothing.
func weight(s SessionStatus) int {
	dl := s.Delivery
	return len(s.Bindings) + dl.Waiting + dl.InFlight + len(dl.Digests) + dl.Faults + dl.IncompleteTurns
}

// fit returns as many of shown, in their order, as keep out within
// statusLimit, leaving out those with the least to show first, and how many
// it left out.
func fit(out StatusResult, shown []SessionStatus) (kept []SessionStatus, leftOut int) {
	fitsWith := func(keep []SessionStatus) bool {
		out.Sessions = keep
		return fits(out)
	}
	if fitsWith(shown) {
		return shown, 0
	}
	order := make([]int, len(shown))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return weight(shown[b]) - weight(shown[a]) })
	keep := func(n int) []SessionStatus {
		idx := slices.Sorted(slices.Values(order[:n]))
		kept := make([]SessionStatus, len(idx))
		for i, j := range idx {
			kept[i] = shown[j]
		}
		return kept
	}
	// The largest n whose n heaviest sessions fit.
	n := sort.Search(len(shown)+1, func(n int) bool { return !fitsWith(keep(n)) }) - 1
	n = max(n, 0)
	return keep(n), len(shown) - n
}

// orphaned returns the sessions that hold facts with no binding: by id
// those whose id is a session id, and counted together, unnamed, the others,
// under which an earlier release kept facts for any id a request named.
func (d *Daemon) orphaned(bindings []registry.Binding) ([]OrphanedPending, OrphanedUnnamed) {
	var (
		out     []OrphanedPending
		unnamed OrphanedUnnamed
	)
	for _, id := range d.deps.Store.PendingSessions() {
		if slices.ContainsFunc(bindings, func(b registry.Binding) bool { return b.Session == id }) {
			continue
		}
		n := len(d.deps.Store.Pending(id))
		switch {
		case n == 0:
		case session.ValidID(id):
			out = append(out, OrphanedPending{Session: id, Facts: n})
		default:
			unnamed.Sessions++
			unnamed.Facts += n
		}
	}
	return out, unnamed
}

// bindingStatus is b as status shows it; its host is left out when it is
// the legacy host.
func (d *Daemon) bindingStatus(b registry.Binding) BindingStatus {
	role := RoleWatcher
	if b.Role == registry.Subscriber {
		role = RoleSubscriber
	}
	s := BindingStatus{
		Thread: d.threadName(b.Thread), Role: role, Own: b.Own, Explicit: b.Explicit(), Origin: b.Origin.String(), Muted: b.Muted,
	}
	if l := d.legacy(); l == nil || !strings.EqualFold(b.Thread.Host, l.Name) {
		s.Host = digest.Reduce(b.Thread.Host, maxNameLen)
	}
	if b.IsBackport() {
		s.BackportOf = b.BackportOf
	}
	s.Committed = b.IsCommitted() && !b.Own
	return s
}

// hostStatuses lists every host as status shows it at now, a paced host's
// hold only while it lasts. d.mu must be held.
func (d *Daemon) hostStatuses(now time.Time) []HostStatus {
	out := make([]HostStatus, len(d.hosts))
	for i, h := range d.hosts {
		outcome := h.outcome
		if h.unavailable {
			outcome = HostUnavailable
		}
		out[i] = HostStatus{
			Host:            h.Name,
			Provider:        h.decl.Name,
			Available:       !h.unavailable,
			Since:           h.since,
			Outcome:         outcome,
			BudgetRemaining: h.budget.Remaining,
			BudgetResetAt:   h.budget.ResetAt,
			Skipped:         h.skipped,
			Kinds:           slices.Clone(h.kinds),
		}
		if h.account != "" {
			out[i].Account = digest.Reduce(h.account, h.decl.MaxLogin)
		}
		if h.pace != nil {
			out[i].Pace = h.pace.PerMinute()
			if held := h.pace.HeldUntil(); held.After(now) {
				out[i].HeldUntil = held
			}
		}
	}
	return out
}

func deliveryStatus(s deliver.SessionStatus) DeliveryStatus {
	out := DeliveryStatus{
		Waiting: s.Waiting, WaitingWake: s.WaitingWake, InFlight: s.InFlight,
		Faults: s.Faults, RetryAt: s.RetryAt,
		IncompleteTurns: s.IncompleteTurns, TurnRetryAt: s.TurnRetryAt,
	}
	for _, dg := range s.Digests {
		out.Digests = append(out.Digests, DigestStatus{State: string(dg.State), Via: dg.Via, Facts: dg.Facts, Since: dg.Since})
	}
	return out
}

// Ensure the real parts satisfy the daemon's interfaces.
var (
	_ Store     = (*registry.Store)(nil)
	_ Policy    = (*policy.Policy)(nil)
	_ Deliverer = (*deliver.Deliverer)(nil)
	_ Directory = (*session.Directory)(nil)
	_ Listener  = (*control.Listener)(nil)
	_ Lister    = deliver.LiveLister{}
	_ Lookup    = (*lookup.Transcripts)(nil)
)
