package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// mergifyLogin is the login GraphQL gives the Mergify app's bot account.
	mergifyLogin = "mergify"
	// backportBranchPrefix opens the head branch of every backport the
	// Mergify app opens: mergify/bp/<base>/pr-<N>.
	backportBranchPrefix = "mergify/bp/"
	backportQualifiers   = "is:pr is:open author:app/mergify"
	// maxSearchQuery is the longest search query string GitHub accepts.
	maxSearchQuery = 256
	// MaxBackportRequests bounds the search requests one Backports call
	// makes, every page included.
	MaxBackportRequests = 5
	// BackportPageSize is the most pull requests one search request
	// returns, the first: of backportQuery.
	BackportPageSize = 100
)

var (
	// errBackportGroup reports a group Backports will not search.
	errBackportGroup = errors.New("a backport search group is empty, too long, or names a repository that is not owner/name")
	// errAssignee reports an assignee Backports will not search for.
	errAssignee = errors.New("the backport assignee is not an account's login")
)

// backportQuery reads ten assignees, the most GitHub allows a pull request.
const backportQuery = `query($q: String!, $after: String) {
  search(query: $q, type: ISSUE, first: 100, after: $after) {
    pageInfo { hasNextPage endCursor }
    nodes { __typename ... on PullRequest {
      id number url state headRefName baseRefName isCrossRepository viewerDidAuthor
      author { __typename login }
      assignees(first: 10) { nodes { login } }
      repository { id nameWithOwner }
    } }
  }
}`

// Backport is an open pull request the Mergify app opened to backport
// another pull request of the same repository.
type Backport struct {
	Ref            ThreadRef
	NodeID, RepoID string
	ViewerIsAuthor bool
	// Assigned is set when GitHub lists the account a Backports call
	// searched for among its assignees.
	Assigned bool
	// Of is the number of the pull request it backports.
	Of int
}

// BackportSearch is what one Backports call found.
type BackportSearch struct {
	// Backports are the hits recognized as backports, each once, in the
	// order they were read.
	Backports []Backport
	// Failed holds the repositories of every group a search request failed
	// or ran out of its own time for.
	Failed []string
	// Cut holds the repositories of every group ctx ended before it was
	// read in full, no request of its having failed.
	Cut []string
	// Unread holds the repositories of every group that had results left
	// when the request bound was reached.
	Unread []string
	// AssignedFailed, AssignedCut and AssignedUnread say of the search for
	// the backports assigned to the account what Failed, Cut and Unread say
	// of a group's.
	AssignedFailed, AssignedCut, AssignedUnread bool
}

// BackportGroups splits repos, each "owner/name", in order, into groups
// whose backport search query fits GitHub's limit.
func BackportGroups(repos []string) [][]string {
	var groups [][]string
	for _, r := range repos {
		if n := len(groups); n > 0 && len(backportSearchQuery(append(slices.Clone(groups[n-1]), r))) <= maxSearchQuery {
			groups[n-1] = append(groups[n-1], r)
			continue
		}
		groups = append(groups, []string{r})
	}
	return groups
}

func backportSearchQuery(group []string) string {
	return "repo:" + strings.Join(group, " repo:") + " " + backportQualifiers
}

func assignedSearchQuery(login string) string {
	return backportQualifiers + " assignee:" + login
}

// Backports searches for the Mergify app's open pull requests assigned to
// assignee in any repository, when assignee is not empty, and for those in
// each group of repositories, in the order given, and returns those
// recognized as backports, each marked when GitHub lists assignee among its
// assignees; a hit of the assignee's search that GitHub does not list so is
// left out. The query strings travel as variables. It makes at most
// MaxBackportRequests requests of BackportPageSize hits, reading the
// assignee's first page and then the first page of every group before any
// next page, each within requestTimeout. A search whose request fails or
// runs out of time is reported as failed and the others go on; once ctx is
// done, every search not yet read in full is reported as cut, and what was
// read is still returned. Backports fails only for a group BackportGroups
// would not make or an assignee that is not an account's login.
func (c *Client) Backports(ctx context.Context, groups [][]string, assignee string, requestTimeout time.Duration) (
	BackportSearch, error,
) {
	type search struct {
		query string
		group []string // nil for the assignee's search
	}
	var searches []search
	if assignee != "" {
		if !ValidOwner(assignee) {
			return BackportSearch{}, fmt.Errorf("searching for backports: %w", errAssignee)
		}
		searches = append(searches, search{query: assignedSearchQuery(assignee)})
	}
	for _, g := range groups {
		q := backportSearchQuery(g)
		if len(g) == 0 || len(q) > maxSearchQuery || slices.ContainsFunc(g, func(r string) bool { return !validRepo(r) }) {
			return BackportSearch{}, fmt.Errorf("searching for backports: %w", errBackportGroup)
		}
		searches = append(searches, search{query: q, group: g})
	}
	type page struct {
		search int
		after  string
	}
	queue := make([]page, len(searches))
	for i := range searches {
		queue[i] = page{search: i}
	}
	failed := make([]bool, len(searches))
	cut := make([]bool, len(searches))
	unread := make([]bool, len(searches))
	seen := map[string]bool{}
	var out BackportSearch
	requests := 0
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		switch {
		case failed[p.search], cut[p.search]:
			continue
		case ctx.Err() != nil:
			cut[p.search] = true
			continue
		case requests == MaxBackportRequests:
			unread[p.search] = true
			continue
		}
		requests++
		nodes, next, err := c.searchPageWithin(ctx, requestTimeout, searches[p.search].query, p.after)
		if err != nil {
			if ctx.Err() != nil {
				cut[p.search] = true
			} else {
				failed[p.search] = true
			}
			continue
		}
		for _, raw := range nodes {
			if b, ok := recognize(raw, searches[p.search].group, assignee); ok && !seen[b.NodeID] {
				seen[b.NodeID] = true
				out.Backports = append(out.Backports, b)
			}
		}
		if next != "" {
			queue = append(queue, page{search: p.search, after: next})
		}
	}
	for i, s := range searches {
		if s.group == nil {
			out.AssignedFailed, out.AssignedCut, out.AssignedUnread = failed[i], cut[i], unread[i]
			continue
		}
		switch {
		case failed[i]:
			out.Failed = append(out.Failed, s.group...)
		case cut[i]:
			out.Cut = append(out.Cut, s.group...)
		case unread[i]:
			out.Unread = append(out.Unread, s.group...)
		}
	}
	return out, nil
}

// searchPageWithin is searchPage bounded by timeout.
func (c *Client) searchPageWithin(ctx context.Context, timeout time.Duration, query, after string) (
	nodes []json.RawMessage, next string, err error,
) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return c.searchPage(ctx, query, after)
}

// searchPage reads one page of the search for query after the cursor
// after, and returns its nodes undecoded and the cursor of the next page,
// empty when there is none.
func (c *Client) searchPage(ctx context.Context, query, after string) (nodes []json.RawMessage, next string, err error) {
	vars := map[string]any{"q": query}
	if after != "" {
		vars["after"] = after
	}
	data, gqlErrs, err := c.graphQL(ctx, backportQuery, vars)
	if err != nil {
		return nil, "", err
	}
	if len(gqlErrs) > 0 {
		errs := make([]error, len(gqlErrs))
		for i, e := range gqlErrs {
			errs[i] = e.err()
		}
		return nil, "", errors.Join(errs...)
	}
	var out struct {
		Search *struct {
			PageInfo struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Nodes []json.RawMessage `json:"nodes"`
		} `json:"search"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.Search == nil {
		return nil, "", fmt.Errorf("%w: search", ErrMalformed)
	}
	if out.Search.PageInfo.HasNextPage {
		next = out.Search.PageInfo.EndCursor
		if next == "" {
			return nil, "", fmt.Errorf("%w: a next page with no cursor", ErrMalformed)
		}
	}
	return out.Search.Nodes, next, nil
}

type backportNode struct {
	Typename          string `json:"__typename"`
	ID                string `json:"id"`
	Number            int    `json:"number"`
	URL               string `json:"url"`
	State             string `json:"state"`
	HeadRefName       string `json:"headRefName"`
	BaseRefName       string `json:"baseRefName"`
	IsCrossRepository *bool  `json:"isCrossRepository"`
	ViewerDidAuthor   bool   `json:"viewerDidAuthor"`
	Author            *struct {
		Typename string `json:"__typename"`
		Login    string `json:"login"`
	} `json:"author"`
	Assignees struct {
		Nodes []loginNode `json:"nodes"`
	} `json:"assignees"`
	Repository struct {
		ID            string `json:"id"`
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

// loginNode is an account GitHub names by its login.
type loginNode struct {
	Login string `json:"login"`
}

// is reports whether n is login's account: GitHub matches logins without
// case. An empty login is nobody's.
func (n *loginNode) is(login string) bool {
	return n != nil && login != "" && strings.EqualFold(n.Login, login)
}

// recognize reports whether raw, a hit of the search of group, or of the
// search for assignee's when group is nil, is a backport, from typed fields
// only: an open pull request the Mergify app's bot opened from a branch of
// the same repository named mergify/bp/<its base>/pr-<N>, N not its own
// number, in one of group's repositories, or, for the assignee's search,
// with assignee among the assignees GitHub lists.
func recognize(raw json.RawMessage, group []string, assignee string) (Backport, bool) {
	var n backportNode
	if err := json.Unmarshal(raw, &n); err != nil {
		return Backport{}, false
	}
	assigned := slices.ContainsFunc(n.Assignees.Nodes, func(a loginNode) bool { return a.is(assignee) })
	switch {
	case n.Typename != "PullRequest", n.State != "OPEN", n.ID == "", n.Repository.ID == "",
		n.IsCrossRepository == nil || *n.IsCrossRepository,
		n.Author == nil || n.Author.Typename != "Bot" || n.Author.Login != mergifyLogin,
		!ValidRef(n.Repository.NameWithOwner, n.Number),
		group == nil && !assigned,
		group != nil && !slices.ContainsFunc(group, func(r string) bool { return strings.EqualFold(r, n.Repository.NameWithOwner) }):
		return Backport{}, false
	}
	u, err := url.Parse(n.URL)
	if err != nil || u.Host == "" {
		return Backport{}, false
	}
	of, ok := backportOf(n.HeadRefName, n.BaseRefName)
	if !ok || of == n.Number {
		return Backport{}, false
	}
	return Backport{
		Ref:            ThreadRef{Host: u.Host, Repo: n.Repository.NameWithOwner, Number: n.Number},
		NodeID:         n.ID,
		RepoID:         n.Repository.ID,
		ViewerIsAuthor: n.ViewerDidAuthor,
		Assigned:       assigned,
		Of:             of,
	}, true
}

// backportOf returns N from a head branch mergify/bp/<base>/pr-<N>, where N
// is a thread number written with no sign and no leading zero.
func backportOf(head, base string) (int, bool) {
	rest, ok := strings.CutPrefix(head, backportBranchPrefix)
	if !ok || base == "" {
		return 0, false
	}
	digits, ok := strings.CutPrefix(rest, base+"/pr-")
	if !ok || digits == "" || digits[0] == '0' || len(digits) > len(strconv.Itoa(math.MaxInt32)) {
		return 0, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n > math.MaxInt32 {
		return 0, false
	}
	return n, true
}

// validRepo reports whether repo is owner/name as GitHub could name it.
func validRepo(repo string) bool {
	return ValidRef(repo, 1)
}
