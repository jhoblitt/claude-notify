package github_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type graphQLRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

// fakeGitHub is an httptest server that records every request it receives,
// answers a GET for a path given to serveREST with that body, a GET for a
// path given to failREST with that status, and every other request with
// respond.
type fakeGitHub struct {
	*httptest.Server

	mu          sync.Mutex
	requests    []graphQLRequest
	auth        []string
	rest        map[string]any
	restStatus  map[string]int
	restURLs    []string
	restHeaders []http.Header
	respond     func(graphQLRequest) map[string]any
}

func newFakeGitHub(respond func(graphQLRequest) map[string]any) *fakeGitHub {
	f := &fakeGitHub{respond: respond}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer GinkgoRecover()
		var req graphQLRequest
		if r.Method == http.MethodPost {
			Expect(json.NewDecoder(r.Body).Decode(&req)).To(Succeed())
		}
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		body, isREST := f.rest[r.URL.Path]
		status, fails := f.restStatus[r.URL.Path]
		isREST = (isREST || fails) && r.Method == http.MethodGet
		if isREST {
			f.restURLs = append(f.restURLs, r.URL.RequestURI())
			f.restHeaders = append(f.restHeaders, r.Header.Clone())
		} else {
			f.requests = append(f.requests, req)
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if isREST && fails {
			w.WriteHeader(status)
			Expect(json.NewEncoder(w).Encode(map[string]any{"message": http.StatusText(status)})).To(Succeed())
			return
		}
		if isREST {
			Expect(json.NewEncoder(w).Encode(body)).To(Succeed())
			return
		}
		Expect(json.NewEncoder(w).Encode(f.respond(req))).To(Succeed())
	}))
	DeferCleanup(f.Close)
	return f
}

// serveREST answers a GET for path with body encoded as JSON.
func (f *fakeGitHub) serveREST(path string, body any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rest == nil {
		f.rest = map[string]any{}
	}
	f.rest[path] = body
}

// failREST answers a GET for path with status, ahead of any body serveREST
// gave it.
func (f *fakeGitHub) failREST(path string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restStatus == nil {
		f.restStatus = map[string]int{}
	}
	f.restStatus[path] = status
}

// restHeaderList returns the header of every REST GET served.
func (f *fakeGitHub) restHeaderList() []http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]http.Header(nil), f.restHeaders...)
}

// restRequests returns the request URI of every REST GET served.
func (f *fakeGitHub) restRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.restURLs...)
}

// fixture decodes testdata/name, a recorded-shape GitHub response, afresh
// for each caller, so a spec may change it.
func fixture(name string) map[string]any {
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	Expect(err).NotTo(HaveOccurred())
	var out map[string]any
	Expect(json.Unmarshal(raw, &out)).To(Succeed(), "fixture %s", name)
	return out
}

// fixtureList decodes testdata/name, a recorded-shape JSON array.
func fixtureList(name string) []any {
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	Expect(err).NotTo(HaveOccurred())
	var out []any
	Expect(json.Unmarshal(raw, &out)).To(Succeed(), "fixture %s", name)
	return out
}

// dig follows path, of object keys and array indexes, from v, failing the
// spec at the first step that does not fit.
func dig(v any, path ...any) any {
	GinkgoHelper()
	for _, step := range path {
		switch k := step.(type) {
		case string:
			m, ok := v.(map[string]any)
			Expect(ok).To(BeTrue(), "%v is not an object at %q", v, k)
			v = m[k]
		case int:
			l, ok := v.([]any)
			Expect(ok).To(BeTrue(), "%v is not an array at %d", v, k)
			Expect(k).To(BeNumerically("<", len(l)))
			v = l[k]
		}
	}
	return v
}

// object returns dig(v, path...) as a JSON object.
func object(v any, path ...any) map[string]any {
	GinkgoHelper()
	m, ok := dig(v, path...).(map[string]any)
	Expect(ok).To(BeTrue(), "%v at %v is not an object", v, path)
	return m
}

func (f *fakeGitHub) received() []graphQLRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]graphQLRequest(nil), f.requests...)
}

func (f *fakeGitHub) authHeaders() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auth...)
}

func pullRequestNode(id string) map[string]any {
	return map[string]any{
		"__typename":      "PullRequest",
		"id":              id,
		"number":          7,
		"url":             "https://github.com/octo/repo/pull/7",
		"state":           "OPEN",
		"isDraft":         true,
		"updatedAt":       "2026-12-01T10:00:00Z",
		"headRefOid":      "abc123",
		"reviewDecision":  "CHANGES_REQUESTED",
		"viewerDidAuthor": true,
		"repository":      map[string]any{"id": "R_repo", "nameWithOwner": "octo/repo"},
		"labels": map[string]any{"totalCount": 2, "nodes": []any{
			map[string]any{"name": "bug"}, map[string]any{"name": "needs review"},
		}},
		"commits": map[string]any{"nodes": []any{
			map[string]any{"commit": map[string]any{"statusCheckRollup": map[string]any{"state": "FAILURE"}}},
		}},
	}
}

func issueNode(id string) map[string]any {
	return map[string]any{
		"__typename":      "Issue",
		"id":              id,
		"number":          9,
		"url":             "https://github.com/octo/repo/issues/9",
		"state":           "CLOSED",
		"updatedAt":       "2026-12-02T10:00:00Z",
		"viewerDidAuthor": true,
		"repository":      map[string]any{"id": "R_repo", "nameWithOwner": "octo/repo"},
		"labels":          map[string]any{"totalCount": 1, "nodes": []any{map[string]any{"name": "question"}}},
	}
}

// detectResponder answers a detection query with a pull request node for
// every node id, with the fields in overrides[id] replaced, except the ids in
// failing, which get a NOT_FOUND error on their alias. It relies on the
// client naming variable idN for alias tN.
func detectResponder(overrides map[string]map[string]any, failing ...string) func(graphQLRequest) map[string]any {
	return func(req graphQLRequest) map[string]any {
		data := map[string]any{
			"rateLimit": map[string]any{"remaining": 4321, "resetAt": "2026-12-09T13:00:00Z"},
		}
		var errs []any
		for name, value := range req.Variables {
			Expect(name).To(HavePrefix("id"))
			Expect(value).To(BeAssignableToTypeOf(""), "variable %q", name)
			alias := "t" + strings.TrimPrefix(name, "id")
			id := fmt.Sprint(value)
			if slices.Contains(failing, id) {
				data[alias] = nil
				errs = append(errs, map[string]any{
					"type":    "NOT_FOUND",
					"path":    []any{alias},
					"message": "Could not resolve to a node with the global id of '" + id + "'",
				})
				continue
			}
			node := pullRequestNode(id)
			maps.Copy(node, overrides[id])
			data[alias] = node
		}
		resp := map[string]any{"data": data}
		if errs != nil {
			resp["errors"] = errs
		}
		return resp
	}
}
