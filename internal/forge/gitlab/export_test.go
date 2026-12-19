package gitlab

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Do sends req through the client's HTTP stack.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	return c.http.Do(req)
}

// Get sends a REST GET of path, as the read methods do.
func (c *Client) Get(ctx context.Context, path string, v any) (http.Header, error) {
	return c.get(ctx, path, nil, v)
}

// GetPage sends a REST GET of path with query, as a paged read does.
func (c *Client) GetPage(ctx context.Context, path string, query url.Values, v any) (http.Header, error) {
	return c.get(ctx, path, query, v)
}

// Query sends document as a GraphQL query, as the read methods do.
func (c *Client) Query(ctx context.Context, document string, data any) error {
	return c.query(ctx, document, nil, data)
}

// QueryVars sends document as a GraphQL query with variables.
func (c *Client) QueryVars(ctx context.Context, document string, variables map[string]any, data any) error {
	return c.query(ctx, document, variables, data)
}

// Decode decodes raw into v as every read does.
func Decode(raw []byte, v any) error { return decode(raw, v) }

// ErrUnwalkable is decode's error for a type it cannot check.
var ErrUnwalkable = errUnwalkable

// SetClock makes now the clock c counts backfills on.
func SetClock(c *Client, now func() time.Time) { c.now = now }

// SetMemoryCap makes c remember at most n threads.
func SetMemoryCap(c *Client, n int) { c.memory.cap = n }

// The batch sizes and the query documents, for the live specs to score.
const (
	PerAlias           = perAlias
	SnapshotAliases    = snapshotAliases
	ChecksAliases      = checksAliases
	ResolveQuery       = resolveQuery
	ContentQuery       = contentQuery
	LabelsPageQuery    = labelsPageQuery
	ApproversPageQuery = approversPageQuery
	MemberQuery        = memberQuery
	MemberPageQuery    = memberPageQuery
)

var ChecksQuery = checksQuery

// SnapshotQuery is the merge request detection query of n aliases.
func SnapshotQuery(n int) string { return snapshotQuery(&spaceMergeRequests, n) }

// The issue reads' batch size and documents.
const (
	IssueSnapshotAliases = issueSnapshotAliases
	IssueResolveQuery    = issueResolveQuery
	IssueContentQuery    = issueContentQuery
	IssueLabelsPageQuery = issueLabelsPageQuery
)

// IssueSnapshotQuery is the issue detection query of n aliases.
func IssueSnapshotQuery(n int) string { return snapshotQuery(&spaceIssues, n) }

// ParseNodeID is parseNodeID, naming the space.
func ParseNodeID(id string) (project int64, space string, iid int, ok bool) {
	project, sp, iid, ok := parseNodeID(id)
	if !ok {
		return 0, "", 0, false
	}
	return project, sp.name, iid, true
}

// NodeID is nodeID of the space named space.
func NodeID(space string, project int64, iid int) string {
	for _, sp := range []*numberSpace{&spaceMergeRequests, &spaceIssues} {
		if sp.name == space {
			return nodeID(sp, project, iid)
		}
	}
	return ""
}

// APIRoot returns the API root of c, a client this package made.
func APIRoot(c forge.Client) string {
	if client, ok := c.(*Client); ok {
		return client.api
	}
	return ""
}
