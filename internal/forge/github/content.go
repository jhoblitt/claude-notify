package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

const actorFields = `{ __typename login }`

const commentFields = `{ totalCount nodes { id createdAt lastEditedAt authorAssociation author ` + actorFields + ` } }`

// issueEventFields selects the timeline events a pull request and an issue
// share; pullRequestEventFields adds those only a pull request has.
const issueEventFields = `
        __typename
        ... on LabeledEvent { actor ` + actorFields + ` label { name } }
        ... on UnlabeledEvent { actor ` + actorFields + ` label { name } }
        ... on ClosedEvent { actor ` + actorFields + ` }
        ... on ReopenedEvent { actor ` + actorFields + ` }`

const pullRequestEventFields = issueEventFields + `
        ... on MergedEvent { actor ` + actorFields + ` }
        ... on ReadyForReviewEvent { actor ` + actorFields + ` }
        ... on ConvertToDraftEvent { actor ` + actorFields + ` }
        ... on HeadRefForcePushedEvent { actor ` + actorFields + ` afterCommit { oid } }
        ... on PullRequestCommit { commit { oid } }`

// The timeline connections are aliased because a pull request's and an
// issue's are different types taking different item-type enums.
const contentQuery = `query($id: ID!, $n: Int!) {
  viewer { login }
  node(id: $id) {
    __typename
    ... on PullRequest {
      comments(last: $n) ` + commentFields + `
      reviews(last: $n) { totalCount nodes {
        id createdAt submittedAt lastEditedAt state authorAssociation authorCanPushToRepository
        author ` + actorFields + `
        comments { totalCount }
      } }
      pullRequestTimeline: timelineItems(last: $n, itemTypes: [LABELED_EVENT, UNLABELED_EVENT, CLOSED_EVENT,
          REOPENED_EVENT, MERGED_EVENT, READY_FOR_REVIEW_EVENT, CONVERT_TO_DRAFT_EVENT,
          HEAD_REF_FORCE_PUSHED_EVENT, PULL_REQUEST_COMMIT]) { nodes {` + pullRequestEventFields + `
      } }
    }
    ... on Issue {
      comments(last: $n) ` + commentFields + `
      issueTimeline: timelineItems(last: $n, itemTypes: [LABELED_EVENT, UNLABELED_EVENT, CLOSED_EVENT,
          REOPENED_EVENT]) { nodes {` + issueEventFields + `
      } }
    }
  }
}`

// Associations is GitHub's closed vocabulary of author associations: an
// item's Actor.Standing is one of them, or forge.Unknown outside it. It is
// shared; never modify it.
var Associations = []string{
	"OWNER", "MEMBER", "COLLABORATOR", "CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER", "MANNEQUIN", "NONE",
}

// The closed vocabularies of the content read; a value outside one becomes
// forge.Unknown.
var (
	reviewStates = []string{"PENDING", "COMMENTED", "APPROVED", "CHANGES_REQUESTED", "DISMISSED"}
	eventKinds   = map[string]forge.EventKind{
		"LabeledEvent":            forge.Labeled,
		"UnlabeledEvent":          forge.Unlabeled,
		"ClosedEvent":             forge.Closed,
		"ReopenedEvent":           forge.Reopened,
		"MergedEvent":             forge.Merged,
		"ReadyForReviewEvent":     forge.ReadyForReview,
		"ConvertToDraftEvent":     forge.ConvertedToDraft,
		"HeadRefForcePushedEvent": forge.ForcePushed,
		"PullRequestCommit":       forge.Committed,
	}
)

// Content reads the recent activity on the thread d names: the last window
// comments and reviews and the last window timeline events from one GraphQL
// query, and for a pull request the window most recently updated inline
// review comments from the REST list, with each kind's total. Overflow is
// set when a kind's total exceeds what was returned of it. window is at
// most forge.MaxWindow. An advisory's content is its comments, served from
// what Detect read of it (advisoryContent).
func (c *Client) Content(ctx context.Context, d forge.Detection, window int) (forge.Content, error) {
	if window < 1 || window > forge.MaxWindow {
		return forge.Content{}, fmt.Errorf("reading content of %s: window %d is not in 1..%d", d.Ref, window, forge.MaxWindow)
	}
	if d.Kind == forge.Advisory {
		return c.advisoryContent(d, window)
	}
	if d.Kind != forge.Change && d.Kind != forge.Issue {
		return forge.Content{}, fmt.Errorf("reading content of %s: unknown thread kind", d.Ref)
	}
	owner, name, ok := splitRepo(d.Ref.Repo)
	if !ok {
		return forge.Content{}, fmt.Errorf("reading content of %s: repository is not owner/name", d.Ref)
	}
	out, viewer, err := c.contentGraphQL(ctx, d, window)
	if err != nil {
		return forge.Content{}, fmt.Errorf("reading content of %s: %w", d.Ref, err)
	}
	if d.Kind == forge.Change {
		pull := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/pulls/" + strconv.Itoa(d.Ref.Number)
		inline, total, err := c.inlineComments(ctx, pull, window, viewer)
		if err != nil {
			return forge.Content{}, fmt.Errorf("reading inline comments of %s: %w", d.Ref, err)
		}
		out.Items = append(out.Items, inline...)
		out.Totals[forge.InlineComment] = total
	}
	slices.SortStableFunc(out.Items, func(a, b forge.Item) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	returned := make(map[forge.ItemKind]int, len(out.Totals))
	for i := range out.Items {
		returned[out.Items[i].Kind]++
	}
	for kind, total := range out.Totals {
		if total > returned[kind] {
			out.Overflow = true
		}
	}
	return out, nil
}

type actorNode struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
}

type commentNode struct {
	ID                string     `json:"id"`
	CreatedAt         time.Time  `json:"createdAt"`
	LastEditedAt      *time.Time `json:"lastEditedAt"`
	AuthorAssociation string     `json:"authorAssociation"`
	Author            *actorNode `json:"author"`
}

type reviewNode struct {
	commentNode

	SubmittedAt               *time.Time `json:"submittedAt"`
	State                     string     `json:"state"`
	AuthorCanPushToRepository bool       `json:"authorCanPushToRepository"`
	Comments                  struct {
		TotalCount int `json:"totalCount"`
	} `json:"comments"`
}

type timelineNode struct {
	Typename string     `json:"__typename"`
	Actor    *actorNode `json:"actor"`
	Label    *struct {
		Name string `json:"name"`
	} `json:"label"`
	AfterCommit *struct {
		OID string `json:"oid"`
	} `json:"afterCommit"`
	Commit *struct {
		OID string `json:"oid"`
	} `json:"commit"`
}

type timelineConnection struct {
	Nodes []timelineNode `json:"nodes"`
}

type contentNode struct {
	Typename string `json:"__typename"`
	Comments struct {
		TotalCount int           `json:"totalCount"`
		Nodes      []commentNode `json:"nodes"`
	} `json:"comments"`
	Reviews struct {
		TotalCount int          `json:"totalCount"`
		Nodes      []reviewNode `json:"nodes"`
	} `json:"reviews"`
	PullRequestTimeline *timelineConnection `json:"pullRequestTimeline"`
	IssueTimeline       *timelineConnection `json:"issueTimeline"`
}

// contentGraphQL reads comments, reviews and timeline events, and returns
// them with the viewer's login.
func (c *Client) contentGraphQL(ctx context.Context, d forge.Detection, window int) (forge.Content, string, error) {
	data, gqlErrs, err := c.graphQL(ctx, contentQuery, map[string]any{"id": d.NodeID, "n": window})
	if err != nil {
		return forge.Content{}, "", err
	}
	if len(gqlErrs) > 0 {
		errs := make([]error, len(gqlErrs))
		for i, e := range gqlErrs {
			errs[i] = e.err()
		}
		return forge.Content{}, "", errors.Join(errs...)
	}
	var resp struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
		Node *contentNode `json:"node"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return forge.Content{}, "", fmt.Errorf("%w: undecodable content", forge.ErrMalformed)
	}
	if resp.Node == nil {
		return forge.Content{}, "", forge.ErrNotFound
	}
	if resp.Viewer.Login == "" {
		return forge.Content{}, "", fmt.Errorf("%w: no viewer", forge.ErrMalformed)
	}
	n, viewer := resp.Node, resp.Viewer.Login

	var out forge.Content
	var timeline *timelineConnection
	switch {
	case d.Kind == forge.Change && n.Typename == "PullRequest":
		timeline = n.PullRequestTimeline
		out.Totals = map[forge.ItemKind]int{forge.Comment: n.Comments.TotalCount, forge.Review: n.Reviews.TotalCount}
	case d.Kind == forge.Issue && n.Typename == "Issue":
		timeline = n.IssueTimeline
		out.Totals = map[forge.ItemKind]int{forge.Comment: n.Comments.TotalCount}
	default:
		return forge.Content{}, "", fmt.Errorf("%w: node is not the kind of thread detected", forge.ErrMalformed)
	}

	for _, cn := range n.Comments.Nodes {
		it, err := cn.item(forge.Comment, viewer)
		if err != nil {
			return forge.Content{}, "", err
		}
		out.Items = append(out.Items, it)
	}
	for _, rn := range n.Reviews.Nodes {
		it, err := rn.item(forge.Review, viewer)
		if err != nil {
			return forge.Content{}, "", err
		}
		if rn.SubmittedAt != nil {
			it.CreatedAt = *rn.SubmittedAt
		}
		it.ReviewState, it.InlineCount = known(rn.State, reviewStates), rn.Comments.TotalCount
		it.Actor.CanPush, it.Actor.CanPushKnown = rn.AuthorCanPushToRepository, true
		out.Items = append(out.Items, it)
	}
	if timeline != nil {
		for _, tn := range timeline.Nodes {
			e, err := tn.event(viewer)
			if err != nil {
				return forge.Content{}, "", err
			}
			out.Events = append(out.Events, e)
		}
	}
	return out, viewer, nil
}

func (cn commentNode) item(kind forge.ItemKind, viewer string) (forge.Item, error) {
	if cn.ID == "" {
		return forge.Item{}, fmt.Errorf("%w: item without an id", forge.ErrMalformed)
	}
	it := forge.Item{ID: cn.ID, Kind: kind, Actor: cn.Author.actor(viewer), CreatedAt: cn.CreatedAt}
	it.Actor.Standing = known(cn.AuthorAssociation, Associations)
	if cn.LastEditedAt != nil {
		it.EditedAt = *cn.LastEditedAt
	}
	return it, nil
}

// actor returns the zero Actor for a nil node: GitHub reports a deleted
// account's author as null.
func (a *actorNode) actor(viewer string) forge.Actor {
	if a == nil {
		return forge.Actor{}
	}
	return forge.Actor{Login: a.Login, IsViewer: strings.EqualFold(a.Login, viewer), IsBot: a.Typename == "Bot"}
}

// event converts one timeline entry. A commit names no actor: its author
// and committer are not who pushed it. An entry of a type the client does
// not know is the zero Event.
func (tn timelineNode) event(viewer string) (forge.Event, error) {
	kind, ok := eventKinds[tn.Typename]
	if !ok {
		return forge.Event{}, nil
	}
	e := forge.Event{Kind: kind, Actor: tn.Actor.actor(viewer)}
	switch kind {
	case forge.Labeled, forge.Unlabeled:
		if tn.Label == nil {
			return forge.Event{}, fmt.Errorf("%w: label event without a label", forge.ErrMalformed)
		}
		e.Name = tn.Label.Name
	case forge.ForcePushed:
		if tn.AfterCommit != nil {
			e.After = tn.AfterCommit.OID
		}
	case forge.Committed:
		if tn.Commit == nil {
			return forge.Event{}, fmt.Errorf("%w: commit item without a commit", forge.ErrMalformed)
		}
		e.Name = tn.Commit.OID
	}
	return e, nil
}

type restUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type restReviewComment struct {
	ID                int64     `json:"id"`
	User              *restUser `json:"user"`
	AuthorAssociation string    `json:"author_association"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// inlineComments reads the window most recently updated inline review
// comments of the pull request at the REST path pull, and the pull
// request's total of them. A comment whose update time differs from its
// creation time was edited.
func (c *Client) inlineComments(ctx context.Context, pull string, window int, viewer string) ([]forge.Item, int, error) {
	var comments []restReviewComment
	query := url.Values{
		"sort":      {"updated"},
		"direction": {"desc"},
		"per_page":  {strconv.Itoa(window)},
	}
	// The total is read first, so a comment posted between the two
	// requests cannot make it exceed what the list returns.
	var pr struct {
		ReviewComments *int `json:"review_comments"`
	}
	if err := c.getREST(ctx, pull, nil, &pr); err != nil {
		return nil, 0, err
	}
	if pr.ReviewComments == nil {
		return nil, 0, fmt.Errorf("%w: pull request without a review comment total", forge.ErrMalformed)
	}
	if err := c.getREST(ctx, pull+"/comments", query, &comments); err != nil {
		return nil, 0, err
	}
	items := make([]forge.Item, 0, len(comments))
	for _, rc := range comments {
		it := forge.Item{ID: strconv.FormatInt(rc.ID, 10), Kind: forge.InlineComment, CreatedAt: rc.CreatedAt}
		if rc.User != nil {
			it.Actor = forge.Actor{
				Login:    rc.User.Login,
				IsViewer: strings.EqualFold(rc.User.Login, viewer),
				IsBot:    rc.User.Type == "Bot",
			}
		}
		it.Actor.Standing = known(rc.AuthorAssociation, Associations)
		if !rc.UpdatedAt.Equal(rc.CreatedAt) {
			it.EditedAt = rc.UpdatedAt
		}
		items = append(items, it)
	}
	return items, *pr.ReviewComments, nil
}
