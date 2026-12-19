package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// issueSnapshotFragment selects what an issue's detection is made of, and
// nothing an issue has that a merge request lacks.
const issueSnapshotFragment = `fragment issueSnapshot on Issue {
  iid state updatedAt userNotesCount
  author { username }
  labels(first: 100) { pageInfo { hasNextPage endCursor } nodes { title } }
}
`

// issueResolveQuery reads one issue by its project's path and number
// through the connection a snapshot reads, so that a bind accepts only an
// issue a sweep can read.
const issueResolveQuery = `query($path: ID!, $iid: String!) {
  currentUser { username }
  project(fullPath: $path) { id fullPath issues(iids: [$iid]) { nodes { ...issueSnapshot } } }
}
` + issueSnapshotFragment

// issueLabelsPageQuery reads one further page of an issue's labels.
const issueLabelsPageQuery = `query($p: [ID!]!, $i: [String!]!, $after: String!) {
  projects(ids: $p) { nodes { issues(iids: $i) { nodes {
    iid
    labels(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { title } }
  } } } }
}`

// issueContentQuery reads one issue's newest comments, its system notes
// left out by the filter. No note's body is ever asked for.
const issueContentQuery = `query($p: [ID!]!, $i: [String!]!, $n: Int!) {
  currentUser { username }
  projects(ids: $p) { nodes { issues(iids: $i) { nodes {
    iid
    notes(filter: ONLY_COMMENTS, last: $n) { pageInfo { hasPreviousPage } nodes {
      id createdAt lastEditedAt lastEditedBy { username } system
      author { username bot } maxAccessLevelOfAuthor position { positionType }
    } }
  } } } }
}`

// issueStates are the issue states the declaration names; GitLab's locked
// is not one of them.
var issueStates = []string{"opened", "closed"}

type issueNode struct {
	IID            string           `json:"iid"`
	State          string           `json:"state"`
	UpdatedAt      time.Time        `json:"updatedAt"`
	UserNotesCount int              `json:"userNotesCount"`
	Author         *authorNode      `json:"author"`
	Labels         *labelConnection `json:"labels"`
}

// issueResolveAnswer is a resolve's answer; its project has an alias's
// shape.
type issueResolveAnswer struct {
	CurrentUser *currentUser       `json:"currentUser"`
	Project     *issueAliasProject `json:"project"`
}

// resolveIssue reads the detection of the issue t names, by its project's
// path and number. A number the issues connection does not answer, which
// is also what an issue the account cannot see answers, is not found.
func (c *Client) resolveIssue(ctx context.Context, t forge.ThreadRef) (forge.Detection, error) {
	if !forge.ValidPath(t.Repo) || t.Number < 1 {
		return forge.Detection{}, fmt.Errorf("resolving an issue: %w", forge.ErrNotFound)
	}
	var out issueResolveAnswer
	vars := map[string]any{"path": t.Repo, "iid": strconv.Itoa(t.Number)}
	if err := c.queryStrict(ctx, issueResolveQuery, vars, &out); err != nil {
		return forge.Detection{}, fmt.Errorf("resolving an issue: %w", err)
	}
	login, err := viewerLogin(out.CurrentUser)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving an issue: %w", err)
	}
	if out.Project == nil || len(out.Project.Issues.Nodes) == 0 {
		return forge.Detection{}, fmt.Errorf("resolving an issue: %w", forge.ErrNotFound)
	}
	if len(out.Project.Issues.Nodes) > 1 {
		return forge.Detection{}, fmt.Errorf("resolving an issue: %w: more than the one issue asked", forge.ErrMalformed)
	}
	project, ok := projectOfGID(out.Project.ID)
	if !ok {
		return forge.Detection{}, fmt.Errorf("resolving an issue: %w: a project id", forge.ErrMalformed)
	}
	var r read
	d, err := c.issueDetection(ctx, &r, project, t.Number, out.Project.FullPath, out.Project.Issues.Nodes[0], login)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving an issue: %w", err)
	}
	return d, nil
}

// issueDetection decodes the snapshot of issue iid of project and reads
// the further pages of its labels, up to maxPages. A page that fails or is
// malformed fails the detection, which then has no fingerprint. An issue
// has no head, draft, pipeline or approvals, so those stay zero.
func (c *Client) issueDetection(ctx context.Context, r *read, project int64, iid int, path string, raw json.RawMessage,
	login string,
) (forge.Detection, error) {
	var n issueNode
	if err := decode(raw, &n); err != nil {
		return forge.Detection{}, fmt.Errorf("decoding an issue: %w", err)
	}
	if n.IID != strconv.Itoa(iid) {
		return forge.Detection{}, fmt.Errorf("%w: an issue other than the one asked", forge.ErrMalformed)
	}
	labels, truncated, err := c.labels(ctx, r, &spaceIssues, project, n.IID, n.Labels)
	if err != nil {
		return forge.Detection{}, pageFailed(err)
	}
	return forge.Detection{
		Ref:             forge.ThreadRef{Host: c.host, Repo: path, Space: spaceIssues.name, Number: iid},
		NodeID:          nodeID(&spaceIssues, project, iid),
		RepoID:          projectGID(project),
		Kind:            forge.Issue,
		State:           known(n.State, issueStates),
		UpdatedAt:       n.UpdatedAt,
		ViewerIsAuthor:  n.Author != nil && strings.EqualFold(n.Author.Username, login),
		Labels:          labels,
		LabelsTruncated: truncated,
		Fingerprint:     fingerprint(n.UserNotesCount, nil, labels, n.State, false, ""),
	}, nil
}
