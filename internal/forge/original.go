package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// errOriginal reports an original OriginalBy will not read.
var errOriginal = errors.New("an original read names a pull request GitHub could not name, " +
	"or a login that is not an account's")

const originalQuery = `query($owner: String!, $name: String!, $number: Int!, $login: String!) {
  repository(owner: $owner, name: $name) { issueOrPullRequest(number: $number) { __typename
    ... on PullRequest { id number url state viewerDidAuthor repository { id nameWithOwner }
      mergedBy { login }
      reviews(author: $login, states: [APPROVED], first: 1) { nodes { state author { login } } } }
    ... on Issue { id number url state viewerDidAuthor repository { id nameWithOwner } }
  } }
}`

// Original is what OriginalBy read of the pull request a backport
// backports.
type Original struct {
	// Detection holds GitHub's name for the thread, its node and repository
	// ids, its kind, its state and whether the viewer opened it; no other
	// field is set.
	Detection Detection
	// MergedByAccount is set when GitHub records the login asked about as
	// the account that merged it.
	MergedByAccount bool
	// ApprovedByAccount is set when GitHub lists an approving review the
	// login asked about submitted on it.
	ApprovedByAccount bool
}

// OriginalBy reads the thread ref names and whether login's account merged
// it or approved it, from typed fields only. The names and the login travel
// as variables, and the logins GitHub returns are only compared, without
// case, as GitHub compares them. A thread GitHub does not show is
// ErrNotFound; a reference GitHub could not name or a login that is not an
// account's is refused before anything is sent.
func (c *Client) OriginalBy(ctx context.Context, ref ThreadRef, login string) (Original, error) {
	owner, name, ok := splitRepo(ref.Repo)
	if !ok || !ValidRef(ref.Repo, ref.Number) || !ValidOwner(login) {
		return Original{}, fmt.Errorf("reading original %s: %w", ref, errOriginal)
	}
	vars := map[string]any{"owner": owner, "name": name, "number": ref.Number, "login": login}
	data, gqlErrs, err := c.graphQL(ctx, originalQuery, vars)
	if err != nil {
		return Original{}, fmt.Errorf("reading original %s: %w", ref, err)
	}
	if len(gqlErrs) > 0 {
		errs := make([]error, len(gqlErrs))
		for i, e := range gqlErrs {
			errs[i] = e.err()
		}
		return Original{}, fmt.Errorf("reading original %s: %w", ref, errors.Join(errs...))
	}
	var out struct {
		Repository *struct {
			IssueOrPullRequest json.RawMessage `json:"issueOrPullRequest"`
		} `json:"repository"`
	}
	if json.Unmarshal(data, &out) != nil {
		return Original{}, fmt.Errorf("reading original %s: %w: undecodable response", ref, ErrMalformed)
	}
	if out.Repository == nil {
		return Original{}, fmt.Errorf("reading original %s: repository %w", ref, ErrNotFound)
	}
	raw := out.Repository.IssueOrPullRequest
	d, err := decodeThread(raw)
	if err != nil {
		return Original{}, fmt.Errorf("reading original %s: %w", ref, err)
	}
	var n struct {
		MergedBy *loginNode `json:"mergedBy"`
		Reviews  struct {
			Nodes []approvalNode `json:"nodes"`
		} `json:"reviews"`
	}
	if json.Unmarshal(raw, &n) != nil {
		return Original{}, fmt.Errorf("reading original %s: %w: undecodable original", ref, ErrMalformed)
	}
	pr := d.Kind == PullRequest
	return Original{
		Detection: Detection{
			Ref: d.Ref, NodeID: d.NodeID, RepoID: d.RepoID, Kind: d.Kind, State: d.State, ViewerIsAuthor: d.ViewerIsAuthor,
		},
		MergedByAccount: pr && n.MergedBy.is(login),
		ApprovedByAccount: pr && slices.ContainsFunc(n.Reviews.Nodes, func(r approvalNode) bool {
			return r.State == "APPROVED" && r.Author.is(login)
		}),
	}, nil
}

// approvalNode is one review of an original: its state and its author.
type approvalNode struct {
	State  string     `json:"state"`
	Author *loginNode `json:"author"`
}
