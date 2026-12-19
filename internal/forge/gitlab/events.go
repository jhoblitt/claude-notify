package gitlab

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// The bounds of the client's memory of events: the most merge requests it
// remembers, and the most it backfills, reading the events of one it has
// no memory of, in any backfillWindow, so backfills take a bounded share of
// the host's pace.
const (
	memoryCap      = 10_000
	maxBackfills   = 4
	backfillWindow = time.Minute
)

// maxEvents is the most events of each kind a read keeps: the newest.
const maxEvents = 100

// remembered is what the client remembers of one merge request: the state
// and labels a content read saw in its detection, and the state and label
// events it read for them, oldest first; and the detection's updated-at time
// at the last read the entry answered or was made by.
type remembered struct {
	updatedAt time.Time
	state     string
	labels    []string // sorted
	events    []forge.Event
	// restored marks an entry a previous run kept, until it answers a read.
	restored bool
	used     uint64 // when last used, on memory's clock of uses
}

// memory is the client's memory of events, by node id, the least recently
// used merge request forgotten first once it holds cap, and the times of
// its recent backfills.
type memory struct {
	mu        sync.Mutex
	cap       int
	byNode    map[string]*remembered
	uses      uint64
	backfills []time.Time
	// changes counts the changes to what Export returns.
	changes uint64
}

func newMemory() *memory {
	return &memory{cap: memoryCap, byNode: map[string]*remembered{}}
}

// use marks r used now.
func (m *memory) use(r *remembered) {
	m.uses++
	r.used = m.uses
}

// recall is what memory knows of a merge request's events.
type recall int

const (
	// recalled: its state and labels are those remembered, so are its events.
	recalled recall = iota
	// changed: it is remembered with another state or labels.
	changed
	// backfill: it is not remembered, and a backfill slot was taken for it.
	backfill
	// deferred: it is not remembered, and no backfill slot is free.
	deferred
)

// recall returns the events remembered for node under state and labels
// (sorted), at updated, or why there are none; a merge request not
// remembered takes a backfill slot at now when one is free. An entry a
// previous run kept answers only a merge request that has not moved since:
// its updated-at time, which it must have, is unchanged too. Otherwise it is
// dropped, since across the restart the state and labels may have changed
// and changed back, and its events would name the wrong actors. Once it has
// answered it is an entry like any other.
func (m *memory) recall(node string, updated time.Time, state string, labels []string, now time.Time) (
	[]forge.Event, recall,
) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.byNode[node]; ok {
		same := r.state == state && slices.Equal(r.labels, labels)
		if !r.restored || same && !r.updatedAt.IsZero() && r.updatedAt.Equal(updated) {
			m.use(r)
			if !same {
				return nil, changed
			}
			r.restored = false
			if !r.updatedAt.Equal(updated) {
				r.updatedAt = updated
				m.changes++
			}
			return slices.Clone(r.events), recalled
		}
		delete(m.byNode, node)
		m.changes++
	}
	m.backfills = slices.DeleteFunc(m.backfills, func(t time.Time) bool { return now.Sub(t) >= backfillWindow })
	if len(m.backfills) >= maxBackfills {
		return nil, deferred
	}
	m.backfills = append(m.backfills, now)
	return nil, backfill
}

// remember keeps events for node under state and labels (sorted), read at
// updated, forgetting the least recently used merge request beyond the cap.
func (m *memory) remember(node string, updated time.Time, state string, labels []string, events []forge.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.put(node, &remembered{updatedAt: updated, state: state, labels: slices.Clone(labels), events: slices.Clone(events)})
	m.changes++
}

// put makes r node's entry, forgetting the least recently used merge
// request beyond the cap. m.mu must be held.
func (m *memory) put(node string, r *remembered) {
	m.use(r)
	m.byNode[node] = r
	for len(m.byNode) > m.cap {
		var oldest string
		for n, x := range m.byNode {
			if oldest == "" || x.used < m.byNode[oldest].used {
				oldest = n
			}
		}
		delete(m.byNode, oldest)
	}
}

type restUser struct {
	Username string `json:"username"`
}

type restLabel struct {
	Name string `json:"name"`
}

// restStateEvent and restLabelEvent are one resource state event and one
// resource label event; the values nullable lists may be null.
type (
	restStateEvent struct {
		User      *restUser `json:"user"`
		CreatedAt time.Time `json:"created_at"`
		State     string    `json:"state"`
	}
	restLabelEvent struct {
		User      *restUser  `json:"user"`
		CreatedAt time.Time  `json:"created_at"`
		Action    string     `json:"action"`
		Label     *restLabel `json:"label"`
	}
)

// The events kept, by a state event's state and a label event's action;
// any other is dropped.
var (
	stateEvents = map[string]forge.EventKind{"closed": forge.Closed, "merged": forge.Merged, "reopened": forge.Reopened}
	labelEvents = map[string]forge.EventKind{"add": forge.Labeled, "remove": forge.Unlabeled}
)

// events reads the newest maxEvents state events and the newest maxEvents
// label events of thread iid of space sp of project, and returns those it
// keeps, oldest first. Their actors' bot-ness is unknown: REST does not
// report it.
func (c *Client) events(ctx context.Context, sp *numberSpace, project int64, iid int, viewer string) (
	[]forge.Event, error,
) {
	base := "/v4/projects/" + strconv.FormatInt(project, 10) + "/" + sp.segment + "/" + strconv.Itoa(iid)
	states, err := newestEvents[restStateEvent](ctx, c, base+"/resource_state_events")
	if err != nil {
		return nil, fmt.Errorf("reading state events: %w", err)
	}
	labels, err := newestEvents[restLabelEvent](ctx, c, base+"/resource_label_events")
	if err != nil {
		return nil, fmt.Errorf("reading label events: %w", err)
	}
	type dated struct {
		at    time.Time
		order int
		event forge.Event
	}
	var all []dated
	keep := func(user *restUser, at time.Time, kind forge.EventKind, name string) {
		e := forge.Event{Kind: kind, Name: name, Actor: forge.Actor{BotUnknown: true}}
		if user != nil {
			e.Actor.Login = user.Username
			e.Actor.IsViewer = strings.EqualFold(user.Username, viewer)
		}
		all = append(all, dated{at: at, order: len(all), event: e})
	}
	for _, re := range states {
		if kind, ok := stateEvents[re.State]; ok {
			keep(re.User, re.CreatedAt, kind, "")
		}
	}
	for _, re := range labels {
		// A deleted label's events name no label.
		if kind, ok := labelEvents[re.Action]; ok && re.Label != nil {
			keep(re.User, re.CreatedAt, kind, re.Label.Name)
		}
	}
	slices.SortStableFunc(all, func(a, b dated) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.order, b.order)) })
	out := make([]forge.Event, len(all))
	for i, d := range all {
		out[i] = d.event
	}
	return out, nil
}

// newestEvents reads the newest maxEvents events at path, oldest first.
// GitLab answers these lists oldest first whatever sort is asked, so they
// are the last page, and when it is short the tail of the one before it,
// found by number from the first page's total; an answer with no total is
// one page. At most three requests.
func newestEvents[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	first, pages, err := eventPage[T](ctx, c, path, 1)
	if err != nil {
		return nil, err
	}
	if pages <= 1 {
		return tail(first, maxEvents), nil
	}
	last, _, err := eventPage[T](ctx, c, path, pages)
	if err != nil {
		return nil, err
	}
	if len(last) >= maxEvents {
		return tail(last, maxEvents), nil
	}
	before := first
	if pages > 2 {
		if before, _, err = eventPage[T](ctx, c, path, pages-1); err != nil {
			return nil, err
		}
	}
	return slices.Concat(tail(before, maxEvents-len(last)), last), nil
}

// eventPage reads page n of the events at path and the number of pages the
// answer reports: 1 when it reports none, and forge.ErrMalformed when it is
// not a positive number.
func eventPage[T any](ctx context.Context, c *Client, path string, n int) (events []T, pages int, err error) {
	var raw json.RawMessage
	query := url.Values{"per_page": {strconv.Itoa(maxEvents)}, "page": {strconv.Itoa(n)}}
	header, err := c.get(ctx, path, query, &raw)
	if err != nil {
		return nil, 0, err
	}
	var answered []*T
	if decodeErr := decode(raw, &answered); decodeErr != nil {
		return nil, 0, fmt.Errorf("decoding events: %w", decodeErr)
	}
	events = make([]T, len(answered))
	for i, e := range answered {
		events[i] = *e
	}
	total := header.Get("X-Total-Pages")
	if total == "" {
		return events, 1, nil
	}
	pages, err = strconv.Atoi(total)
	if err != nil || pages < 1 {
		return nil, 0, fmt.Errorf("%w: a page count", forge.ErrMalformed)
	}
	return events, pages, nil
}

func tail[T any](xs []T, n int) []T {
	return xs[max(0, len(xs)-n):]
}
