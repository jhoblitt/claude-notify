// Package toy is a provider only specs use. Its words are its own, it has
// two number spaces on a path of any depth, and every read answers from
// what a spec put in, so specs can show that the core names no forge.
package toy

import (
	"context"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Token is what the toy's own token source yields.
const Token = "toy-token"

var (
	pathPattern   = regexp.MustCompile(`^[a-z0-9-]+(/[a-z0-9-]+)+$`)
	numberPattern = regexp.MustCompile(`^[1-9]\d{0,9}$`)
	spaces        = []space{{"#", "issue", "-/tickets"}, {"!", "change", "-/proposals"}}
)

// space is one of the toy's number spaces: its sigil, its name, and the
// link path of the one kind numbered in it.
type space struct{ sigil, name, link string }

// Provider is the toy as a forge.Provider. It is safe for concurrent use.
type Provider struct {
	mu         sync.Mutex
	readers    map[string]*Reader
	clientErr  error
	tokenErr   error
	recognized [][]forge.Host
	opened     []forge.HostConfig
	amendments []func(*forge.Declaration)
}

var (
	_ forge.Provider = (*Provider)(nil)
	_ forge.Client   = (*Reader)(nil)
)

// New returns a toy provider with no readers.
func New() *Provider {
	return &Provider{readers: map[string]*Reader{}}
}

// Declaration returns the toy's declaration, a fresh copy each call, with
// every amendment Amend was given applied in order.
func (p *Provider) Declaration() forge.Declaration {
	p.mu.Lock()
	amendments := slices.Clone(p.amendments)
	p.mu.Unlock()
	d := declaration()
	for _, amend := range amendments {
		amend(&d)
	}
	return d
}

// Amend makes every later Declaration apply f, after the amendments given
// before it.
func (p *Provider) Amend(f func(*forge.Declaration)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.amendments = append(p.amendments, f)
}

// declaration is the toy's declaration before any amendment.
func declaration() forge.Declaration {
	crew := forge.Nouns{One: "a crew member", Many: "crew members"}
	return forge.Declaration{
		Name:   "toy",
		Title:  "Toy",
		Spaces: []forge.Space{{Name: "issue", Sigil: "#"}, {Name: "change", Sigil: "!"}},
		Kinds: []forge.Kind{
			{Kind: forge.Issue, Space: "issue", Noun: "ticket", LinkPath: "-/tickets"},
			{Kind: forge.Change, Space: "change", Noun: "proposal", LinkPath: "-/proposals", Head: true, Reviews: true, Change: true},
		},
		OtherKind: forge.Kind{Noun: "thing", LinkPath: "-/things"},
		States: []forge.State{
			{Value: "active", Level: "ACTIVE", Change: "Revived", Open: true},
			{Value: "done", Level: "FINISHED", Change: "Finished", Event: forge.Closed},
		},
		Standings: []forge.Standing{
			{Value: "captain", Word: "captain", Description: crew, Named: true},
			{Value: "deckhand", Word: "deckhand", Description: crew},
			{Value: "none"},
		},
		DefaultWake: []string{"captain"},
		Verdicts: []forge.Verdict{
			{Value: "aye", Lead: "Vote", Word: "AYE"},
			{Value: "nay", Lead: "Vote", Word: "NAY"},
			{Value: "draft", Lead: "Vote", Word: "DRAFT", Unsubmitted: true},
		},
		OtherVerdict: forge.Verdict{Lead: "Vote", Word: forge.Unknown},
		Decisions:    &forge.Decisions{Values: []string{"CARRIED", "DEFEATED"}, None: "undecided"},
		CI: &forge.CI{
			Rollups:          []string{"", "CALM", "STORM"},
			FailingRollups:   []string{"STORM"},
			Statuses:         []string{"MOORED", "SAILING", "DOCKED"},
			Conclusions:      []string{"", "ARRIVED", "SUNK"},
			Passing:          []string{"ARRIVED"},
			Failing:          []string{"SUNK"},
			RunningStatuses:  []string{"SAILING"},
			AwaitingStatuses: []string{"MOORED"},
			Awaiting:         forge.Nouns{One: "vessel still moored", Many: "vessels still moored"},
		},
		Items: []forge.ItemWords{
			{Kind: forge.Comment, Noun: forge.Nouns{One: "note", Many: "notes"}},
			{Kind: forge.Review, Noun: forge.Nouns{One: "vote", Many: "votes"}},
		},
		MaxLogin: 64,
		MaxPath:  200,
		Derived: &forge.DerivedWords{
			Opened:     forge.Phrase{Before: "follow-up of your proposal"},
			Committed:  forge.Phrase{Before: "follow-up of proposal", After: "which you committed to"},
			Assigned:   forge.Phrase{Before: "follow-up of proposal", After: "assigned to you"},
			Status:     "follow-up of",
			Unread:     "the toy reads at most 2 follow-up searches of up to 10 proposals a round; the rest wait for later rounds",
			Requests:   2,
			PerRequest: 10,
		},
		Commits: &forge.CommitReports{Batch: 5},
	}
}

// Recognize reads <host>/<path>#<N> and <host>/<path>!<N>, and the URLs
// <web base>/<path>/-/tickets/<N> and <web base>/<path>/-/proposals/<N>, on
// one of hosts. It records the hosts it was given.
func (p *Provider) Recognize(s string, hosts []forge.Host) (forge.ThreadRef, bool) {
	p.mu.Lock()
	p.recognized = append(p.recognized, slices.Clone(hosts))
	p.mu.Unlock()
	for _, h := range hosts {
		for _, sp := range spaces {
			if h.Web != "" {
				if ref, ok := recognize(s, h.Web+"/", "/"+sp.link+"/", h.Name, sp.name); ok {
					return ref, true
				}
			}
			if ref, ok := recognize(s, h.Name+"/", sp.sigil, h.Name, sp.name); ok {
				return ref, true
			}
		}
	}
	return forge.ThreadRef{}, false
}

// recognize reads s as prefix, a path, sep and a number, a reference to
// that number in space on host.
func recognize(s, prefix, sep, host, space string) (forge.ThreadRef, bool) {
	rest, ok := strings.CutPrefix(s, prefix)
	if !ok {
		return forge.ThreadRef{}, false
	}
	path, number, ok := strings.Cut(rest, sep)
	if !ok {
		return forge.ThreadRef{}, false
	}
	return threadRef(host, path, space, number)
}

func threadRef(host, path, space, number string) (forge.ThreadRef, bool) {
	if !numberPattern.MatchString(number) {
		return forge.ThreadRef{}, false
	}
	n, err := strconv.Atoi(number)
	ref := forge.ThreadRef{Host: host, Repo: path, Space: space, Number: n}
	if err != nil || !validRef(ref) {
		return forge.ThreadRef{}, false
	}
	return ref, true
}

// Recognized returns the hosts each Recognize call was given, in call
// order.
func (p *Provider) Recognized() [][]forge.Host {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.recognized)
}

// ValidRef reports whether t has a path of two or more segments of
// [a-z0-9-], a declared space and a positive number.
func (*Provider) ValidRef(t forge.ThreadRef) bool { return validRef(t) }

func validRef(t forge.ThreadRef) bool {
	declared := slices.ContainsFunc(spaces, func(sp space) bool { return sp.name == t.Space })
	return declared && pathPattern.MatchString(t.Repo) && t.Number > 0 && t.Number <= math.MaxInt32
}

// DerivedGroups puts every path in one group, in order.
func (*Provider) DerivedGroups(paths []string) [][]string {
	if len(paths) == 0 {
		return nil
	}
	return [][]string{slices.Clone(paths)}
}

// TokenSource returns h.Token when set, else a source that yields Token,
// or the error FailToken was given once it has been.
func (p *Provider) TokenSource(h forge.HostConfig) forge.TokenSource {
	if h.Token != nil {
		return h.Token
	}
	return tokenSource{p}
}

type tokenSource struct{ p *Provider }

func (t tokenSource) Token(context.Context) (string, error) {
	t.p.mu.Lock()
	defer t.p.mu.Unlock()
	if t.p.tokenErr != nil {
		return "", t.p.tokenErr
	}
	return Token, nil
}

// FailToken makes the toy's own token source fail with err.
func (p *Provider) FailToken(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tokenErr = err
}

// Client returns the reader for h.Name, or the error FailClient was given.
// It records h.
func (p *Provider) Client(h forge.HostConfig) (forge.Client, error) {
	p.mu.Lock()
	p.opened = append(p.opened, h)
	err := p.clientErr
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return p.Reader(h.Name), nil
}

// Opened returns the configuration each Client call was given, in call
// order.
func (p *Provider) Opened() []forge.HostConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.opened)
}

// FailClient makes Client fail with err.
func (p *Provider) FailClient(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clientErr = err
}

// Reader returns the one reader for host, made on first use.
func (p *Provider) Reader(host string) *Reader {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.readers[host]
	if !ok {
		r = &Reader{
			detections: map[string]forge.Detection{},
			content:    map[string]forge.Content{},
			checks:     map[string]forge.HeadChecks{},
			budget:     forge.Budget{Remaining: 5000},
		}
		p.readers[host] = r
	}
	return r
}

// Reader is the toy's client for one host. It answers every read from what
// a spec put in, and records every call. It is safe for concurrent use.
type Reader struct {
	mu         sync.Mutex
	calls      []string
	detections map[string]forge.Detection
	order      []string // node ids in put order
	content    map[string]forge.Content
	resolved   map[forge.ThreadRef]forge.Detection // by PutResolve
	checks     map[string]forge.HeadChecks
	account    forge.Account
	accountErr error
	gate       chan struct{} // while open, Account waits for it to close
	budget     forge.Budget
	detectErr  error
	derived    []forge.Derived
	leftOut    forge.DerivedSearch
	originals  map[forge.ThreadRef]forge.Original
	commits    map[forge.ThreadRef]forge.Commits
	members    map[member]forge.Membership
	memberErr  error
	// answers are what the Answer methods stated, each set or nil.
	answers answers
}

// answers are the exact answers a spec stated, which stand in for what the
// reader would work out from what was put.
type answers struct {
	detect  []forge.Detection
	checks  map[string]forge.HeadChecks
	derived *forge.DerivedSearch
	commits []forge.Commits
}

func (r *Reader) record(call string) {
	r.calls = append(r.calls, call)
}

// Calls returns one entry per call, in call order: the method's name, and
// for Detect and Checks ":" and the node ids asked for, for Derived ":"
// and the paths, for CommitsBy ":" and the refs, and for OriginalBy ":"
// and the ref, comma-separated; Derived, CommitsBy and OriginalBy then add
// "@" and the account they were given. A ref is written
// <host>/<path><sigil><N>. Member is written Member:<path>@<login>.
func (r *Reader) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// Put stores d and its content c, keyed by d.NodeID; Resolve also finds d
// by d.Ref.
func (r *Reader) Put(d forge.Detection, c forge.Content) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.detections[d.NodeID]; !ok {
		r.order = append(r.order, d.NodeID)
	}
	r.detections[d.NodeID] = d
	r.content[d.NodeID] = c
}

// PutResolve makes Resolve answer d, exactly as given, for ref, whatever
// was put for ref.
func (r *Reader) PutResolve(ref forge.ThreadRef, d forge.Detection) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resolved == nil {
		r.resolved = map[forge.ThreadRef]forge.Detection{}
	}
	r.resolved[ref] = d
}

// PutChecks stores the head checks Checks returns for the node nodeID.
func (r *Reader) PutChecks(nodeID string, c forge.HeadChecks) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks[nodeID] = c
}

// SetAccount makes Account return an account of login alone, or err.
func (r *Reader) SetAccount(login string, err error) {
	r.PutAccount(forge.Account{Login: login}, err)
}

// PutAccount makes Account return a, or err when err is not nil.
func (r *Reader) PutAccount(a forge.Account, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.account, r.accountErr = a, err
}

// BlockAccount makes Account wait, from now on, until release is called
// or the call's context ends. Calling release again does nothing.
func (r *Reader) BlockAccount() (release func()) {
	gate := make(chan struct{})
	r.mu.Lock()
	r.gate = gate
	r.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }
}

// AnswerDetect makes Detect answer ds, exactly as given, whatever ids it is
// asked for.
func (r *Reader) AnswerDetect(ds []forge.Detection) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers.detect = slices.Clone(ds)
}

// AnswerChecks makes Checks answer m, exactly as given, whatever nodes it
// is asked for.
func (r *Reader) AnswerChecks(m map[string]forge.HeadChecks) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers.checks = maps.Clone(m)
}

// AnswerDerived makes Derived answer s, exactly as given, whatever paths
// and account it is asked with.
func (r *Reader) AnswerDerived(s forge.DerivedSearch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s.Found = slices.Clone(s.Found)
	r.answers.derived = &s
}

// AnswerCommits makes CommitsBy answer cs, exactly as given, whatever refs
// it is asked for.
func (r *Reader) AnswerCommits(cs []forge.Commits) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers.commits = slices.Clone(cs)
}

// SetBudget sets the budget Detect reports; it starts at 5000 remaining.
func (r *Reader) SetBudget(b forge.Budget) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.budget = b
}

// FailDetect makes Detect fail with err.
func (r *Reader) FailDetect(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.detectErr = err
}

// PutDerived adds d to the derived subjects Derived finds.
func (r *Reader) PutDerived(d forge.Derived) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.derived = append(r.derived, d)
}

// SetDerivedLeftOut makes this Derived call and later ones list failed,
// cut and unread as the paths left out that way; with assigned, the search
// across the host is left out in each way whose list is not nil.
func (r *Reader) SetDerivedLeftOut(failed, cut, unread []string, assigned bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.leftOut = forge.DerivedSearch{
		Failed: failed, Cut: cut, Unread: unread,
		AssignedFailed: assigned && failed != nil,
		AssignedCut:    assigned && cut != nil,
		AssignedUnread: assigned && unread != nil,
	}
}

// PutOriginal makes OriginalBy return o for ref.
func (r *Reader) PutOriginal(ref forge.ThreadRef, o forge.Original) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.originals == nil {
		r.originals = map[forge.ThreadRef]forge.Original{}
	}
	r.originals[ref] = o
}

// PutCommits makes CommitsBy answer c for c.Ref.
func (r *Reader) PutCommits(c forge.Commits) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.commits == nil {
		r.commits = map[forge.ThreadRef]forge.Commits{}
	}
	r.commits[c.Ref] = c
}

// member is the path and login of one member lookup.
type member struct{ path, login string }

// PutMember makes Member answer m for exactly path and login.
func (r *Reader) PutMember(path, login string, m forge.Membership) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.members == nil {
		r.members = map[member]forge.Membership{}
	}
	r.members[member{path, login}] = m
}

// FailMember makes Member fail with err, whatever it is asked.
func (r *Reader) FailMember(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.memberErr = err
}

// Member returns the error FailMember was given, else what was put for
// path and login, or forge.ErrNotFound.
func (r *Reader) Member(_ context.Context, path, login string) (forge.Membership, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record("Member:" + path + "@" + login)
	if r.memberErr != nil {
		return forge.Membership{}, r.memberErr
	}
	m, ok := r.members[member{path, login}]
	if !ok {
		return forge.Membership{}, forge.ErrNotFound
	}
	return m, nil
}

// Account returns the account put, after waiting while BlockAccount holds
// it.
func (r *Reader) Account(ctx context.Context) (forge.Account, error) {
	r.mu.Lock()
	r.record("Account")
	gate := r.gate
	r.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return forge.Account{}, ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.accountErr != nil {
		return forge.Account{}, r.accountErr
	}
	return r.account, nil
}

// Resolve returns what PutResolve stated for exactly t, else the detection put
// whose reference has t's host and path, without regard to case, and t's
// space and number; any other reference is forge.ErrNotFound.
func (r *Reader) Resolve(_ context.Context, t forge.ThreadRef) (forge.Detection, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record("Resolve")
	if d, ok := r.resolved[t]; ok {
		return d, nil
	}
	for _, id := range r.order {
		if d := r.detections[id]; sameRef(d.Ref, t) {
			return d, nil
		}
	}
	return forge.Detection{}, forge.ErrNotFound
}

func sameRef(a, b forge.ThreadRef) bool {
	return strings.EqualFold(a.Host, b.Host) && strings.EqualFold(a.Repo, b.Repo) && a.Space == b.Space && a.Number == b.Number
}

// Detect returns what AnswerDetect stated, else the detection put for each
// id, in order, one not put carrying forge.ErrNotFound, with the budget set.
func (r *Reader) Detect(_ context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record("Detect:" + strings.Join(ids, ","))
	if r.detectErr != nil {
		return nil, forge.Budget{}, r.detectErr
	}
	if r.answers.detect != nil {
		return slices.Clone(r.answers.detect), r.budget, nil
	}
	out := make([]forge.Detection, 0, len(ids))
	for _, id := range ids {
		d, ok := r.detections[id]
		if !ok {
			d = forge.Detection{NodeID: id, Err: forge.ErrNotFound}
		}
		out = append(out, d)
	}
	return out, r.budget, nil
}

// Content returns the content put for d's node.
func (r *Reader) Content(_ context.Context, d forge.Detection, _ int) (forge.Content, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record("Content")
	c, ok := r.content[d.NodeID]
	if !ok {
		return forge.Content{}, forge.ErrNotFound
	}
	return c, nil
}

// Checks returns what AnswerChecks stated, else the head checks put for
// each node asked, keyed by node id; a node with none put is left out.
func (r *Reader) Checks(_ context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]string, len(ds))
	out := map[string]forge.HeadChecks{}
	for i := range ds {
		ids[i] = ds[i].NodeID
		if c, ok := r.checks[ids[i]]; ok {
			out[ids[i]] = c
		}
	}
	r.record("Checks:" + strings.Join(ids, ","))
	if r.answers.checks != nil {
		return maps.Clone(r.answers.checks), nil
	}
	return out, nil
}

// Derived returns what AnswerDerived stated, else, in put order, the
// derived subjects put on a path in groups and, with an account, every one
// put with Assigned set. With no account it clears Assigned on what it
// returns, as a search with no assignee knows nothing of assignment.
func (r *Reader) Derived(_ context.Context, groups [][]string, account string, _ time.Duration) (forge.DerivedSearch, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	paths := slices.Concat(groups...)
	r.record("Derived:" + strings.Join(paths, ",") + "@" + account)
	if r.answers.derived != nil {
		return *r.answers.derived, nil
	}
	res := forge.DerivedSearch{
		Failed: slices.Clone(r.leftOut.Failed), Cut: slices.Clone(r.leftOut.Cut), Unread: slices.Clone(r.leftOut.Unread),
		AssignedFailed: r.leftOut.AssignedFailed, AssignedCut: r.leftOut.AssignedCut, AssignedUnread: r.leftOut.AssignedUnread,
	}
	for _, d := range r.derived {
		switch {
		case account != "" && d.Assigned:
		case slices.Contains(paths, d.Ref.Repo):
			// Here d is marked assigned only when there is no account,
			// and a search with no account marks nothing assigned.
			d.Assigned = false
		default:
			continue
		}
		res.Found = append(res.Found, d)
	}
	return res, nil
}

// OriginalBy returns what was put for ref, or forge.ErrNotFound.
func (r *Reader) OriginalBy(_ context.Context, ref forge.ThreadRef, account string) (forge.Original, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record("OriginalBy:" + refName(ref) + "@" + account)
	o, ok := r.originals[ref]
	if !ok {
		return forge.Original{}, forge.ErrNotFound
	}
	return o, nil
}

// CommitsBy answers what AnswerCommits stated, else each ref, in order,
// with what was put for it, or with an entry whose Err is forge.ErrNotFound.
func (r *Reader) CommitsBy(_ context.Context, refs []forge.ThreadRef, account string) ([]forge.Commits, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make([]string, len(refs))
	out := make([]forge.Commits, len(refs))
	for i, ref := range refs {
		names[i] = refName(ref)
		c, ok := r.commits[ref]
		if !ok {
			c = forge.Commits{Ref: ref, Err: forge.ErrNotFound}
		}
		out[i] = c
	}
	r.record("CommitsBy:" + strings.Join(names, ",") + "@" + account)
	if r.answers.commits != nil {
		return slices.Clone(r.answers.commits), nil
	}
	return out, nil
}

// refName writes ref in the toy's short form; a space the toy does not
// declare takes the sigil "?".
func refName(ref forge.ThreadRef) string {
	sigil := "?"
	for _, sp := range spaces {
		if sp.name == ref.Space {
			sigil = sp.sigil
		}
	}
	return ref.Host + "/" + ref.Repo + sigil + strconv.Itoa(ref.Number)
}
