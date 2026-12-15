// Package gitlab reads merge requests from GitLab. Its client sends only
// REST GETs and GraphQL queries, only to the API root it was given, and
// follows no redirect; it never writes.
package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// maxResponseBytes bounds how much of a response body is read.
const maxResponseBytes = 16 << 20

// ErrRefused reports a request the client will not send: one that could
// write, or one for anywhere but its API root.
var ErrRefused = errors.New("refused: the gitlab client only reads its API root")

// errGraphQL is the error of a GraphQL answer that reported any error. Its
// text is fixed: nothing in an error GitLab sends, not even its code, is
// read.
var errGraphQL = errors.New("graphql error")

// Client reads one GitLab host.
//
// These are its request rules, and every read keeps them. A request is a
// GET under <api>/v4/, or a POST to <api>/graphql of a JSON body holding
// one GraphQL query with no mutation; the transport refuses anything else
// with ErrRefused before a byte leaves, and sends in place of each request
// it admits one it builds from the parts it judged, so nothing it did not
// judge leaves (guard lists them). Every request's URL is
// the API root, a fixed path and the client's own query: no URL a server
// supplied (a Location, a Link, a web_url) is ever requested, and REST
// pages are walked by page number, never by a Link. A redirect is not
// followed but reported by its status.
type Client struct {
	http *http.Client
	// host is the configured name every reference the client returns
	// carries.
	host  string
	api   string
	token forge.TokenSource
}

// NewClient returns a client for the API rooted at apiRoot, such as
// https://gitlab.example.com/api, reading host, the name references to it
// carry. It sends the token from token as a bearer.
func NewClient(httpClient *http.Client, host, apiRoot string, token forge.TokenSource) *Client {
	var hc http.Client
	if httpClient != nil {
		hc = *httpClient
	}
	next := hc.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	apiRoot = strings.TrimSuffix(apiRoot, "/")
	root, err := url.Parse(apiRoot)
	if err != nil || root.Host == "" || root.Opaque != "" || root.User != nil || root.RawQuery != "" || root.ForceQuery ||
		root.Fragment != "" {
		root = nil
	}
	hc.Transport = guard{root: root, next: next}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{http: &hc, host: host, api: apiRoot, token: token}
}

// statusError is a response the client did not want, named by what was
// asked and the status's code and Go's text for it, never by anything the
// server sent. A 404 matches forge.ErrNotFound.
type statusError struct {
	what string
	code int
}

func (e *statusError) Error() string {
	return e.what + ": status " + strconv.Itoa(e.code) + " " + http.StatusText(e.code)
}

func (e *statusError) Unwrap() error {
	if e.code == http.StatusNotFound {
		return forge.ErrNotFound
	}
	return nil
}

// answered reports whether err is the server's answer, a status the client
// did not want or a body it could not decode, rather than a failure to get
// one.
func answered(err error) bool {
	var se *statusError
	return errors.As(err, &se) || errors.Is(err, forge.ErrMalformed)
}

// get sends a GET of <api><path>?<query> and decodes the JSON response
// into v, returning the response's header. path is escaped and starts
// with /v4/; errors name it, never the query.
func (c *Client) get(ctx context.Context, path string, query url.Values, v any) (http.Header, error) {
	if !strings.HasPrefix(path, "/v4/") {
		return nil, fmt.Errorf("%w: a REST path outside /v4", ErrRefused)
	}
	target := c.api + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	what := "requesting " + path
	raw, header, err := c.send(req, what)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		// The decoder's text can quote the body.
		return nil, fmt.Errorf("decoding %s: %w", path, forge.ErrMalformed)
	}
	return header, nil
}

type graphQLRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitzero"`
}

// query sends document as a GraphQL query and decodes its data into data.
// An answer whose errors list is not empty fails as a whole, whatever data
// came with it.
func (c *Client) query(ctx context.Context, document string, variables map[string]any, data any) error {
	body, err := json.Marshal(graphQLRequest{Query: document, Variables: variables})
	if err != nil {
		return fmt.Errorf("encoding query: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api+"/graphql", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("building query: %w", err)
	}
	req.Header.Set("Content-Type", queryContentType)
	raw, _, err := c.send(req, "querying gitlab")
	if err != nil {
		return err
	}
	var out struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("decoding gitlab response: %w", forge.ErrMalformed)
	}
	if len(out.Errors) > 0 {
		return errGraphQL
	}
	if len(out.Data) == 0 {
		return fmt.Errorf("decoding gitlab response: %w", forge.ErrMalformed)
	}
	if err := json.Unmarshal(out.Data, data); err != nil {
		return fmt.Errorf("decoding gitlab response: %w", forge.ErrMalformed)
	}
	return nil
}

// send sends req with the token and returns the body of a 200 answer and
// its header. Any other status is a statusError naming what; a transport
// or context failure is wrapped under what, its cause kept.
func (c *Client) send(req *http.Request, what string) ([]byte, http.Header, error) {
	tok, err := c.token.Token(req.Context())
	if err != nil {
		return nil, nil, fmt.Errorf("getting token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", what, err)
	}
	if resp.StatusCode != http.StatusOK {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return nil, nil, fmt.Errorf("%s: %w", what, closeErr)
		}
		return nil, nil, &statusError{what: what, code: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, nil, fmt.Errorf("%s: reading the response: %w", what, err)
	}
	return raw, resp.Header, nil
}

// maxQueryBytes bounds a GraphQL request body the guard reads and judges.
const maxQueryBytes = 1 << 20

// queryContentType is the one content type a GraphQL POST carries.
const queryContentType = "application/json"

// queryChars are the bytes a query string url.Values.Encode makes may
// hold.
var queryChars = regexp.MustCompile(`^[A-Za-z0-9._~%+&=-]*$`)

// guard sends only requests it builds itself from the parts of the
// caller's request it judged, so the request that leaves is exactly the
// one it judged; the caller's request object never goes further. The
// request it builds has:
//   - the method, GET or POST;
//   - a URL of the API root's scheme and host and the judged path: for a
//     GET a path under <api>/v4/ with no "." or ".." segment, escaped or
//     not, and the judged query string; for a POST exactly <api>/graphql
//     and no query string;
//   - a header of only Authorization, and for a POST Content-Type, each
//     with the one value the caller gave under that canonical name;
//   - for a POST the body it read and judged, with its length, which
//     GetBody replays; for a GET no body;
//   - the caller's context, and nothing else: no trailer, no transfer
//     encoding, no Host but the root's.
//
// It refuses with ErrRefused, before anything reaches the network, a
// caller's request that does not fit that request exactly: another
// scheme, host or port; user information, an opaque URL or a fragment; a
// Host naming another host; another method; a GET with a body or a POST
// with a query string, or a query string url.Values.Encode could not have
// made; any header key not on the list, a non-canonical spelling of one on
// it, or more than one value for one; a POST's Content-Type other than
// application/json; a trailer or a transfer encoding; a POST whose body is
// not, within maxQueryBytes, one JSON object of the keys "query" (required,
// a string) and "variables", each at most once in exactly that case, with
// nothing after it; or whose query holds "mutation" in any case.
type guard struct {
	root *url.URL // nil when the API root is not one: every request is refused
	next http.RoundTripper
}

func (g guard) RoundTrip(req *http.Request) (*http.Response, error) {
	out, err := g.rebuild(req)
	if req.Body != nil {
		err = errors.Join(err, req.Body.Close())
	}
	if err != nil {
		return nil, err
	}
	return g.next.RoundTrip(out)
}

// rebuild returns the request guard sends in req's place, or an error
// matching ErrRefused.
func (g guard) rebuild(req *http.Request) (*http.Request, error) {
	u := req.URL
	switch {
	case g.root == nil || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.RawFragment != "" ||
		!sameOrigin(u, g.root) || (req.Host != "" && !sameOrigin(&url.URL{Scheme: u.Scheme, Host: req.Host}, g.root)):
		return nil, fmt.Errorf("%w: not the API root's scheme, host or port", ErrRefused)
	case len(req.Trailer) > 0 || len(req.TransferEncoding) > 0:
		return nil, fmt.Errorf("%w: a trailer or a transfer encoding", ErrRefused)
	}
	allowed := []string{"Authorization"}
	if req.Method == http.MethodPost {
		allowed = append(allowed, "Content-Type")
	}
	header, err := judgeHeader(req.Header, allowed)
	if err != nil {
		return nil, err
	}
	target := &url.URL{Scheme: g.root.Scheme, Host: g.root.Host}
	path := u.EscapedPath()
	var body []byte
	switch req.Method {
	case http.MethodGet:
		if req.ContentLength != 0 || req.Body != nil && req.Body != http.NoBody {
			return nil, fmt.Errorf("%w: a GET with a body", ErrRefused)
		}
		if !strings.HasPrefix(path, g.root.EscapedPath()+"/v4/") || hasDotSegment(path) {
			return nil, fmt.Errorf("%w: a GET outside the REST API", ErrRefused)
		}
		if !queryChars.MatchString(u.RawQuery) {
			return nil, fmt.Errorf("%w: a query string the client does not make", ErrRefused)
		}
		target.RawQuery = u.RawQuery
	case http.MethodPost:
		if path != g.root.EscapedPath()+"/graphql" || u.RawQuery != "" || u.ForceQuery {
			return nil, fmt.Errorf("%w: a POST outside the GraphQL endpoint", ErrRefused)
		}
		if header.Get("Content-Type") != queryContentType {
			return nil, fmt.Errorf("%w: a GraphQL body of another type", ErrRefused)
		}
		if body, err = judgeQuery(req.Body); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: method %s", ErrRefused, req.Method)
	}
	if target.Path, err = url.PathUnescape(path); err != nil {
		return nil, fmt.Errorf("%w: a path that does not unescape", ErrRefused)
	}
	target.RawPath = path
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	out, err := http.NewRequestWithContext(req.Context(), req.Method, target.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("%w: building the request: %w", ErrRefused, err)
	}
	out.URL, out.Host, out.Header = target, g.root.Host, header
	return out, nil
}

// judgeHeader returns a new header of the names in allowed that h holds,
// each with its one value, refusing a key not in allowed, a key not in its
// canonical form, and a key with more or fewer than one value.
func judgeHeader(h http.Header, allowed []string) (http.Header, error) {
	out := http.Header{}
	for key, values := range h {
		if !slices.Contains(allowed, key) || len(values) != 1 {
			return nil, fmt.Errorf("%w: a header the client does not send", ErrRefused)
		}
		out[key] = []string{values[0]}
	}
	return out, nil
}

// judgeQuery reads a GraphQL POST's body, within maxQueryBytes, and returns
// it when it is a GraphQL request the client makes with no mutation.
func judgeQuery(r io.Reader) ([]byte, error) {
	var raw []byte
	if r != nil {
		var err error
		if raw, err = io.ReadAll(io.LimitReader(r, maxQueryBytes+1)); err != nil {
			return nil, fmt.Errorf("%w: reading graphql body: %w", ErrRefused, err)
		}
	}
	if len(raw) > maxQueryBytes {
		return nil, fmt.Errorf("%w: a GraphQL body over %d bytes", ErrRefused, maxQueryBytes)
	}
	document, ok := graphQLDocument(raw)
	if !ok {
		return nil, fmt.Errorf("%w: not a GraphQL request the client makes", ErrRefused)
	}
	if strings.Contains(strings.ToLower(document), "mutation") {
		return nil, fmt.Errorf("%w: graphql mutation", ErrRefused)
	}
	return raw, nil
}

// hasDotSegment reports whether the escaped path has a segment that is "."
// or "..", or that does not unescape.
func hasDotSegment(path string) bool {
	for seg := range strings.SplitSeq(path, "/") {
		s, err := url.PathUnescape(seg)
		if err != nil || s == "." || s == ".." {
			return true
		}
	}
	return false
}

// graphQLDocument returns the query of raw when raw is one JSON object
// whose keys are "query", a string, and optionally "variables", each once
// and matched in exactly that case, with nothing after the object.
func graphQLDocument(raw []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", false
	}
	var query *string
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok || (key != "query" && key != "variables") || seen[key] {
			return "", false
		}
		seen[key] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return "", false
		}
		if key == "query" {
			var s string
			if !bytes.HasPrefix(value, []byte(`"`)) || json.Unmarshal(value, &s) != nil {
				return "", false
			}
			query = &s
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return "", false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) || query == nil {
		return "", false
	}
	return *query, true
}

// sameOrigin reports whether u has root's scheme, host and port, a port
// left out being its scheme's default.
func sameOrigin(u, root *url.URL) bool {
	return strings.EqualFold(u.Scheme, root.Scheme) && strings.EqualFold(u.Hostname(), root.Hostname()) &&
		port(u) == port(root)
}

func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// Resolve is not supported yet.
func (*Client) Resolve(context.Context, forge.ThreadRef) (forge.Detection, error) {
	return forge.Detection{}, errors.ErrUnsupported
}

// Detect is not supported yet.
func (*Client) Detect(context.Context, []string) ([]forge.Detection, forge.Budget, error) {
	return nil, forge.Budget{}, errors.ErrUnsupported
}

// Content is not supported yet.
func (*Client) Content(context.Context, forge.Detection, int) (forge.Content, error) {
	return forge.Content{}, errors.ErrUnsupported
}

// Checks is not supported yet.
func (*Client) Checks(context.Context, []forge.Detection) (map[string]forge.HeadChecks, error) {
	return nil, errors.ErrUnsupported
}

// Derived is never called: GitLab declares no derived subjects.
func (*Client) Derived(context.Context, [][]string, string, time.Duration) (forge.DerivedSearch, error) {
	return forge.DerivedSearch{}, errors.ErrUnsupported
}

// OriginalBy is never called: GitLab declares no derived subjects.
func (*Client) OriginalBy(context.Context, forge.ThreadRef, string) (forge.Original, error) {
	return forge.Original{}, errors.ErrUnsupported
}

// CommitsBy is never called: GitLab declares no commit reports.
func (*Client) CommitsBy(context.Context, []forge.ThreadRef, string) ([]forge.Commits, error) {
	return nil, errors.ErrUnsupported
}

// Member is not supported yet.
func (*Client) Member(context.Context, string, string) (forge.Membership, error) {
	return forge.Membership{}, errors.ErrUnsupported
}
