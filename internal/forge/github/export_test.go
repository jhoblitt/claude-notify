package github

import (
	"context"
	"net/http"
)

// Query sends document as a GraphQL query and discards the result.
func (c *Client) Query(ctx context.Context, document string) error {
	_, _, err := c.graphQL(ctx, document, nil)
	return err
}

// The types the client decodes an advisory and its comments into.
var (
	AdvisoryDecode        = advisory{}
	AdvisoryCommentDecode = advisoryComment{}
)

// Do sends req through the client's HTTP stack.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	return c.http.Do(req)
}
