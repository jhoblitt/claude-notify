// Package github reads pull requests, issues and repository security
// advisories from GitHub. Its client issues only GraphQL queries and REST
// GETs; it never writes.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// maxResponseBytes bounds how much of a response body is read.
const maxResponseBytes = 16 << 20

// ErrRefused reports a request the client will not send because it could
// write: a GraphQL mutation, or a REST method other than GET.
var ErrRefused = forge.Mark(errors.New("refused: the github client only reads"), forge.ErrRefused)

// Client reads from one GitHub host.
type Client struct {
	http       *http.Client
	baseURL    string
	graphQLURL string
	token      forge.TokenSource

	now   func() time.Time
	floor int

	// mu guards the advisories the last Detect asked about, by node id: the
	// memory of each one's last whole read; when its last read ended, kept
	// or failed, counted in reads, the advisory reads ended so far; and the
	// error of each one whose last ended read failed. It also guards the
	// REST budget the advisory answers last reported, the time advisory
	// reads are held until after a rate limit, and how many rate-limited
	// answers came in a row.
	mu         sync.Mutex
	advisories map[string]*advisoryRead
	ended      map[string]uint64
	failed     map[string]error
	reads      uint64
	rest       forge.Budget
	heldUntil  time.Time
	limited    int
}

// Option configures a Client.
type Option func(*Client)

// WithClock makes the client tell the time by now instead of time.Now.
func WithClock(now func() time.Time) Option { return func(c *Client) { c.now = now } }

// WithBudgetFloor gives the client the REST budget below which it defers
// its advisory reads; 0, the default, is none.
func WithBudgetFloor(n int) Option { return func(c *Client) { c.floor = n } }

// NewClient returns a client for the API rooted at baseURL, such as
// https://api.github.com, configured by opts. Every request it sends,
// including those of redirects, passes a guard that admits only GET and
// GraphQL queries.
func NewClient(httpClient *http.Client, baseURL string, token forge.TokenSource, opts ...Option) *Client {
	var hc http.Client
	if httpClient != nil {
		hc = *httpClient
	}
	next := hc.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	baseURL = strings.TrimSuffix(baseURL, "/")
	graphQLURL := baseURL + "/graphql"
	hc.Transport = readOnlyTransport{graphQLURL: graphQLURL, next: next}
	c := &Client{http: &hc, baseURL: baseURL, graphQLURL: graphQLURL, token: token, now: time.Now}
	for _, o := range opts {
		o(c)
	}
	return c
}

type graphQLRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitzero"`
}

type graphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

// UnclassifiedError is the QueryError type of an error whose GitHub type
// is not one the client knows.
const UnclassifiedError = "unclassified"

// knownErrorTypes are the GraphQL error types a QueryError names as given.
var knownErrorTypes = []string{
	"NOT_FOUND", "FORBIDDEN", "RATE_LIMITED", "INTERNAL", "UNPROCESSABLE", "MAX_NODE_LIMIT_EXCEEDED",
}

// QueryError is an error GitHub reported for part of a GraphQL query. Its
// text names only the error type, so GitHub's free text never reaches a
// log line or a digest by accident; Message returns that text for a
// caller that means to log it.
type QueryError struct {
	Type    string // one of the known types, or UnclassifiedError
	message string
}

func (e *QueryError) Error() string { return "graphql error " + e.Type }

// Message returns the message GitHub wrote, verbatim and untrusted.
func (e *QueryError) Message() string { return e.message }

// GraphQLType returns Type, for forge.Classify.
func (e *QueryError) GraphQLType() string { return e.Type }

// Unwrap lets a NOT_FOUND error match forge.ErrNotFound.
func (e *QueryError) Unwrap() error {
	if e.Type == "NOT_FOUND" {
		return forge.ErrNotFound
	}
	return nil
}

func (e graphQLError) err() error {
	t := e.Type
	if !slices.Contains(knownErrorTypes, t) {
		t = UnclassifiedError
	}
	return &QueryError{Type: t, message: e.Message}
}

// alias returns the top-level field the error is attributed to, or "".
func (e graphQLError) alias() string {
	if len(e.Path) == 0 {
		return ""
	}
	if s, ok := e.Path[0].(string); ok {
		return s
	}
	return ""
}

// graphQL sends one query and returns its data and errors undecoded, so
// the caller can attribute each error to the part of the query it hit.
func (c *Client) graphQL(ctx context.Context, document string, variables map[string]any) (json.RawMessage, []graphQLError, error) {
	tok, err := c.token.Token(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("getting token: %w", err)
	}
	body, err := json.Marshal(graphQLRequest{Query: document, Variables: variables})
	if err != nil {
		return nil, nil, fmt.Errorf("encoding query: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.graphQLURL, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("building query: %w", err)
	}
	req.Header.Set("Authorization", "bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("querying github: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, nil, fmt.Errorf("reading github response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, &statusError{what: "querying github", code: resp.StatusCode}
	}
	var out struct {
		Data   json.RawMessage `json:"data"`
		Errors []graphQLError  `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		// The decoder's text can quote the body.
		return nil, nil, fmt.Errorf("decoding github response: %w", forge.ErrMalformed)
	}
	return out.Data, out.Errors, nil
}

// getREST sends a GET for path, which must be escaped, with query, and
// decodes the JSON response into v.
func (c *Client) getREST(ctx context.Context, path string, query url.Values, v any) error {
	_, err := c.getRESTHeader(ctx, path, query, v)
	return err
}

// restRequest builds a GET for path, which must be escaped, with query.
func (c *Client) restRequest(ctx context.Context, path string, query url.Values) (*http.Request, error) {
	tok, err := c.token.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting token: %w", err)
	}
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Authorization", "bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	return req, nil
}

// restAnswer is what a conditional GET's answer was: its status, the ETag
// of a 200, and its header, set on every answer that came back, error or
// not.
type restAnswer struct {
	Status int
	ETag   string
	Header http.Header
}

// maxETag bounds the ETag a 200 gives that the client keeps to send back.
const maxETag = 1024

// getRESTConditional is getREST sent with If-None-Match: etag when etag is
// set. A 304 decodes nothing, and is malformed when etag is empty; a body
// longer than maxResponseBytes is malformed and is not decoded. An ETag that
// is not printable ASCII or is longer than maxETag is not returned, so the
// next GET of path is sent without a condition.
func (c *Client) getRESTConditional(ctx context.Context, path string, query url.Values, etag string, v any) (restAnswer, error) {
	req, err := c.restRequest(ctx, path, query)
	if err != nil {
		return restAnswer{}, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return restAnswer{}, fmt.Errorf("requesting %s: %w", path, err)
	}
	ans := restAnswer{Status: resp.StatusCode, Header: resp.Header}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return ans, fmt.Errorf("reading %s: %w", path, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		if etag == "" {
			return ans, fmt.Errorf("requesting %s: %w: not modified, though sent with no condition", path, forge.ErrMalformed)
		}
		return ans, nil
	case http.StatusNotFound:
		return ans, fmt.Errorf("requesting %s: %w", path, forge.ErrNotFound)
	default:
		return ans, &statusError{what: "requesting " + path, code: resp.StatusCode}
	}
	if len(raw) > maxResponseBytes {
		return ans, fmt.Errorf("reading %s: %w: response over the size limit", path, forge.ErrMalformed)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return ans, fmt.Errorf("decoding %s: %w: undecodable response", path, forge.ErrMalformed)
	}
	if tag := resp.Header.Get("ETag"); len(tag) <= maxETag && printableASCII(tag) {
		ans.ETag = tag
	}
	return ans, nil
}

// printableASCII reports whether s holds only printable ASCII, spaces
// included.
func printableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// getRESTHeader is getREST, also returning the response's header.
func (c *Client) getRESTHeader(ctx context.Context, path string, query url.Values, v any) (http.Header, error) {
	req, err := c.restRequest(ctx, path, query)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("requesting %s: %w", path, err)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, fmt.Errorf("requesting %s: %w", path, forge.ErrNotFound)
	default:
		return nil, &statusError{what: "requesting " + path, code: resp.StatusCode}
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, fmt.Errorf("decoding %s: %w: undecodable response", path, forge.ErrMalformed)
	}
	return resp.Header, nil
}

// statusError is a response the client did not want, named by what was
// asked and the status's code and Go's text for it, never by the reason
// phrase the server sent. Unlike GitLab's, a 404 does not match
// forge.ErrNotFound: only a REST GET's 404 does, and getRESTHeader says so.
type statusError struct {
	what string
	code int
}

func (e *statusError) Error() string {
	return e.what + ": status " + strconv.Itoa(e.code) + " " + http.StatusText(e.code)
}

// HTTPStatus returns the status's code, for forge.Classify.
func (e *statusError) HTTPStatus() int { return e.code }

// Member answers forge.ErrNotFound without a request: GitHub reports every
// actor's standing, so its declaration has no member lookup.
func (*Client) Member(context.Context, string, string) (forge.Membership, error) {
	return forge.Membership{}, forge.ErrNotFound
}

// splitRepo splits an "owner/name" repository.
func splitRepo(repo string) (owner, name string, ok bool) {
	owner, name, ok = strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return owner, name, true
}

// readOnlyTransport refuses, before anything reaches the network, every
// request but a GET and a POST of a GraphQL document with no mutation to
// the GraphQL endpoint.
type readOnlyTransport struct {
	graphQLURL string
	next       http.RoundTripper
}

func (t readOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.admit(req); err != nil {
		if req.Body != nil {
			err = errors.Join(err, req.Body.Close())
		}
		return nil, err
	}
	return t.next.RoundTrip(req)
}

func (t readOnlyTransport) admit(req *http.Request) error {
	if req.Method == http.MethodGet {
		return nil
	}
	target := *req.URL
	target.RawQuery, target.Fragment = "", ""
	if req.Method != http.MethodPost || target.String() != t.graphQLURL {
		return fmt.Errorf("%w: %s %s", ErrRefused, req.Method, target.Redacted())
	}
	if req.GetBody == nil {
		return fmt.Errorf("%w: graphql body cannot be inspected", ErrRefused)
	}
	body, err := req.GetBody()
	if err != nil {
		return fmt.Errorf("%w: reading graphql body: %w", ErrRefused, err)
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxResponseBytes))
	if err = errors.Join(err, body.Close()); err != nil {
		return fmt.Errorf("%w: reading graphql body: %w", ErrRefused, err)
	}
	var doc graphQLRequest
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("%w: decoding graphql body: %w", ErrRefused, err)
	}
	if strings.Contains(strings.ToLower(doc.Query), "mutation") {
		return fmt.Errorf("%w: graphql mutation", ErrRefused)
	}
	return nil
}
