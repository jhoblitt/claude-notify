package github_test

import (
	"fmt"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

// The made-up advisory the specs read: its id, its repository's node id,
// its composite node id, and the path of its REST read.
const (
	ghsa          = "GHSA-2c3m-9v4x-q7rw"
	demoRepoID    = "R_kgDOdemo"
	advisoryNode  = demoRepoID + "/" + ghsa
	advisoryREST  = "/repos/octo/demo/security-advisories/" + ghsa
	advisoryMarks = "MARKER"
)

// advisoryRef is the advisory on octo/demo, as recognition gives it.
func advisoryRef() forge.ThreadRef {
	return forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Space: github.AdvisorySpace, Ident: ghsa}
}

// repositoryResponder answers a query for octo/demo's repository with repo,
// null when repo is nil, and the viewer's login.
func repositoryResponder(viewer string, repo map[string]any) func(graphQLRequest) map[string]any {
	return func(req graphQLRequest) map[string]any {
		Expect(req.Variables).To(Equal(map[string]any{"owner": "octo", "name": "demo"}))
		var r any
		if repo != nil {
			r = repo
		}
		return map[string]any{"data": map[string]any{"viewer": map[string]any{"login": viewer}, "repository": r}}
	}
}

func demoRepository() map[string]any {
	return map[string]any{"id": demoRepoID, "nameWithOwner": "octo/demo", "url": "https://github.com/octo/demo"}
}

var _ = Describe("an advisory's id", func() {
	DescribeTable("CanonicalGHSA",
		func(in, want string) {
			got, ok := github.CanonicalGHSA(in)

			Expect(got).To(Equal(want), "id %q", in)
			Expect(ok).To(Equal(want != ""), "id %q", in)
		},
		Entry("canonical", ghsa, ghsa),
		Entry("in lower case", "ghsa-2c3m-9v4x-q7rw", ghsa),
		Entry("in upper case", "GHSA-2C3M-9V4X-Q7RW", ghsa),
		Entry("a group too short", "GHSA-2c3m-9v4x-q7r", ""),
		Entry("a group too long", "GHSA-2c3m-9v4x-q7rwx", ""),
		Entry("a letter outside the alphabet", "GHSA-2c3m-9v4x-q7ra", ""),
		Entry("a digit outside the alphabet", "GHSA-1c3m-9v4x-q7rw", ""),
		Entry("two groups", "GHSA-2c3m-9v4x", ""),
		Entry("another prefix", "CVE-2c3m-9v4x-q7rw", ""),
		Entry("white space around it", " "+ghsa, ""),
		Entry("empty", "", ""),
		Entry("a long s, which folds to s", "ghſa-2c3m-9v4x-q7rw", ""),
		Entry("a long s in upper case beside it", "GHſA-2c3m-9v4x-q7rw", ""),
		Entry("a Cyrillic c in a group", "GHSA-2с"+"3m-9v4x-q7rw", ""),
		Entry("a fullwidth G", "ＧHSA-2c3m-9v4x-q7rw", ""),
		Entry("a Kelvin sign in a group", "GHSA-2c3m-9v4x-q7rK", ""),
	)

	DescribeTable("SplitAdvisoryID",
		func(id, repoID, wantGHSA string) {
			gotRepo, gotGHSA, ok := github.SplitAdvisoryID(id)

			Expect([]string{gotRepo, gotGHSA}).To(Equal([]string{repoID, wantGHSA}), "id %q", id)
			Expect(ok).To(Equal(wantGHSA != ""), "id %q", id)
		},
		Entry("a composite", advisoryNode, demoRepoID, ghsa),
		Entry("a pull request's node id", "PR_kwDOabc", "", ""),
		Entry("a legacy node id holding a slash", "MDExOlB1bGxSZXF1/ZXN0MTIz", "", ""),
		Entry("an id not in canonical case", demoRepoID+"/ghsa-2c3m-9v4x-q7rw", "", ""),
		Entry("no repository id", "/"+ghsa, "", ""),
		Entry("a repository id holding a slash", "MDEw/T1JlcG8="+"/"+ghsa, "", ""),
	)
})

var _ = Describe("recognizing an advisory", func() {
	var (
		p  *github.Provider
		gh forge.Host
		gl forge.Host
	)

	BeforeEach(func() {
		p = github.New()
		gh = forge.Host{Name: "github.com", Provider: "github", Web: "https://github.com"}
		gl = forge.Host{Name: "gitlab.example.test", Provider: "gitlab", Web: "https://gitlab.example.test"}
	})

	DescribeTable("Recognize",
		func(s string, want forge.ThreadRef) {
			got, ok := p.Recognize(s, []forge.Host{gl, gh})

			Expect(got).To(Equal(want), "ref %q", s)
			Expect(ok).To(Equal(want != forge.ThreadRef{}), "ref %q", s)
		},
		Entry("its URL", "https://github.com/octo/demo/security/advisories/"+ghsa, advisoryRef()),
		Entry("its URL with a page after the id", "https://github.com/octo/demo/security/advisories/"+ghsa+"/edit",
			advisoryRef()),
		Entry("its URL with the id in lower case", "https://github.com/octo/demo/security/advisories/ghsa-2c3m-9v4x-q7rw",
			advisoryRef()),
		Entry("OWNER/REPO#GHSA-ID in lower case", "octo/demo#ghsa-2c3m-9v4x-q7rw", advisoryRef()),
		Entry("OWNER/REPO#GHSA-ID", "octo/demo#"+ghsa, advisoryRef()),
		Entry("OWNER/REPO#N, as today", "octo/demo#7", forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Number: 7}),
		Entry("an organisation's page", "https://github.com/orgs/octo/security/advisories/"+ghsa, forge.ThreadRef{}),
		Entry("the global advisory page", "https://github.com/advisories/"+ghsa, forge.ThreadRef{}),
		Entry("the private fork's name", "octo/demo-ghsa-2c3m-9v4x-q7rw", forge.ThreadRef{}),
		Entry("an id one character short", "octo/demo#GHSA-2c3m-9v4x-q7r", forge.ThreadRef{}),
		Entry("an id with a letter outside the alphabet", "octo/demo#GHSA-2c3m-9v4x-q7ra", forge.ThreadRef{}),
		Entry("a bare id", ghsa, forge.ThreadRef{}),
		Entry("the URL's words in another case", "https://github.com/octo/demo/Security/Advisories/"+ghsa,
			forge.ThreadRef{}),
		Entry("the URL with no id", "https://github.com/octo/demo/security/advisories/", forge.ThreadRef{}),
		Entry("the short form with owner orgs", "orgs/demo#"+ghsa, forge.ThreadRef{}),
		Entry("the short form with a long s in its id", "octo/demo#ghſa-2c3m-9v4x-q7rw", forge.ThreadRef{}),
	)

	It("does not read an advisory's URL on an Enterprise host", func() {
		ghe := forge.Host{Name: "ghe.example", Provider: "github", Web: "https://ghe.example"}

		_, ok := p.Recognize("https://ghe.example/octo/demo/security/advisories/"+ghsa, []forge.Host{gh, ghe})

		Expect(ok).To(BeFalse())
	})

	It("does not read the short form when github.com is not a host", func() {
		_, ok := p.Recognize("octo/demo#"+ghsa, []forge.Host{gl})

		Expect(ok).To(BeFalse())
	})

	DescribeTable("ValidRef",
		func(mutate func(*forge.ThreadRef), want bool) {
			ref := advisoryRef()
			mutate(&ref)
			Expect(p.ValidRef(ref)).To(Equal(want), "ref %+v", ref)
		},
		Entry("the advisory", func(*forge.ThreadRef) {}, true),
		Entry("with a number", func(r *forge.ThreadRef) { r.Number = 1 }, false),
		Entry("with its id in lower case", func(r *forge.ThreadRef) { r.Ident = "ghsa-2c3m-9v4x-q7rw" }, false),
		Entry("with no repository", func(r *forge.ThreadRef) { r.Repo = "" }, false),
		Entry("with a path of three segments", func(r *forge.ThreadRef) { r.Repo = "octo/demo/x" }, false),
		Entry("with no id", func(r *forge.ThreadRef) { r.Ident = "" }, false),
		Entry("on github.com in another case", func(r *forge.ThreadRef) { r.Host = "GitHub.com" }, true),
		Entry("on an Enterprise host", func(r *forge.ThreadRef) { r.Host = "ghe.example" }, false),
		Entry("with no host", func(r *forge.ThreadRef) { r.Host = "" }, false),
	)

	It("keeps the numbered rule in the empty space", func() {
		Expect(p.ValidRef(forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Number: 7})).To(BeTrue())
		Expect(p.ValidRef(forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Ident: ghsa})).To(BeFalse())
		Expect(github.ValidRef("octo/demo", 0)).To(BeFalse())
	})
})

var _ = Describe("Client.Resolve of an advisory", func() {
	var (
		server   *fakeGitHub
		client   *github.Client
		advisory map[string]any
	)

	BeforeEach(func() {
		advisory = fixture("advisory.json")
		server = newFakeGitHub(repositoryResponder("Octo-Reporter", demoRepository()))
		server.serveREST(advisoryREST, advisory)
		client = newClient(server)
	})

	// noMarker asserts that err's text holds none of the fixture's marker
	// strings.
	noMarker := func(err error) {
		GinkgoHelper()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring(advisoryMarks))
	}

	It("reads it with one query and one GET, and gives its detection", func(ctx SpecContext) {
		got, err := client.Resolve(ctx, advisoryRef())

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(forge.Detection{
			Ref:            advisoryRef(),
			NodeID:         advisoryNode,
			RepoID:         demoRepoID,
			Kind:           forge.Advisory,
			State:          "DRAFT",
			UpdatedAt:      time.Date(2026, 12, 3, 11, 30, 0, 0, time.UTC),
			CreatedAt:      time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
			ViewerIsAuthor: true,
			ForkRepoID:     "R_kgDOfork",
		}))
		Expect(fmt.Sprintf("%+v", got)).NotTo(ContainSubstring(advisoryMarks))
		Expect(server.received()).To(HaveLen(1))
		Expect(server.received()[0].Query).To(ContainSubstring("viewer { login }"))
		Expect(server.received()[0].Query).To(ContainSubstring("repository(owner: $owner, name: $name) { id nameWithOwner url }"))
		Expect(server.restRequests()).To(Equal([]string{advisoryREST}))
		Expect(server.restHeaderList()[0]).NotTo(HaveKey("If-None-Match"))
		Expect(server.restHeaderList()[0].Get("X-Github-Api-Version")).To(Equal("2022-11-28"))
	})

	DescribeTable("maps each of GitHub's states to the declared one",
		func(ctx SpecContext, state, want string) {
			advisory["state"] = state

			got, err := client.Resolve(ctx, advisoryRef())

			Expect(err).NotTo(HaveOccurred())
			Expect(got.State).To(Equal(want))
		},
		Entry("triage", "triage", "TRIAGE"),
		Entry("draft", "draft", "DRAFT"),
		Entry("published", "published", "PUBLISHED"),
		Entry("closed", "closed", "CLOSED"),
		Entry("withdrawn", "withdrawn", "WITHDRAWN"),
	)

	It("says the account did not write one another account created", func(ctx SpecContext) {
		object(advisory, "author")["login"] = "someone-else"

		got, err := client.Resolve(ctx, advisoryRef())

		Expect(err).NotTo(HaveOccurred())
		Expect(got.ViewerIsAuthor).To(BeFalse())
	})

	It("gives no fork when the advisory has none, and no author when it names none", func(ctx SpecContext) {
		advisory["private_fork"] = nil
		advisory["author"] = nil

		got, err := client.Resolve(ctx, advisoryRef())

		Expect(err).NotTo(HaveOccurred())
		Expect(got.ForkRepoID).To(BeEmpty())
		Expect(got.ViewerIsAuthor).To(BeFalse())
	})

	It("accepts the id GitHub gives in another case", func(ctx SpecContext) {
		advisory["ghsa_id"] = "ghsa-2c3m-9v4x-q7rw"

		got, err := client.Resolve(ctx, advisoryRef())

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Ref.Ident).To(Equal(ghsa))
	})

	DescribeTable("refuses an answer outside what GitHub gives as malformed",
		func(ctx SpecContext, mutate func(map[string]any)) {
			mutate(advisory)

			_, err := client.Resolve(ctx, advisoryRef())

			Expect(err).To(MatchError(forge.ErrMalformed))
			noMarker(err)
		},
		Entry("another advisory's id", func(a map[string]any) { a["ghsa_id"] = "GHSA-cfgh-jmpq-rvwx" }),
		Entry("a state GitHub has not", func(a map[string]any) { a["state"] = "embargoed" }),
		Entry("a state in capitals", func(a map[string]any) { a["state"] = "DRAFT" }),
		Entry("no id", func(a map[string]any) { delete(a, "ghsa_id") }),
		Entry("no creation time", func(a map[string]any) { delete(a, "created_at") }),
		Entry("no update time", func(a map[string]any) { delete(a, "updated_at") }),
		Entry("a field of another type", func(a map[string]any) { a["comments"] = "MARKER-COMMENTS" }),
	)

	It("reports the advisory's 404 as not found, after the query", func(ctx SpecContext) {
		server.failREST(advisoryREST, http.StatusNotFound)

		_, err := client.Resolve(ctx, advisoryRef())

		Expect(err).To(MatchError(forge.ErrNotFound))
		noMarker(err)
		Expect(server.restRequests()).To(HaveLen(1))
	})

	It("reports a 403 by its status", func(ctx SpecContext) {
		server.failREST(advisoryREST, http.StatusForbidden)

		_, err := client.Resolve(ctx, advisoryRef())

		Expect(err).To(MatchError(ContainSubstring("status 403")))
		Expect(err).NotTo(MatchError(forge.ErrNotFound))
		noMarker(err)
	})

	It("reports a null repository as not found, without the GET", func(ctx SpecContext) {
		server = newFakeGitHub(repositoryResponder("octo-reporter", nil))
		server.serveREST(advisoryREST, advisory)
		client = newClient(server)

		_, err := client.Resolve(ctx, advisoryRef())

		Expect(err).To(MatchError(forge.ErrNotFound))
		Expect(server.restRequests()).To(BeEmpty())
	})

	It("refuses a repository GitHub names in a form no repository has, without the GET", func(ctx SpecContext) {
		repo := demoRepository()
		repo["nameWithOwner"] = "octo/demo/../x"
		server = newFakeGitHub(repositoryResponder("octo-reporter", repo))
		client = newClient(server)

		_, err := client.Resolve(ctx, advisoryRef())

		Expect(err).To(MatchError(forge.ErrMalformed))
		Expect(server.restRequests()).To(BeEmpty())
	})

	It("refuses an id not in canonical case without a request", func(ctx SpecContext) {
		ref := advisoryRef()
		ref.Ident = "ghsa-2c3m-9v4x-q7rw"

		_, err := client.Resolve(ctx, ref)

		Expect(err).To(HaveOccurred())
		Expect(server.received()).To(BeEmpty())
		Expect(server.restRequests()).To(BeEmpty())
	})
})

var _ = Describe("Client.Detect with an advisory's composite id", func() {
	It("sends no composite id to GraphQL, defers the advisory, and asks for the rest as today", func(ctx SpecContext) {
		server := newFakeGitHub(detectResponder(nil))
		client := newClient(server)
		_, _, err := client.Detect(ctx, []string{"PR_a"})
		Expect(err).NotTo(HaveOccurred())
		today := server.received()[0]

		got, budget, err := client.Detect(ctx, []string{"PR_a", advisoryNode})

		Expect(err).NotTo(HaveOccurred())
		reqs := server.received()
		Expect(reqs).To(HaveLen(2))
		Expect(reqs[1]).To(Equal(today))
		Expect(got).To(HaveLen(2))
		Expect(got[0].NodeID).To(Equal("PR_a"))
		Expect(got[0].Err).NotTo(HaveOccurred())
		Expect(got[0].Kind).To(Equal(forge.Change))
		Expect(got[1].NodeID).To(Equal(advisoryNode))
		Expect(got[1].Err).To(MatchError(forge.ErrDeferred))
		Expect(budget.Remaining).To(Equal(4321))
		Expect(server.restRequests()).To(BeEmpty())
	})

	It("keeps input order around the advisories", func(ctx SpecContext) {
		server := newFakeGitHub(detectResponder(nil))
		client := newClient(server)

		got, _, err := client.Detect(ctx, []string{advisoryNode, "PR_a", demoRepoID + "/GHSA-cfgh-jmpq-rvwx", "PR_b"})

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(HaveExactElements(
			HaveField("NodeID", advisoryNode), HaveField("NodeID", "PR_a"),
			HaveField("NodeID", demoRepoID+"/GHSA-cfgh-jmpq-rvwx"), HaveField("NodeID", "PR_b")))
		Expect(server.received()[0].Variables).To(Equal(map[string]any{"id0": "PR_a", "id1": "PR_b"}))
	})

	It("makes no request when every id is an advisory's", func(ctx SpecContext) {
		server := newFakeGitHub(detectResponder(nil))
		client := newClient(server)

		got, _, err := client.Detect(ctx, []string{advisoryNode})

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(HaveExactElements(SatisfyAll(
			HaveField("NodeID", advisoryNode), HaveField("Err", MatchError(forge.ErrDeferred)))))
		Expect(server.received()).To(BeEmpty())
		Expect(server.restRequests()).To(BeEmpty())
	})
})
