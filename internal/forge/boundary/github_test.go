package boundary_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

// githubHead stands in for the fixtures' short head "abc123", which GitHub
// never sends: a head is a full commit id.
const githubHead = "abc123abc123abc123abc123abc123abc123abc1"

// githubFixture returns the GitHub client's recorded-shape fixture name,
// with its short head made a full one.
func githubFixture(name string) json.RawMessage {
	GinkgoHelper()
	raw, err := os.ReadFile(filepath.Join("..", "github", "testdata", name))
	Expect(err).NotTo(HaveOccurred())
	return json.RawMessage(strings.ReplaceAll(string(raw), `"abc123"`, `"`+githubHead+`"`))
}

// threadNode is a detection's node as GitHub sends it.
func threadNode(typename, id string, number int, extra string) json.RawMessage {
	kind := map[string]string{"PullRequest": "pull", "Issue": "issues"}[typename]
	return json.RawMessage(fmt.Sprintf(`{"__typename":%q,"id":%q,"number":%d,`+
		`"url":"https://github.com/octo/repo/%s/%d","state":"OPEN","updatedAt":"2026-12-01T10:00:00Z",`+
		`"viewerDidAuthor":true,"repository":{"id":"R_kgDOAAA1","nameWithOwner":"octo/repo"},`+
		`"labels":{"totalCount":1,"nodes":[{"name":"needs review"}]}%s}`, typename, id, number, kind, number, extra))
}

var _ = Describe("GitHub-shaped values", func() {
	It("pass through the boundary unchanged, logging nothing", func(ctx SpecContext) {
		pull := threadNode("PullRequest", "PR_kwDOAAA7", 7, `,"isDraft":false,"headRefOid":"`+githubHead+
			`","reviewDecision":"REVIEW_REQUIRED","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"PENDING"}}}]}`)
		issue := threadNode("Issue", "I_kwDOAAA9", 9, "")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			var body any
			switch r.URL.Path {
			case "/repos/octo/repo/pulls/7":
				body = githubFixture("pull_request.json")
			case "/repos/octo/repo/pulls/7/comments":
				body = githubFixture("pull_request_review_comments.json")
			case "/graphql":
				var req struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				Expect(json.NewDecoder(r.Body).Decode(&req)).To(Succeed())
				switch {
				case strings.Contains(req.Query, "rateLimit"):
					body = map[string]any{"data": map[string]any{
						"rateLimit": map[string]any{"remaining": 4321, "resetAt": "2026-12-09T13:00:00Z"},
						"t0":        pull, "t1": issue,
					}}
				case strings.Contains(req.Query, "issueOrPullRequest"):
					body = map[string]any{"data": map[string]any{"repository": map[string]any{"issueOrPullRequest": pull}}}
				case strings.Contains(req.Query, "contexts("):
					body = map[string]any{"data": map[string]any{"t0": githubFixture("checks_pull_request.json")}}
				case req.Variables["id"] == "I_kwDOAAA9":
					body = githubFixture("content_issue.json")
				default:
					body = githubFixture("content_pull_request.json")
				}
			}
			w.Header().Set("Content-Type", "application/json")
			Expect(json.NewEncoder(w).Encode(body)).To(Succeed())
		}))
		DeferCleanup(server.Close)
		token := &forgefakes.FakeTokenSource{}
		token.TokenReturns("tok", nil)
		raw, err := github.New().Client(forge.HostConfig{Name: "github.com", API: server.URL, HTTP: server.Client(), Token: token})
		Expect(err).NotTo(HaveOccurred())
		logs := &bytes.Buffer{}
		wrapped := boundary.Wrap("github.com", github.Declaration(), raw, slog.New(slog.NewJSONHandler(logs, nil)))

		ids := []string{"PR_kwDOAAA7", "I_kwDOAAA9"}
		want, budget, err := raw.Detect(ctx, ids)
		Expect(err).NotTo(HaveOccurred())
		got, gotBudget, err := wrapped.Detect(ctx, ids)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(want))
		Expect(gotBudget).To(Equal(budget))
		Expect(budget.Remaining).To(Equal(4321))
		Expect(want[0].HeadOID).To(Equal(githubHead))
		Expect([]string{want[0].ReviewDecision, want[1].ReviewDecision, want[1].HeadOID}).To(Equal([]string{"REVIEW_REQUIRED", "", ""}))

		ref := forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 7}
		Expect(wrapped.Resolve(ctx, ref)).To(Equal(want[0]))

		for _, d := range want {
			c, readErr := raw.Content(ctx, d, 50)
			Expect(readErr).NotTo(HaveOccurred())
			Expect(wrapped.Content(ctx, d, 50)).To(Equal(c), "content of %s", d.Ref)
			if d.Kind == forge.Change {
				Expect(c.Events).To(ContainElement(HaveField("Actor.Standing", "")), "an event actor with no association")
				Expect(c.Events).To(ContainElement(forge.Event{
					Kind: forge.ForcePushed, Actor: forge.Actor{Login: "jhoblitt", IsViewer: true}, After: githubHead,
				}))
			}
		}

		checks, err := raw.Checks(ctx, want[:1])
		Expect(err).NotTo(HaveOccurred())
		Expect(wrapped.Checks(ctx, want[:1])).To(Equal(checks))
		Expect(checks[want[0].NodeID].HeadOID).To(Equal(githubHead))

		Expect(warns(logs)).To(BeEmpty())
	})
})
