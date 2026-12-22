// Package boundary is the one checked boundary every read from a provider
// passes. It opens a provider's clients and finds its tokens, and wraps each
// client so that every value the provider returns is checked against the
// provider's declaration before any other code sees it: a closed value
// outside its declared set becomes forge.Unknown, a malformed id, commit,
// path, space or host is refused with forge.ErrMalformed, and an entry the
// caller did not ask for is dropped. An error the provider returns passes
// through unchanged, and a panic in a call fails that call (Recover). A
// check that fires is logged at debug each time and at warn once per host
// and field, naming the host and the field and never the value. Values a
// thread's kind cannot have are cleared by its kind: with no Reviews, its
// review decision, its reviews and their completeness; with no Head, its
// head, rollup, draft flag and inline comments.
package boundary

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// maxScope caps each account scope, reduced.
const maxScope = 64

// fingerprintPattern is a detection's fingerprint: none, or lower-case hex
// of at most 64 characters.
var fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{0,64}$`)

const (
	msgReplaced  = "a provider returned a value outside its declaration; it was replaced"
	msgDropped   = "a provider returned an entry that failed its checks; it was dropped"
	msgMalformed = "a provider returned a malformed value; the read was refused"
)

// Open returns p's client for h, wrapped for h.Name; log takes the
// boundary's lines, slog.Default() when nil. An error p returns is returned
// unchanged.
func Open(ctx context.Context, p forge.Provider, h forge.HostConfig, log *slog.Logger) (_ forge.Client, err error) {
	if log == nil {
		log = slog.Default()
	}
	defer Recover(ctx, log, h.Name, "Client", &err)
	c, err := p.Client(h)
	if err != nil {
		return nil, err
	}
	return Wrap(h.Name, p.Declaration(), c, log), nil
}

// Lazy returns a client for host, checked against decl as Wrap's is, that
// opens the provider's client with open on its first use, and on each later
// use until open succeeds; a use whose opening fails returns open's error
// unchanged. open returns the provider's own client, not one Wrap returned,
// so each check runs once. Concurrent uses open it once.
func Lazy(host string, decl forge.Declaration, open func() (forge.Client, error), log *slog.Logger) forge.Client {
	return Wrap(host, decl, &lazy{open: open}, log)
}

// lazy is a forge.Client that opens its client on first use.
type lazy struct {
	open func() (forge.Client, error)

	// mu is held while opening, so a concurrent use waits for that opening
	// rather than making its own.
	mu sync.Mutex
	c  forge.Client
}

func (l *lazy) client() (forge.Client, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.c == nil {
		c, err := l.open()
		if err != nil {
			return nil, err
		}
		l.c = c
	}
	return l.c, nil
}

func (l *lazy) Account(ctx context.Context) (forge.Account, error) {
	c, err := l.client()
	if err != nil {
		return forge.Account{}, err
	}
	return c.Account(ctx)
}

func (l *lazy) Resolve(ctx context.Context, t forge.ThreadRef) (forge.Detection, error) {
	c, err := l.client()
	if err != nil {
		return forge.Detection{}, err
	}
	return c.Resolve(ctx, t)
}

func (l *lazy) Detect(ctx context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
	c, err := l.client()
	if err != nil {
		return nil, forge.Budget{}, err
	}
	return c.Detect(ctx, ids)
}

func (l *lazy) Content(ctx context.Context, d forge.Detection, window int) (forge.Content, error) {
	c, err := l.client()
	if err != nil {
		return forge.Content{}, err
	}
	return c.Content(ctx, d, window)
}

func (l *lazy) Checks(ctx context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
	c, err := l.client()
	if err != nil {
		return nil, err
	}
	return c.Checks(ctx, ds)
}

func (l *lazy) Derived(ctx context.Context, groups [][]string, account string, requestTimeout time.Duration) (
	forge.DerivedSearch, error,
) {
	c, err := l.client()
	if err != nil {
		return forge.DerivedSearch{}, err
	}
	return c.Derived(ctx, groups, account, requestTimeout)
}

func (l *lazy) OriginalBy(ctx context.Context, ref forge.ThreadRef, account string) (forge.Original, error) {
	c, err := l.client()
	if err != nil {
		return forge.Original{}, err
	}
	return c.OriginalBy(ctx, ref, account)
}

func (l *lazy) CommitsBy(ctx context.Context, refs []forge.ThreadRef, account string) ([]forge.Commits, error) {
	c, err := l.client()
	if err != nil {
		return nil, err
	}
	return c.CommitsBy(ctx, refs, account)
}

func (l *lazy) Member(ctx context.Context, path, login string) (forge.Membership, error) {
	c, err := l.client()
	if err != nil {
		return forge.Membership{}, err
	}
	return c.Member(ctx, path, login)
}

// Token returns the token p's token source for h yields, and an error it
// returns unchanged; log takes the boundary's lines, slog.Default() when
// nil.
func Token(ctx context.Context, p forge.Provider, h forge.HostConfig, log *slog.Logger) (_ string, err error) {
	if log == nil {
		log = slog.Default()
	}
	defer Recover(ctx, log, h.Name, "Token", &err)
	return p.TokenSource(h).Token(ctx)
}

// Wrap returns c checked against decl, the declaration of host's provider,
// which must have passed Validate; log takes the warn lines, slog.Default()
// when nil. Wrapping a client Wrap returned returns it.
func Wrap(host string, decl forge.Declaration, c forge.Client, log *slog.Logger) forge.Client {
	if w, ok := c.(*client); ok {
		return w
	}
	if log == nil {
		log = slog.Default()
	}
	return &client{host: host, decl: decl, inner: c, log: log, warned: map[string]bool{}}
}

// client is a forge.Client whose answers are checked.
type client struct {
	host  string
	decl  forge.Declaration
	inner forge.Client
	log   *slog.Logger

	mu     sync.Mutex
	warned map[string]bool
}

// warn logs msg for field at debug each time it fires, and at warn the
// first time.
func (c *client) warn(ctx context.Context, msg, field string) {
	c.mu.Lock()
	first := !c.warned[msg+field]
	c.warned[msg+field] = true
	c.mu.Unlock()
	if first {
		c.log.WarnContext(ctx, msg, slog.String("host", c.host), slog.String("field", field)) //nolint:sloglint // one of the three fixed messages above
	}
	c.log.DebugContext(ctx, msg, slog.String("host", c.host), slog.String("field", field)) //nolint:sloglint // as above
}

// malformed logs field as malformed and returns the error that refuses it.
func (c *client) malformed(ctx context.Context, field string) error {
	c.warn(ctx, msgMalformed, field)
	return fmt.Errorf("%w: %s", forge.ErrMalformed, field)
}

// closed returns v when keep accepts it, else forge.Unknown, logging the
// replacement of field.
func (c *client) closed(ctx context.Context, field, v string, keep func(string) bool) string {
	if keep(v) {
		return v
	}
	c.warn(ctx, msgReplaced, field)
	return forge.Unknown
}

// clearField sets *v to the zero value of its type, logging the
// replacement of field when it was not already zero.
func clearField[T comparable](ctx context.Context, c *client, field string, v *T) {
	var zero T
	if *v != zero {
		c.warn(ctx, msgReplaced, field)
		*v = zero
	}
}

func (c *client) Account(ctx context.Context) (_ forge.Account, err error) {
	defer Recover(ctx, c.log, c.host, "Account", &err)
	a, err := c.inner.Account(ctx)
	if err != nil {
		return forge.Account{}, err
	}
	if a, err = forge.CheckAccount(a); err != nil {
		c.warn(ctx, msgMalformed, "Account.Login")
		return forge.Account{}, err
	}
	a.Scopes, a.WriteScopes = reduceAll(a.Scopes), reduceAll(a.WriteScopes)
	return a, nil
}

func reduceAll(ss []string) []string {
	if ss == nil {
		return nil
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = digest.Reduce(s, maxScope)
	}
	return out
}

func (c *client) Resolve(ctx context.Context, t forge.ThreadRef) (_ forge.Detection, err error) {
	defer Recover(ctx, c.log, c.host, "Resolve", &err)
	d, err := c.inner.Resolve(ctx, t)
	if err != nil {
		return forge.Detection{}, err
	}
	if field := c.thread(ctx, &d); field != "" {
		return forge.Detection{}, c.malformed(ctx, field)
	}
	return d, nil
}

// Detect keeps only the detections of the ids asked, and marks one
// malformed under its own id when it was read through another host or
// another field refuses it. A detection that carries an error keeps only
// its id and the error.
func (c *client) Detect(ctx context.Context, ids []string) (_ []forge.Detection, _ forge.Budget, err error) {
	defer Recover(ctx, c.log, c.host, "Detect", &err)
	ds, budget, err := c.inner.Detect(ctx, ids)
	if err != nil {
		return nil, forge.Budget{}, err
	}
	asked := make(map[string]bool, len(ids))
	for _, id := range ids {
		asked[id] = true
	}
	out := make([]forge.Detection, 0, len(ds))
	for i := range ds {
		d := ds[i]
		if !forge.ValidID(d.NodeID) || !asked[d.NodeID] {
			c.warn(ctx, msgDropped, "Detection.NodeID")
			continue
		}
		if d.Err != nil {
			out = append(out, forge.Detection{NodeID: d.NodeID, Err: d.Err})
			continue
		}
		field := c.thread(ctx, &d)
		if field == "" && !strings.EqualFold(d.Ref.Host, c.host) {
			field = "Detection.Ref.Host"
		}
		if field != "" {
			out = append(out, forge.Detection{NodeID: d.NodeID, Err: c.malformed(ctx, field)})
			continue
		}
		out = append(out, d)
	}
	return out, budget, nil
}

// thread checks d, a detection read without an error, in place: it replaces
// each closed value outside the declaration and returns the first field
// that makes d malformed, "" when none does. Its host is judged only for
// its syntax.
func (c *client) thread(ctx context.Context, d *forge.Detection) string {
	if d.Kind != 0 && !c.declaresKind(d.Kind) {
		clearField(ctx, c, "Detection.Kind", &d.Kind)
	}
	switch {
	case !forge.ValidID(d.NodeID):
		return "Detection.NodeID"
	case !forge.ValidID(d.RepoID):
		return "Detection.RepoID"
	case !forge.ValidHostName(d.Ref.Host):
		return "Detection.Ref.Host"
	case !forge.ValidPath(d.Ref.Repo):
		return "Detection.Ref.Repo"
	case !c.spaceFits(d.Kind, d.Ref.Space):
		return "Detection.Ref.Space"
	case !c.decl.WellFormed(d.Ref):
		if sp, _ := c.decl.SpaceOf(d.Ref.Space); sp.Named {
			return "Detection.Ref.Ident"
		}
		return "Detection.Ref.Number"
	case !forge.ValidCommit(d.HeadOID):
		return "Detection.HeadOID"
	}
	kind := c.decl.KindOf(d.Kind)
	if !kind.Head {
		clearField(ctx, c, "Detection.HeadOID", &d.HeadOID)
		clearField(ctx, c, "Detection.Draft", &d.Draft)
	}
	d.State = c.closed(ctx, "Detection.State", d.State, func(v string) bool {
		_, ok := c.decl.StateOf(v)
		return v == forge.Unknown || ok && (len(kind.States) == 0 || slices.Contains(kind.States, v))
	})
	if c.decl.Decisions == nil || !kind.Reviews {
		clearField(ctx, c, "Detection.ReviewDecision", &d.ReviewDecision)
	} else {
		d.ReviewDecision = c.closed(ctx, "Detection.ReviewDecision", d.ReviewDecision, c.optional(c.decl.Decisions.Values))
	}
	if c.decl.CI == nil || !kind.Head {
		clearField(ctx, c, "Detection.Rollup", &d.Rollup)
	} else {
		d.Rollup = c.closed(ctx, "Detection.Rollup", d.Rollup, c.optional(c.decl.CI.Rollups))
	}
	if !fingerprintPattern.MatchString(d.Fingerprint) {
		clearField(ctx, c, "Detection.Fingerprint", &d.Fingerprint)
	}
	if d.ForkRepoID != "" && !forge.ValidID(d.ForkRepoID) {
		clearField(ctx, c, "Detection.ForkRepoID", &d.ForkRepoID)
	}
	return ""
}

// inRange reports whether n is a number a derived subject, always a
// change and so numbered, can have.
func inRange(n int) bool { return n >= 1 && n <= math.MaxInt32 }

// optional accepts "", forge.Unknown and the values of set.
func (*client) optional(set []string) func(string) bool {
	return func(v string) bool { return v == "" || v == forge.Unknown || slices.Contains(set, v) }
}

func (c *client) declaresKind(k forge.ThreadKind) bool {
	return slices.ContainsFunc(c.decl.Kinds, func(x forge.Kind) bool { return x.Kind == k })
}

// spaceFits reports whether space is that of kind k, or, for a kind the
// declaration does not name, any space it declares.
func (c *client) spaceFits(k forge.ThreadKind, space string) bool {
	if c.declaresKind(k) {
		return c.decl.KindOf(k).Space == space
	}
	_, ok := c.decl.SpaceOf(space)
	return ok
}

// changeKind returns the kind the declaration marks Change, and whether it
// marks one.
func (c *client) changeKind() (forge.Kind, bool) {
	i := slices.IndexFunc(c.decl.Kinds, func(k forge.Kind) bool { return k.Change })
	if i < 0 {
		return forge.Kind{}, false
	}
	return c.decl.Kinds[i], true
}

// standing returns a's standing checked: "", forge.Unknown and a declared
// standing pass.
func (c *client) standing(ctx context.Context, a forge.Actor) forge.Actor {
	a.Standing = c.closed(ctx, "Actor.Standing", a.Standing, func(v string) bool {
		_, ok := c.decl.StandingOf(v)
		return ok || v == "" || v == forge.Unknown
	})
	return a
}

// Content drops the items of a kind the declaration does not name or d's
// kind cannot have, with their totals, and events of no known kind or
// naming a commit that is not one, and checks the standings and review
// states of the rest. It keeps ReviewsComplete only where d's kind has
// reviews and the declaration withdraws a verdict by absence.
func (c *client) Content(ctx context.Context, d forge.Detection, window int) (_ forge.Content, err error) {
	defer Recover(ctx, c.log, c.host, "Content", &err)
	ct, err := c.inner.Content(ctx, d, window)
	if err != nil {
		return forge.Content{}, err
	}
	kind := c.decl.KindOf(d.Kind)
	out := forge.Content{Overflow: ct.Overflow, ReviewsComplete: ct.ReviewsComplete}
	if c.decl.Withdrawal == nil || !kind.Reviews {
		clearField(ctx, c, "Content.ReviewsComplete", &out.ReviewsComplete)
	}
	if ct.Totals != nil {
		out.Totals = make(map[forge.ItemKind]int, len(ct.Totals))
		for k, n := range ct.Totals {
			if field := c.itemFault(k, kind); field != "" {
				c.warn(ctx, msgDropped, field)
			} else {
				out.Totals[k] = n
			}
		}
	}
	for i := range ct.Items {
		it := ct.Items[i]
		if field := c.itemFault(it.Kind, kind); field != "" {
			c.warn(ctx, msgDropped, field)
			continue
		}
		it.Actor = c.standing(ctx, it.Actor)
		if it.Kind == forge.Review {
			it.ReviewState = c.closed(ctx, "Item.ReviewState", it.ReviewState, func(v string) bool {
				return v == "" || v == forge.Unknown || slices.ContainsFunc(c.decl.Verdicts, func(x forge.Verdict) bool { return x.Value == v })
			})
		} else {
			clearField(ctx, c, "Item.ReviewState", &it.ReviewState)
		}
		out.Items = append(out.Items, it)
	}
	for _, ev := range ct.Events {
		switch {
		case ev.Kind < forge.Labeled || ev.Kind > forge.Committed:
			c.warn(ctx, msgDropped, "Event.Kind")
			continue
		case ev.Kind == forge.ForcePushed && !forge.ValidCommit(ev.After):
			c.warn(ctx, msgDropped, "Event.After")
			continue
		case ev.Kind == forge.Committed && !forge.ValidCommit(ev.Name):
			c.warn(ctx, msgDropped, "Event.Name")
			continue
		}
		ev.Actor = c.standing(ctx, ev.Actor)
		out.Events = append(out.Events, ev)
	}
	return out, nil
}

// itemFault returns the field that drops an item of kind k on a thread of
// kind, "" when none does.
func (c *client) itemFault(k forge.ItemKind, kind forge.Kind) string {
	switch _, ok := c.decl.ItemOf(k); {
	case !ok:
		return "Item.Kind"
	case k == forge.Review && !kind.Reviews:
		return "Item.Review"
	case k == forge.InlineComment && !kind.Head:
		return "Item.InlineComment"
	}
	return ""
}

// Checks keeps only the entries of the nodes asked, refuses an entry whose
// head is not a commit, and checks each check's status and conclusion. On a
// host with no CI the client is not called, and the answer is empty.
func (c *client) Checks(ctx context.Context, ds []forge.Detection) (_ map[string]forge.HeadChecks, err error) {
	defer Recover(ctx, c.log, c.host, "Checks", &err)
	if c.decl.CI == nil {
		return map[string]forge.HeadChecks{}, nil
	}
	res, err := c.inner.Checks(ctx, ds)
	if err != nil {
		return nil, err
	}
	ci := c.decl.CI
	out := make(map[string]forge.HeadChecks, len(res))
	for id, hc := range res {
		switch {
		case !slices.ContainsFunc(ds, func(d forge.Detection) bool { return d.NodeID == id }):
			c.warn(ctx, msgDropped, "HeadChecks.NodeID")
			continue
		case hc.Err != nil:
			out[id] = forge.HeadChecks{Err: hc.Err}
			continue
		case !forge.ValidCommit(hc.HeadOID):
			out[id] = forge.HeadChecks{Err: c.malformed(ctx, "HeadChecks.HeadOID")}
			continue
		}
		checks := slices.Clone(hc.Checks)
		for i := range checks {
			checks[i].Status = c.closed(ctx, "Check.Status", checks[i].Status, func(v string) bool {
				return v == forge.Unknown || slices.Contains(ci.Statuses, v)
			})
			checks[i].Conclusion = c.closed(ctx, "Check.Conclusion", checks[i].Conclusion, c.optional(ci.Conclusions))
		}
		out[id] = forge.HeadChecks{HeadOID: hc.HeadOID, Checks: checks, Incomplete: hc.Incomplete}
	}
	return out, nil
}

// Derived keeps only the subjects found on the host read through, in the
// space of the declaration's change kind, with valid ids and numbers in
// range that differ, each node once, and on one of the paths asked unless
// the subject is assigned to the account passed; it keeps only the left-out
// paths that were asked, and says nothing of the search across the host
// when no account was passed. On a host whose declaration has no derived
// subjects the client is not called, and the answer is forge.ErrNotFound.
func (c *client) Derived(ctx context.Context, groups [][]string, account string, requestTimeout time.Duration) (
	_ forge.DerivedSearch, err error,
) {
	defer Recover(ctx, c.log, c.host, "Derived", &err)
	if c.decl.Derived == nil {
		return forge.DerivedSearch{}, forge.ErrNotFound
	}
	res, err := c.inner.Derived(ctx, groups, account, requestTimeout)
	if err != nil {
		return forge.DerivedSearch{}, err
	}
	asked := map[string]bool{}
	for _, g := range groups {
		for _, p := range g {
			asked[strings.ToLower(p)] = true
		}
	}
	out := forge.DerivedSearch{
		Failed: c.askedOnly(ctx, "DerivedSearch.Failed", res.Failed, asked),
		Cut:    c.askedOnly(ctx, "DerivedSearch.Cut", res.Cut, asked),
		Unread: c.askedOnly(ctx, "DerivedSearch.Unread", res.Unread, asked),
	}
	if account != "" {
		out.AssignedFailed, out.AssignedCut, out.AssignedUnread = res.AssignedFailed, res.AssignedCut, res.AssignedUnread
	} else if res.AssignedFailed || res.AssignedCut || res.AssignedUnread {
		c.warn(ctx, msgReplaced, "DerivedSearch.Assigned")
	}
	seen := map[string]bool{}
	for _, f := range res.Found {
		if field := c.derivedFault(f, asked, account); field != "" {
			c.warn(ctx, msgDropped, field)
			continue
		}
		if seen[f.NodeID] {
			c.warn(ctx, msgDropped, "Derived.NodeID")
			continue
		}
		seen[f.NodeID] = true
		out.Found = append(out.Found, f)
	}
	return out, nil
}

// derivedFault returns the first field that drops f, "" when none does.
func (c *client) derivedFault(f forge.Derived, asked map[string]bool, account string) string {
	change, _ := c.changeKind()
	switch {
	case !strings.EqualFold(f.Ref.Host, c.host):
		return "Derived.Ref.Host"
	case !forge.ValidPath(f.Ref.Repo):
		return "Derived.Ref.Repo"
	case f.Assigned && account == "":
		return "Derived.Assigned"
	case !asked[strings.ToLower(f.Ref.Repo)] && !f.Assigned:
		return "Derived.Ref.Repo"
	case f.Ref.Space != change.Space:
		return "Derived.Ref.Space"
	case f.Ref.Ident != "":
		return "Derived.Ref.Ident"
	case !inRange(f.Ref.Number) || !inRange(f.Of) || f.Ref.Number == f.Of:
		return "Derived.Of"
	case !forge.ValidID(f.NodeID):
		return "Derived.NodeID"
	case !forge.ValidID(f.RepoID):
		return "Derived.RepoID"
	}
	return ""
}

// askedOnly returns the paths among ps that were asked, dropping the rest.
func (c *client) askedOnly(ctx context.Context, field string, ps []string, asked map[string]bool) []string {
	if ps == nil {
		return nil
	}
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		if asked[strings.ToLower(p)] {
			out = append(out, p)
		} else {
			c.warn(ctx, msgDropped, field)
		}
	}
	return out
}

// OriginalBy checks the original's detection as Resolve does, and clears
// what the account did on it unless it is of the declaration's change kind.
// On a host whose declaration has no derived subjects the client is not
// called, and the answer is forge.ErrNotFound.
func (c *client) OriginalBy(ctx context.Context, ref forge.ThreadRef, account string) (_ forge.Original, err error) {
	defer Recover(ctx, c.log, c.host, "OriginalBy", &err)
	if c.decl.Derived == nil {
		return forge.Original{}, forge.ErrNotFound
	}
	o, err := c.inner.OriginalBy(ctx, ref, account)
	if err != nil {
		return forge.Original{}, err
	}
	if field := c.thread(ctx, &o.Detection); field != "" {
		return forge.Original{}, c.malformed(ctx, field)
	}
	if change, ok := c.changeKind(); !ok || o.Detection.Kind != change.Kind {
		clearField(ctx, c, "Original.MergedByAccount", &o.MergedByAccount)
		clearField(ctx, c, "Original.ApprovedByAccount", &o.ApprovedByAccount)
	}
	return o, nil
}

// Member passes a declared standing and forge.Unknown, and replaces any
// other standing with forge.Unknown. On a host whose declaration has no
// member lookup the client is not called, and the answer is
// forge.ErrNotFound.
func (c *client) Member(ctx context.Context, path, login string) (_ forge.Membership, err error) {
	defer Recover(ctx, c.log, c.host, "Member", &err)
	if c.decl.Lookup == nil {
		return forge.Membership{}, forge.ErrNotFound
	}
	m, err := c.inner.Member(ctx, path, login)
	if err != nil {
		return forge.Membership{}, err
	}
	m.Standing = c.closed(ctx, "Membership.Standing", m.Standing, func(v string) bool {
		_, ok := c.decl.StandingOf(v)
		return ok || v == forge.Unknown
	})
	return m, nil
}

// CommitsBy refuses the whole read unless it answers each ref asked, in
// order; it refuses an entry whose detection Resolve would refuse, and
// keeps only the ids that are full commit ids, in lower case. On a host
// whose declaration has no commit reports, or with no account, the client
// is not called, and the answer is forge.ErrNotFound.
func (c *client) CommitsBy(ctx context.Context, refs []forge.ThreadRef, account string) (_ []forge.Commits, err error) {
	defer Recover(ctx, c.log, c.host, "CommitsBy", &err)
	if c.decl.Commits == nil || account == "" {
		return nil, forge.ErrNotFound
	}
	res, err := c.inner.CommitsBy(ctx, refs, account)
	if err != nil {
		return nil, err
	}
	if len(res) != len(refs) {
		return nil, c.malformed(ctx, "Commits")
	}
	for i := range res {
		if res[i].Ref != refs[i] {
			return nil, c.malformed(ctx, "Commits.Ref")
		}
	}
	out := make([]forge.Commits, len(res))
	for i := range res {
		r := &res[i]
		out[i].Ref = r.Ref
		if r.Err != nil {
			out[i].Err = r.Err
			continue
		}
		d := r.Detection
		if field := c.thread(ctx, &d); field != "" {
			out[i].Err = c.malformed(ctx, field)
			continue
		}
		out[i].Detection = d
		for _, oid := range r.OIDs {
			if forge.CommitID(oid) {
				out[i].OIDs = append(out[i].OIDs, strings.ToLower(oid))
			} else {
				c.warn(ctx, msgDropped, "Commits.OIDs")
			}
		}
	}
	return out, nil
}
