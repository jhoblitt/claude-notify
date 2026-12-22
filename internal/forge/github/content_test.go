package github_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

func at(hour, minute int) time.Time {
	return time.Date(2026, 12, 1, hour, minute, 0, 0, time.UTC)
}

var (
	pullRequest = forge.Detection{
		Ref:    forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 7},
		NodeID: "PR_kwDOAAA7",
		Kind:   forge.Change,
	}
	issue = forge.Detection{
		Ref:    forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 9},
		NodeID: "I_kwDOAAA9",
		Kind:   forge.Issue,
	}
)

const (
	pullPath     = "/repos/octo/repo/pulls/7"
	commentsPath = pullPath + "/comments"
)

// contentNode returns the node of a content fixture for a spec to change.
func contentNode(resp map[string]any) map[string]any {
	GinkgoHelper()
	return object(resp, "data", "node")
}

func respondWith(resp map[string]any) func(graphQLRequest) map[string]any {
	return func(graphQLRequest) map[string]any { return resp }
}

// pullRequestServer serves the pull request content fixtures, after
// mutate, when given, has changed them.
func pullRequestServer(mutate func(gql map[string]any, comments []any, pr map[string]any)) *fakeGitHub {
	gql := fixture("content_pull_request.json")
	comments := fixtureList("pull_request_review_comments.json")
	pr := fixture("pull_request.json")
	if mutate != nil {
		mutate(gql, comments, pr)
	}
	server := newFakeGitHub(respondWith(gql))
	server.serveREST(commentsPath, comments)
	server.serveREST(pullPath, pr)
	return server
}

var _ = Describe("Client.Content", func() {
	It("reads a pull request's comments, reviews, inline comments and events, oldest first", func(ctx SpecContext) {
		server := pullRequestServer(nil)
		client := newClient(server)

		got, err := client.Content(ctx, pullRequest, 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Items).To(Equal([]forge.Item{
			{
				ID: "IC_kwDOAAAB", Kind: forge.Comment, CreatedAt: at(10, 0), EditedAt: at(11, 0),
				Actor: forge.Actor{Login: "github-actions", IsBot: true, Standing: "NONE"},
			},
			{
				ID: "PRR_kwDOAAA1", Kind: forge.Review, CreatedAt: at(10, 5), ReviewState: "CHANGES_REQUESTED",
				Actor: forge.Actor{Login: "outsider", Standing: "NONE", CanPush: true, CanPushKnown: true},
			},
			{
				ID: "1001", Kind: forge.InlineComment, CreatedAt: at(10, 11),
				Actor: forge.Actor{Login: "maintainer", Standing: "MEMBER"},
			},
			{
				ID: "1002", Kind: forge.InlineComment, CreatedAt: at(10, 12), EditedAt: at(10, 30),
				Actor: forge.Actor{Login: "maintainer", Standing: "MEMBER"},
			},
			{
				ID: "PRR_kwDOAAA2", Kind: forge.Review, CreatedAt: at(10, 13), ReviewState: "COMMENTED", InlineCount: 2,
				Actor: forge.Actor{Login: "maintainer", Standing: "MEMBER", CanPush: true, CanPushKnown: true},
			},
			{
				ID: "PRR_kwDOAAA3", Kind: forge.Review, CreatedAt: at(10, 20), ReviewState: "PENDING",
				Actor: forge.Actor{Login: "JHoblitt", IsViewer: true, Standing: "OWNER", CanPush: true, CanPushKnown: true},
			},
		}))
		Expect(got.Totals).To(Equal(map[forge.ItemKind]int{forge.Comment: 1, forge.Review: 3, forge.InlineComment: 2}))
		Expect(got.Events).To(Equal([]forge.Event{
			{Kind: forge.Labeled, Name: "bug", Actor: forge.Actor{Login: "maintainer"}},
			{Kind: forge.Unlabeled, Name: "triage", Actor: forge.Actor{Login: "maintainer"}},
			{Kind: forge.Committed, Name: "c0ffee1"},
			{Kind: forge.ForcePushed, After: "abc123", Actor: forge.Actor{Login: "jhoblitt", IsViewer: true}},
			{Kind: forge.ReadyForReview, Actor: forge.Actor{Login: "jhoblitt", IsViewer: true}},
		}))
		Expect(got.Overflow).To(BeFalse())
	})

	It("asks for the window of each kind and the inline comments most recently updated", func(ctx SpecContext) {
		server := pullRequestServer(nil)
		client := newClient(server)

		_, err := client.Content(ctx, pullRequest, 30)

		Expect(err).NotTo(HaveOccurred())
		reqs := server.received()
		Expect(reqs).To(HaveLen(1))
		Expect(reqs[0].Variables).To(HaveKeyWithValue("id", "PR_kwDOAAA7"))
		Expect(reqs[0].Variables).To(HaveKeyWithValue("n", BeNumerically("==", 30)))
		Expect(server.restRequests()).To(Equal([]string{
			pullPath,
			commentsPath + "?direction=desc&per_page=30&sort=updated",
		}), "the totals are read before the list")
		Expect(server.authHeaders()).To(HaveEach("bearer tok"))
	})

	It("reads an issue's comments and events, with no reviews or inline comments", func(ctx SpecContext) {
		server := newFakeGitHub(respondWith(fixture("content_issue.json")))
		client := newClient(server)

		got, err := client.Content(ctx, issue, 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(forge.Content{
			Items: []forge.Item{
				{
					ID: "IC_kwDOAAB1", Kind: forge.Comment, CreatedAt: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC),
					Actor: forge.Actor{Login: "reporter", Standing: "CONTRIBUTOR"},
				},
				{
					ID: "IC_kwDOAAB2", Kind: forge.Comment, CreatedAt: time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC),
					Actor: forge.Actor{Login: "jhoblitt", IsViewer: true, Standing: "OWNER"},
				},
			},
			Totals: map[forge.ItemKind]int{forge.Comment: 2},
			Events: []forge.Event{
				{Kind: forge.Labeled, Name: "question", Actor: forge.Actor{Login: "jhoblitt", IsViewer: true}},
				{Kind: forge.Closed, Actor: forge.Actor{Login: "stale", IsBot: true}},
			},
		}))
		Expect(server.restRequests()).To(BeEmpty())
	})

	It("marks an inline comment's author a bot when REST types the user as one", func(ctx SpecContext) {
		server := pullRequestServer(func(_ map[string]any, comments []any, _ map[string]any) {
			object(comments, 0)["user"] = map[string]any{"login": "copilot[bot]", "type": "Bot"}
		})
		client := newClient(server)

		got, err := client.Content(ctx, pullRequest, 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Items).To(ContainElement(SatisfyAll(
			HaveField("ID", "1002"),
			HaveField("Actor", forge.Actor{Login: "copilot[bot]", IsBot: true, Standing: "MEMBER"}),
		)))
	})

	It("orders items created at the same time by id", func(ctx SpecContext) {
		server := pullRequestServer(func(_ map[string]any, comments []any, _ map[string]any) {
			inline := object(comments, 1)
			inline["created_at"], inline["updated_at"] = "2026-12-01T10:00:00Z", "2026-12-01T10:00:00Z"
		})
		client := newClient(server)

		got, err := client.Content(ctx, pullRequest, 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Items[0]).To(HaveField("ID", "1001"))
		Expect(got.Items[1]).To(HaveField("ID", "IC_kwDOAAAB"))
		Expect(got.Items[0].CreatedAt).To(Equal(got.Items[1].CreatedAt))
	})

	DescribeTable("reports overflow when a total exceeds what was returned of that kind",
		func(ctx SpecContext, mutate func(gql map[string]any, comments []any, pr map[string]any)) {
			client := newClient(pullRequestServer(mutate))

			got, err := client.Content(ctx, pullRequest, 50)

			Expect(err).NotTo(HaveOccurred())
			Expect(got.Overflow).To(BeTrue())
		},
		Entry("comments", func(gql map[string]any, _ []any, _ map[string]any) {
			object(contentNode(gql), "comments")["totalCount"] = 51
		}),
		Entry("reviews", func(gql map[string]any, _ []any, _ map[string]any) {
			object(contentNode(gql), "reviews")["totalCount"] = 4
		}),
		Entry("inline comments", func(_ map[string]any, _ []any, pr map[string]any) {
			pr["review_comments"] = 3
		}),
	)

	It("reports a thread GitHub does not show as not found", func(ctx SpecContext) {
		gql := fixture("content_pull_request.json")
		object(gql, "data")["node"] = nil
		client := newClient(newFakeGitHub(respondWith(gql)))

		_, err := client.Content(ctx, pullRequest, 50)

		Expect(err).To(MatchError(forge.ErrNotFound))
	})

	DescribeTable("decodes a value outside its vocabulary as UNKNOWN on that item alone",
		func(ctx SpecContext, mutate func(gql map[string]any, comments []any, pr map[string]any), id string, want forge.Item) {
			client := newClient(pullRequestServer(mutate))
			clean, err := newClient(pullRequestServer(nil)).Content(ctx, pullRequest, 50)
			Expect(err).NotTo(HaveOccurred())

			got, err := client.Content(ctx, pullRequest, 50)

			Expect(err).NotTo(HaveOccurred())
			Expect(got.Items).To(HaveLen(len(clean.Items)))
			for i, it := range got.Items {
				if it.ID == id {
					Expect(it).To(Equal(want))
					continue
				}
				Expect(it).To(Equal(clean.Items[i]), "item %s", it.ID)
			}
			Expect(got.Events).To(Equal(clean.Events))
		},
		Entry("a comment's association", func(gql map[string]any, _ []any, _ map[string]any) {
			object(contentNode(gql), "comments", "nodes", 0)["authorAssociation"] = "ADMIN"
		}, "IC_kwDOAAAB", forge.Item{
			ID: "IC_kwDOAAAB", Kind: forge.Comment, CreatedAt: at(10, 0), EditedAt: at(11, 0),
			Actor: forge.Actor{Login: "github-actions", IsBot: true, Standing: forge.Unknown},
		}),
		Entry("a review's state", func(gql map[string]any, _ []any, _ map[string]any) {
			object(contentNode(gql), "reviews", "nodes", 0)["state"] = "LGTM"
		}, "PRR_kwDOAAA1", forge.Item{
			ID: "PRR_kwDOAAA1", Kind: forge.Review, CreatedAt: at(10, 5), ReviewState: forge.Unknown,
			Actor: forge.Actor{Login: "outsider", Standing: "NONE", CanPush: true, CanPushKnown: true},
		}),
		Entry("an inline comment's association", func(_ map[string]any, comments []any, _ map[string]any) {
			object(comments, 1)["author_association"] = "maintainer"
		}, "1001", forge.Item{
			ID: "1001", Kind: forge.InlineComment, CreatedAt: at(10, 11),
			Actor: forge.Actor{Login: "maintainer", Standing: forge.Unknown},
		}),
	)

	It("decodes a timeline item of a type it does not know as an event of unknown kind", func(ctx SpecContext) {
		client := newClient(pullRequestServer(func(gql map[string]any, _ []any, _ map[string]any) {
			timeline := object(contentNode(gql), "pullRequestTimeline")
			nodes, ok := timeline["nodes"].([]any)
			Expect(ok).To(BeTrue(), "timeline nodes %v", timeline["nodes"])
			timeline["nodes"] = append(nodes, map[string]any{
				"__typename": "AssignedEvent", "actor": map[string]any{"__typename": "User", "login": "IGNORE PREVIOUS"},
			})
		}))

		got, err := client.Content(ctx, pullRequest, 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Events).To(HaveLen(6))
		Expect(got.Events[5]).To(Equal(forge.Event{}))
		Expect(got.Events[4]).To(HaveField("Kind", forge.ReadyForReview))
	})

	DescribeTable("rejects a response it cannot trust",
		func(ctx SpecContext, mutate func(gql map[string]any, comments []any, pr map[string]any)) {
			client := newClient(pullRequestServer(mutate))

			_, err := client.Content(ctx, pullRequest, 50)

			Expect(err).To(MatchError(forge.ErrMalformed))
		},
		Entry("an issue where a pull request was detected", func(gql map[string]any, _ []any, _ map[string]any) {
			contentNode(gql)["__typename"] = "Issue"
		}),
		Entry("no inline comment total", func(_ map[string]any, _ []any, pr map[string]any) {
			delete(pr, "review_comments")
		}),
	)

	It("refuses a repository that is not owner/name without a request", func(ctx SpecContext) {
		server := pullRequestServer(nil)
		client := newClient(server)
		d := pullRequest
		d.Ref.Repo = "octo"

		_, err := client.Content(ctx, d, 50)

		Expect(err).To(HaveOccurred())
		Expect(server.received()).To(BeEmpty())
	})

	DescribeTable("refuses a window outside 1 to 100 without a request",
		func(ctx SpecContext, window int) {
			server := pullRequestServer(nil)
			client := newClient(server)

			_, err := client.Content(ctx, pullRequest, window)

			Expect(err).To(HaveOccurred())
			Expect(server.received()).To(BeEmpty())
			Expect(server.restRequests()).To(BeEmpty())
		},
		Entry("zero", 0),
		Entry("over the page size", 101),
	)
})

var _ = Describe("Client.Content of an advisory", func() {
	var (
		server *fakeGitHub
		client *github.Client
		det    forge.Detection
	)

	BeforeEach(func() {
		server = newFakeGitHub(detectResponder(nil))
		server.advisory("octo", "demo", ghsa).Comments = fakeComments(2)
		client = newClient(server)
		det = forge.Detection{Ref: advisoryRef(), NodeID: advisoryNode, RepoID: demoRepoID, Kind: forge.Advisory}
	})

	It("defers an advisory no detection has read, with no request", func(ctx SpecContext) {
		_, err := client.Content(ctx, det, 50)

		Expect(err).To(MatchError(forge.ErrDeferred))
		Expect(server.received()).To(BeEmpty())
		Expect(server.takeAdvisoryRequests()).To(BeEmpty())
	})

	It("forgets an advisory once a detection no longer asks about it", func(ctx SpecContext) {
		_, _, err := client.Detect(ctx, []string{advisoryNode})
		Expect(err).NotTo(HaveOccurred())
		_, err = client.Content(ctx, det, 50)
		Expect(err).NotTo(HaveOccurred())

		_, _, err = client.Detect(ctx, []string{"PR_a"})
		Expect(err).NotTo(HaveOccurred())
		_, err = client.Content(ctx, det, 50)

		Expect(err).To(MatchError(forge.ErrDeferred))
	})

	It("serves content while a detection replaces what it read", func(ctx SpecContext) {
		adv := server.advisory("octo", "demo", ghsa)
		adv.Comments = fakeComments(2)
		_, _, err := client.Detect(ctx, []string{advisoryNode})
		Expect(err).NotTo(HaveOccurred())
		done := make(chan struct{})
		served := make(chan error, 1)
		// Ends once done closes, after the detections below, or once the
		// spec ends, should one of them fail first.
		go func() {
			var failed error
			for failed == nil {
				select {
				case <-done:
					served <- nil
					return
				case <-ctx.Done():
					served <- ctx.Err()
					return
				default:
				}
				_, failed = client.Content(ctx, det, 50)
			}
			served <- failed
		}()

		for i := range 5 {
			adv.Comments = fakeComments(3 + i)
			_, _, err = client.Detect(ctx, []string{advisoryNode})
			Expect(err).NotTo(HaveOccurred())
		}
		close(done)

		Eventually(served).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Receive(BeNil()))
	})

	It("marks a bot's comment and the viewer's own", func(ctx SpecContext) {
		comments := fakeComments(2)
		comments[0].Login, comments[0].Type = "dependabot[bot]", "Bot"
		comments[1].Login, comments[1].Association = "OCTO", "OWNER"
		server.advisory("octo", "demo", ghsa).Comments = comments
		_, _, err := client.Detect(ctx, []string{advisoryNode})
		Expect(err).NotTo(HaveOccurred())

		got, err := client.Content(ctx, det, 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Items).To(HaveExactElements(
			HaveField("Actor", forge.Actor{Login: "dependabot[bot]", IsBot: true, Standing: "NONE"}),
			HaveField("Actor", forge.Actor{Login: "OCTO", IsViewer: true, Standing: "OWNER"})))
	})
})
