package gitlab

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// contentQuery reads one merge request's newest comments, its system notes
// left out by the filter, and its first page of approvers. No note's body
// is ever asked for.
const contentQuery = `query($p: [ID!]!, $i: [String!]!, $n: Int!) {
  currentUser { username }
  projects(ids: $p) { nodes { mergeRequests(iids: $i) { nodes {
    iid
    notes(filter: ONLY_COMMENTS, last: $n) { pageInfo { hasPreviousPage } nodes {
      id createdAt lastEditedAt lastEditedBy { username } system
      author { username bot } maxAccessLevelOfAuthor position { positionType }
    } }
    approvedBy(first: 100) { pageInfo { hasNextPage endCursor } nodes { id username bot } }
  } } } }
}`

// accessLevels maps maxAccessLevelOfAuthor, a role's name in title case,
// to the declared standing; GitLab answers null for an author with no
// membership.
var accessLevels = map[string]string{
	"Owner": "OWNER", "Maintainer": "MAINTAINER", "Developer": "DEVELOPER",
	"Reporter": "REPORTER", "Planner": "PLANNER", "Guest": "GUEST",
}

// noteGID is a note's global id: its class, which turns from Note to
// DiscussionNote when a reply makes a comment a thread, and its number.
var noteGID = regexp.MustCompile(`^gid://gitlab/[A-Za-z]+/([1-9]\d{0,18})$`)

type noteAuthor struct {
	Username string `json:"username"`
	Bot      bool   `json:"bot"`
}

type noteEditor struct {
	Username string `json:"username"`
}

type notePosition struct {
	PositionType string `json:"positionType"`
}

// noteNode is one note; the values nullable lists may be null.
type noteNode struct {
	ID                     string        `json:"id"`
	CreatedAt              time.Time     `json:"createdAt"`
	LastEditedAt           time.Time     `json:"lastEditedAt"`
	LastEditedBy           *noteEditor   `json:"lastEditedBy"`
	System                 bool          `json:"system"`
	Author                 *noteAuthor   `json:"author"`
	MaxAccessLevelOfAuthor *string       `json:"maxAccessLevelOfAuthor"`
	Position               *notePosition `json:"position"`
}

type previousPage struct {
	HasPreviousPage bool `json:"hasPreviousPage"`
}

type noteConnection struct {
	PageInfo *previousPage `json:"pageInfo"`
	Nodes    []*noteNode   `json:"nodes"`
}

type contentNode struct {
	Notes      *noteConnection `json:"notes"`
	ApprovedBy *userConnection `json:"approvedBy"`
}

// contentAnswer is a content query's answer; its projects are decoded by
// oneThread.
type contentAnswer struct {
	CurrentUser *currentUser    `json:"currentUser"`
	Projects    json.RawMessage `json:"projects"`
}

// Content reads the recent activity on the merge request d names: its
// newest window comments and inline comments, each with its author's
// standing; every approver, as a Review item; and its state and label
// events.
//
// Totals are set only when no comment is older than those read, Overflow
// otherwise. ReviewsComplete is set only when every page of approvers was
// read: a later page that failed, or approvers beyond maxPages pages, leave
// it unset. The events are the remembered ones while d's state and labels
// are those they were read for, and for an entry a previous run kept its
// updated-at time too; otherwise they are read, and remembered once every
// read of the call succeeded. Whether an event's actor is the account is
// decided from the account each call reads. A merge request not remembered
// is read only while a backfill slot is free; otherwise Content sends
// nothing and fails with forge.ErrDeferred.
func (c *Client) Content(ctx context.Context, d forge.Detection, window int) (forge.Content, error) {
	if window < 1 || window > forge.MaxWindow {
		return forge.Content{}, fmt.Errorf("reading a merge request's content: window %d is not in 1..%d", window, forge.MaxWindow)
	}
	project, sp, iid, ok := parseNodeID(d.NodeID)
	switch {
	case !ok:
		return forge.Content{}, fmt.Errorf("reading a merge request's content: %w", errNotShown)
	case sp != &spaceMergeRequests:
		return forge.Content{}, fmt.Errorf("reading %s's content: %w", sp.a(), sp.notShown)
	}
	labels := slices.Sorted(slices.Values(d.Labels))
	events, known := c.memory.recall(d.NodeID, d.UpdatedAt, d.State, labels, c.now())
	if known == deferred {
		return forge.Content{}, fmt.Errorf("reading a merge request's content: backfill beyond %d a minute: %w",
			maxBackfills, forge.ErrDeferred)
	}
	out, login, complete, err := c.comments(ctx, project, iid, window)
	if err != nil {
		return forge.Content{}, fmt.Errorf("reading a merge request's content: %w", err)
	}
	if known != recalled {
		if events, err = c.events(ctx, sp, project, iid, login); err != nil {
			return forge.Content{}, fmt.Errorf("reading a merge request's content: %w", err)
		}
		if complete {
			c.memory.remember(d.NodeID, d.UpdatedAt, d.State, labels, events)
		}
	}
	for i := range events {
		if events[i].Actor.Login != "" {
			events[i].Actor.IsViewer = strings.EqualFold(events[i].Actor.Login, login)
		}
	}
	out.Events = events
	return out, nil
}

// comments reads the comments and approvers of merge request iid of
// project, and returns them with the viewer's login and whether every read
// succeeded. A malformed first answer fails the read; a later page of
// approvers that fails or is malformed, or any page that names an approver
// by an id not a user's, leaves the approvers incomplete without failing
// the read, unless the pace, a hold or the context refused it.
func (c *Client) comments(ctx context.Context, project int64, iid, window int) (
	ct forge.Content, viewer string, complete bool, err error,
) {
	var answer json.RawMessage
	vars := map[string]any{"p": []string{projectGID(project)}, "i": []string{strconv.Itoa(iid)}, "n": window}
	if queryErr := c.query(ctx, contentQuery, vars, &answer); queryErr != nil {
		return forge.Content{}, "", false, queryErr
	}
	var out contentAnswer
	if decodeErr := decode(answer, &out); decodeErr != nil {
		return forge.Content{}, "", false, decodeErr
	}
	if viewer, err = viewerLogin(out.CurrentUser); err != nil {
		return forge.Content{}, "", false, err
	}
	raw, err := oneThread(answer, &spaceMergeRequests, strconv.Itoa(iid))
	if err != nil {
		return forge.Content{}, "", false, err
	}
	var n contentNode
	if decodeErr := decode(raw, &n); decodeErr != nil {
		return forge.Content{}, "", false, decodeErr
	}
	totals := map[forge.ItemKind]int{forge.Comment: 0, forge.InlineComment: 0}
	for _, note := range n.Notes.Nodes {
		if note.System {
			continue
		}
		it, itemErr := note.item(viewer)
		if itemErr != nil {
			return forge.Content{}, "", false, itemErr
		}
		totals[it.Kind]++
		ct.Items = append(ct.Items, it)
	}
	if n.Notes.PageInfo.HasPreviousPage {
		ct.Overflow = true
	} else {
		ct.Totals = totals
	}
	var r read
	approvers, all, pageErr := c.approvers(ctx, &r, project, strconv.Itoa(iid), n.ApprovedBy)
	if pageErr != nil && refusal(ctx, pageErr) {
		return forge.Content{}, "", false, pageErr
	}
	complete = pageErr == nil
	ct.ReviewsComplete = complete && all
	for _, a := range approvers {
		ct.Items = append(ct.Items, forge.Item{
			ID:          a.ID,
			Kind:        forge.Review,
			Actor:       forge.Actor{Login: a.Username, IsViewer: strings.EqualFold(a.Username, viewer), IsBot: a.Bot},
			ReviewState: "approved",
		})
	}
	slices.SortStableFunc(ct.Items, func(a, b forge.Item) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	return ct, viewer, complete, nil
}

// item is the comment or inline comment n is. Its id is the note's number
// under one class, so a comment keeps its id when a reply makes it a
// thread; it was edited only when GitLab names who edited it, since a note
// never edited answers its creation time as lastEditedAt.
func (n noteNode) item(viewer string) (forge.Item, error) {
	m := noteGID.FindStringSubmatch(n.ID)
	if m == nil {
		return forge.Item{}, fmt.Errorf("%w: a note's id", forge.ErrMalformed)
	}
	it := forge.Item{ID: "gid://gitlab/Note/" + m[1], Kind: forge.Comment, CreatedAt: n.CreatedAt}
	if n.Position != nil {
		it.Kind = forge.InlineComment
	}
	it.Actor = forge.Actor{
		Login: n.Author.Username, IsViewer: strings.EqualFold(n.Author.Username, viewer), IsBot: n.Author.Bot,
		Standing: "NONE",
	}
	if n.MaxAccessLevelOfAuthor != nil {
		it.Actor.Standing = forge.Unknown
		if s, ok := accessLevels[*n.MaxAccessLevelOfAuthor]; ok {
			it.Actor.Standing = s
		}
	}
	if n.LastEditedBy != nil {
		it.EditedAt = n.LastEditedAt
	}
	return it, nil
}
