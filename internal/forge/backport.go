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

// errBackportGroup reports a group Backports will not search.
var errBackportGroup = errors.New("a backport search group is empty, too long, or names a repository that is not owner/name")

const backportQuery = `query($q: String!, $after: String) {
  search(query: $q, type: ISSUE, first: 100, after: $after) {
    pageInfo { hasNextPage endCursor }
    nodes { __typename ... on PullRequest {
      id number url state headRefName baseRefName isCrossRepository viewerDidAuthor
      author { __typename login }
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

// Backports searches each group of repositories, in the order given, for
// the Mergify app's open pull requests and returns those recognized as
// backports. The query string travels as a variable. It makes at most
// MaxBackportRequests requests of BackportPageSize hits, reading the first
// page of every group before any group's next page, each within
// requestTimeout. A group whose request fails or runs out of time is
// listed in Failed and the others go on; once ctx is done, every group not
// yet read in full is listed in Cut, and what was read is still returned.
// Backports fails only for a group BackportGroups would not make.
func (c *Client) Backports(ctx context.Context, groups [][]string, requestTimeout time.Duration) (BackportSearch, error) {
	queries := make([]string, len(groups))
	for i, g := range groups {
		queries[i] = backportSearchQuery(g)
		if len(g) == 0 || len(queries[i]) > maxSearchQuery || slices.ContainsFunc(g, func(r string) bool { return !validRepo(r) }) {
			return BackportSearch{}, fmt.Errorf("searching for backports: %w", errBackportGroup)
		}
	}
	type page struct {
		group int
		after string
	}
	queue := make([]page, len(groups))
	for i := range groups {
		queue[i] = page{group: i}
	}
	failed := make([]bool, len(groups))
	cut := make([]bool, len(groups))
	unread := make([]bool, len(groups))
	seen := map[string]bool{}
	var out BackportSearch
	requests := 0
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		switch {
		case failed[p.group], cut[p.group]:
			continue
		case ctx.Err() != nil:
			cut[p.group] = true
			continue
		case requests == MaxBackportRequests:
			unread[p.group] = true
			continue
		}
		requests++
		nodes, next, err := c.searchPageWithin(ctx, requestTimeout, queries[p.group], p.after)
		if err != nil {
			if ctx.Err() != nil {
				cut[p.group] = true
			} else {
				failed[p.group] = true
			}
			continue
		}
		for _, raw := range nodes {
			if b, ok := recognize(raw, groups[p.group]); ok && !seen[b.NodeID] {
				seen[b.NodeID] = true
				out.Backports = append(out.Backports, b)
			}
		}
		if next != "" {
			queue = append(queue, page{group: p.group, after: next})
		}
	}
	for i, g := range groups {
		switch {
		case failed[i]:
			out.Failed = append(out.Failed, g...)
		case cut[i]:
			out.Cut = append(out.Cut, g...)
		case unread[i]:
			out.Unread = append(out.Unread, g...)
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
	Repository struct {
		ID            string `json:"id"`
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

// recognize reports whether raw, a hit of the search of group, is a
// backport, from typed fields only: an open pull request the Mergify app's
// bot opened from a branch of the same repository, one of group, named
// mergify/bp/<its base>/pr-<N>, N not its own number.
func recognize(raw json.RawMessage, group []string) (Backport, bool) {
	var n backportNode
	if err := json.Unmarshal(raw, &n); err != nil {
		return Backport{}, false
	}
	switch {
	case n.Typename != "PullRequest", n.State != "OPEN", n.ID == "", n.Repository.ID == "",
		n.IsCrossRepository == nil || *n.IsCrossRepository,
		n.Author == nil || n.Author.Typename != "Bot" || n.Author.Login != mergifyLogin,
		!ValidRef(n.Repository.NameWithOwner, n.Number),
		!slices.ContainsFunc(group, func(r string) bool { return strings.EqualFold(r, n.Repository.NameWithOwner) }):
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
