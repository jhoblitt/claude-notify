package forge

import (
	"slices"
	"strings"
)

const (
	backportQualifiers = "is:pr is:open author:app/mergify"
	// MaxSearchQuery is the longest search query string GitHub accepts.
	MaxSearchQuery = 256
	// MaxBackportRequests bounds the search requests one Derived call of
	// the GitHub client makes, every page included.
	MaxBackportRequests = 5
	// BackportPageSize is the most pull requests one search request of the
	// GitHub client returns, the first: of its backport query.
	BackportPageSize = 100
)

// BackportGroups splits repos, each "owner/name", in order, into groups
// whose backport search query fits GitHub's limit.
func BackportGroups(repos []string) [][]string {
	var groups [][]string
	for _, r := range repos {
		if n := len(groups); n > 0 && len(BackportSearchQuery(append(slices.Clone(groups[n-1]), r))) <= MaxSearchQuery {
			groups[n-1] = append(groups[n-1], r)
			continue
		}
		groups = append(groups, []string{r})
	}
	return groups
}

// BackportSearchQuery is the search query for the Mergify app's open pull
// requests in group's repositories.
func BackportSearchQuery(group []string) string {
	return "repo:" + strings.Join(group, " repo:") + " " + backportQualifiers
}

// AssignedSearchQuery is the search query for the Mergify app's open pull
// requests assigned to login.
func AssignedSearchQuery(login string) string {
	return backportQualifiers + " assignee:" + login
}
