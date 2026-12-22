package github_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

var _ = Describe("Provider", func() {
	var (
		p   *github.Provider
		gh  forge.Host
		ghe forge.Host
	)

	BeforeEach(func() {
		p = github.New()
		gh = forge.Host{Name: "github.com", Provider: "github", Web: "https://github.com"}
		ghe = forge.Host{Name: "ghe.example.com", Provider: "github", Web: "https://ghe.example.com/github"}
	})

	It("declares GitHub's vocabulary", func() {
		Expect(p.Declaration()).To(Equal(github.Declaration()))
	})

	// parseRef's own table (internal/cli/bind_test.go) covers github.com's
	// default web base; these are what recognition adds to it.
	DescribeTable("Recognize",
		func(s string, hosts func() []forge.Host, want forge.ThreadRef) {
			got, ok := p.Recognize(s, hosts())

			Expect(ok).To(Equal(want != forge.ThreadRef{}), "ref %q", s)
			Expect(got).To(Equal(want), "ref %q", s)
		},
		Entry("a URL under a web base with a path prefix", "https://ghe.example.com/github/o/r/pull/5",
			func() []forge.Host { return []forge.Host{gh, ghe} },
			forge.ThreadRef{Host: "ghe.example.com", Repo: "o/r", Number: 5}),
		Entry("a URL under that prefix, its host in another case", "https://GHE.example.com/github/o/r/issues/6",
			func() []forge.Host { return []forge.Host{ghe} },
			forge.ThreadRef{Host: "ghe.example.com", Repo: "o/r", Number: 6}),
		Entry("a URL on that host without the prefix", "https://ghe.example.com/o/r/pull/5",
			func() []forge.Host { return []forge.Host{gh, ghe} },
			forge.ThreadRef{}),
		Entry("a URL whose path only starts like the prefix", "https://ghe.example.com/githubx/o/r/pull/5",
			func() []forge.Host { return []forge.Host{ghe} },
			forge.ThreadRef{}),
		Entry("a URL on github.com when github.com is not a host", "https://github.com/o/r/pull/5",
			func() []forge.Host { return []forge.Host{ghe} },
			forge.ThreadRef{}),
		Entry("the short form when github.com is not a host", "o/r#1",
			func() []forge.Host { return []forge.Host{ghe} },
			forge.ThreadRef{}),
		Entry("the short form with no hosts", "o/r#1",
			func() []forge.Host { return nil },
			forge.ThreadRef{}),
		Entry("the short form when github.com is a host", "o/r#1",
			func() []forge.Host { return []forge.Host{ghe, gh} },
			forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 1}),
	)

	DescribeTable("ValidRef",
		func(ref forge.ThreadRef, want bool) {
			Expect(p.ValidRef(ref)).To(Equal(want), "ref %+v", ref)
		},
		Entry("a pull request", forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 1}, true),
		Entry("a path of three segments", forge.ThreadRef{Host: "github.com", Repo: "o/r/x", Number: 1}, false),
		Entry("a number of zero", forge.ThreadRef{Host: "github.com", Repo: "o/r", Number: 0}, false),
		Entry("a space", forge.ThreadRef{Host: "github.com", Repo: "o/r", Space: "issue", Number: 1}, false),
	)

	DescribeTable("ForkSubject",
		func(path string, want forge.ThreadRef) {
			got, ok := p.ForkSubject("github.com", path)

			Expect(got).To(Equal(want), "path %q", path)
			Expect(ok).To(Equal(want != forge.ThreadRef{}), "path %q", path)
		},
		Entry("a private fork", "octo/demo-ghsa-2c3m-9v4x-q7rw",
			forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Space: github.AdvisorySpace, Ident: "GHSA-2c3m-9v4x-q7rw"}),
		Entry("one named in upper case", "Octo/Demo-GHSA-2C3M-9V4X-Q7RW",
			forge.ThreadRef{Host: "github.com", Repo: "Octo/Demo", Space: github.AdvisorySpace, Ident: "GHSA-2c3m-9v4x-q7rw"}),
		Entry("one of a repository whose name holds a hyphen", "octo/x-y-ghsa-2c3m-9v4x-q7rw",
			forge.ThreadRef{Host: "github.com", Repo: "octo/x-y", Space: github.AdvisorySpace, Ident: "GHSA-2c3m-9v4x-q7rw"}),
		Entry("one whose name holds an earlier -ghsa- run, the id read from the right",
			"octo/a-ghsa-2c3m-9v4x-q7rw-ghsa-cfgh-jmpq-rvwx",
			forge.ThreadRef{
				Host: "github.com", Repo: "octo/a-ghsa-2c3m-9v4x-q7rw", Space: github.AdvisorySpace,
				Ident: "GHSA-cfgh-jmpq-rvwx",
			}),
		Entry("an earlier -ghsa- run with no id at the right", "octo/a-ghsa-2c3m-9v4x-q7rw-ghsa-cfgh-jmpq-rvw",
			forge.ThreadRef{}),
		Entry("nothing before the id", "octo/-ghsa-2c3m-9v4x-q7rw", forge.ThreadRef{}),
		Entry("an id one character short", "octo/demo-ghsa-2c3m-9v4x-q7r", forge.ThreadRef{}),
		Entry("an id one character long", "octo/demo-ghsa-2c3m-9v4x-q7rwx", forge.ThreadRef{}),
		Entry("no hyphen before the id", "octo/demoghsa-2c3m-9v4x-q7rw", forge.ThreadRef{}),
		Entry("an id outside the alphabet", "octo/demo-ghsa-2c3m-9v4x-q7ra", forge.ThreadRef{}),
		Entry("a repository's own name", "octo/demo", forge.ThreadRef{}),
		Entry("no owner", "demo-ghsa-2c3m-9v4x-q7rw", forge.ThreadRef{}),
		Entry("a path of three segments", "octo/x/demo-ghsa-2c3m-9v4x-q7rw", forge.ThreadRef{}),
		Entry("a dot before the id", "octo/.-ghsa-2c3m-9v4x-q7rw", forge.ThreadRef{}),
		Entry("the owner orgs", "orgs/demo-ghsa-2c3m-9v4x-q7rw", forge.ThreadRef{}),
		Entry("an empty path", "", forge.ThreadRef{}),
	)

	It("reads no private fork on a host other than github.com, where no advisory is read", func() {
		_, ok := p.ForkSubject("ghe.example.com", "octo/demo-ghsa-2c3m-9v4x-q7rw")

		Expect(ok).To(BeFalse())
	})

	It("names the host as it was given", func() {
		got, ok := p.ForkSubject("GitHub.com", "octo/demo-ghsa-2c3m-9v4x-q7rw")

		Expect(ok).To(BeTrue())
		Expect(got.Host).To(Equal("GitHub.com"))
	})

	It("groups paths into requests", func() {
		Expect(p.DerivedGroups([]string{"o/a", "o/b"})).To(Equal([][]string{{"o/a", "o/b"}}))
	})

	It("takes the host's token source when it has one", func() {
		token := &forgefakes.FakeTokenSource{}

		Expect(p.TokenSource(forge.HostConfig{Name: "github.com", Token: token})).To(BeIdenticalTo(token))
		Expect(p.TokenSource(forge.HostConfig{Name: "github.com"})).To(BeAssignableToTypeOf(&github.GHToken{}))
	})

	It("makes a client for github.com without an API root", func() {
		c, err := p.Client(forge.HostConfig{Name: "github.com"})

		Expect(err).NotTo(HaveOccurred())
		Expect(c).To(BeAssignableToTypeOf(&github.Client{}))
	})

	It("refuses a client for another host without an API root", func() {
		_, err := p.Client(forge.HostConfig{Name: "ghe.example.com"})

		Expect(err).To(MatchError(forge.ErrUnsupportedHost))
	})

	It("makes a client for another host with an API root", func() {
		_, err := p.Client(forge.HostConfig{Name: "ghe.example.com", API: "https://ghe.example.com/api/v3"})

		Expect(err).NotTo(HaveOccurred())
	})
})

var _ = Describe("Client.Account", func() {
	var (
		status int
		scopes string
		client *github.Client
	)

	BeforeEach(func() {
		status, scopes = http.StatusOK, "repo, read:org, user:email, workflow"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			defer GinkgoRecover()
			w.Header().Set("X-OAuth-Scopes", scopes)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			Expect(json.NewEncoder(w).Encode(map[string]any{"login": "octocat"})).To(Succeed())
		}))
		DeferCleanup(server.Close)
		token := &forgefakes.FakeTokenSource{}
		token.TokenReturns("tok", nil)
		client = github.NewClient(server.Client(), server.URL, token)
	})

	It("reports the login, scopes and write scopes", func(ctx SpecContext) {
		a, err := client.Account(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(a).To(Equal(forge.Account{
			Login:       "octocat",
			Scopes:      []string{"repo", "read:org", "user:email", "workflow"},
			ScopesKnown: true,
			WriteScopes: []string{"repo", "workflow"},
		}))
	})

	It("counts repository_advisories:read as a scope that only reads, and repository_advisories:write as one that writes",
		func(ctx SpecContext) {
			scopes = "repository_advisories:read, read:org, repository_advisories:write"

			a, err := client.Account(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(a.WriteScopes).To(Equal([]string{"repository_advisories:write"}))
		})

	It("fails with the account read's error", func(ctx SpecContext) {
		status = http.StatusUnauthorized

		_, err := client.Account(ctx)

		Expect(err).To(MatchError("reading the GitHub account: requesting /user: status 401 Unauthorized"))
	})
})
