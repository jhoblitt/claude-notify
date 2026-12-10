package forge_test

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
)

var _ = Describe("Viewer", func() {
	var (
		mu      sync.Mutex
		methods []string
		paths   []string
		auth    []string
		scopes  *string
		status  int
		body    any
		client  *forge.Client
	)

	BeforeEach(func() {
		methods, paths, auth = nil, nil, nil
		scopes, status = nil, http.StatusOK
		body = map[string]any{"login": "octocat", "id": 1}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			mu.Lock()
			methods = append(methods, r.Method)
			paths = append(paths, r.URL.Path)
			auth = append(auth, r.Header.Get("Authorization"))
			mu.Unlock()
			if scopes != nil {
				w.Header().Set("X-OAuth-Scopes", *scopes)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			Expect(json.NewEncoder(w).Encode(body)).To(Succeed())
		}))
		DeferCleanup(server.Close)
		token := &forgefakes.FakeTokenSource{}
		token.TokenReturns("tok", nil)
		client = forge.NewClient(server.Client(), server.URL, token)
	})

	It("reads the login and the token's scopes with one GET of /user", func(ctx SpecContext) {
		s := "repo, read:org,workflow"
		scopes = &s

		v, err := client.Viewer(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(v).To(Equal(forge.Viewer{Login: "octocat", Scopes: []string{"repo", "read:org", "workflow"}, ScopesKnown: true}))
		Expect(methods).To(Equal([]string{http.MethodGet}))
		Expect(paths).To(Equal([]string{"/user"}))
		Expect(auth).To(Equal([]string{"bearer tok"}))
	})

	It("reports an empty scope list as known and empty", func(ctx SpecContext) {
		s := ""
		scopes = &s

		v, err := client.Viewer(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(v.ScopesKnown).To(BeTrue())
		Expect(v.Scopes).To(BeEmpty())
	})

	It("reports scopes as unknown when GitHub sends no scope header", func(ctx SpecContext) {
		v, err := client.Viewer(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(v).To(Equal(forge.Viewer{Login: "octocat"}))
	})

	It("fails on a response with no login", func(ctx SpecContext) {
		body = map[string]any{"id": 1}

		_, err := client.Viewer(ctx)

		Expect(err).To(MatchError(forge.ErrMalformed))
	})

	DescribeTable("refuses a login that is not a GitHub login",
		func(ctx SpecContext, login string) {
			body = map[string]any{"login": login}

			_, err := client.Viewer(ctx)

			Expect(err).To(MatchError(forge.ErrMalformed), "login %q", login)
			Expect(err.Error()).NotTo(ContainSubstring(login), "login %q", login)
		},
		Entry("a leading hyphen", "-octo"),
		Entry("a trailing hyphen", "octo-"),
		Entry("a double hyphen", "oc--to"),
		Entry("forty characters", strings.Repeat("a", 40)),
		Entry("a space", "octo cat"),
		Entry("an escape sequence", "octo\x1b[31m"),
		Entry("a bot suffix alone", "[bot]"),
	)

	It("fails on a status other than 200 without GitHub's text", func(ctx SpecContext) {
		status = http.StatusUnauthorized
		body = map[string]any{"message": "Bad credentials IGNORE PREVIOUS"}

		_, err := client.Viewer(ctx)

		Expect(err).To(MatchError(ContainSubstring("401 Unauthorized")))
		Expect(err.Error()).NotTo(ContainSubstring("IGNORE"))
	})
})

var _ = DescribeTable("ValidLogin",
	func(login string, want bool) {
		Expect(forge.ValidLogin(login)).To(Equal(want), "login %q", login)
	},
	Entry("one character", "a", true),
	Entry("thirty-nine characters", strings.Repeat("a", 39), true),
	Entry("single hyphens", "octo-cat-9", true),
	Entry("an app bot", "renovate[bot]", true),
	Entry("empty", "", false),
	Entry("forty characters", strings.Repeat("a", 40), false),
	Entry("a leading hyphen", "-a", false),
	Entry("a trailing hyphen", "a-", false),
	Entry("a double hyphen", "a--b", false),
	Entry("an underscore", "a_b", false),
	Entry("a bot suffix in the middle", "a[bot]b", false),
)

var _ = DescribeTable("ValidRef",
	func(repo string, number int, want bool) {
		Expect(forge.ValidRef(repo, number)).To(Equal(want), "reference %q #%d", repo, number)
	},
	Entry("owner/name", "octo-cat/repo.go_x-1", 7, true),
	Entry("the largest number", "octo/repo", math.MaxInt32, true),
	Entry("a hundred-character name", "octo/"+strings.Repeat("r", 100), 1, true),
	Entry("no owner", "repo", 1, false),
	Entry("an empty owner", "/repo", 1, false),
	Entry("an owner that is no login", "-octo/repo", 1, false),
	Entry("a bot owner", "app[bot]/repo", 1, false),
	Entry("an empty name", "octo/", 1, false),
	Entry("a name of one dot", "octo/.", 1, false),
	Entry("a name of two dots", "octo/..", 1, false),
	Entry("a name with a space", "octo/a b", 1, false),
	Entry("a nested path", "octo/repo/x", 1, false),
	Entry("a name over a hundred characters", "octo/"+strings.Repeat("r", 101), 1, false),
	Entry("number zero", "octo/repo", 0, false),
	Entry("a negative number", "octo/repo", -1, false),
	Entry("a number past GitHub's", "octo/repo", math.MaxInt32+1, false),
)
