package gitlab

import (
	"context"
	"net/http"
	"net/url"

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

// APIRoot returns the API root of c, a client this package made.
func APIRoot(c forge.Client) string {
	if client, ok := c.(*Client); ok {
		return client.api
	}
	return ""
}
