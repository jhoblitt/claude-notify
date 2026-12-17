package github_test

import (
	"maps"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// createdRef is the thread the specs below resolve.
var createdRef = forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 7}

var _ = Describe("when a thread was created", func() {
	withCreated := func(node map[string]any, at any) map[string]any {
		out := maps.Clone(node)
		out["createdAt"] = at
		return out
	}

	It("is reported by Resolve for a pull request and an issue", func(ctx SpecContext) {
		for _, node := range []map[string]any{pullRequestNode("PR_kw"), issueNode("I_kw")} {
			server := newFakeGitHub(resolveResponder(withCreated(node, "2026-12-01T09:51:00Z")))

			got, err := newClient(server).Resolve(ctx, createdRef)

			Expect(err).NotTo(HaveOccurred())
			Expect(got.CreatedAt).To(Equal(time.Date(2026, 12, 1, 9, 51, 0, 0, time.UTC)))
			Expect(server.received()[0].Query).To(ContainSubstring("createdAt"))
		}
	})

	It("is left unknown when the answer holds none", func(ctx SpecContext) {
		server := newFakeGitHub(resolveResponder(pullRequestNode("PR_kw")))

		got, err := newClient(server).Resolve(ctx, createdRef)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.CreatedAt).To(BeZero())
	})

	It("refuses a creation time that is not a time as malformed", func(ctx SpecContext) {
		server := newFakeGitHub(resolveResponder(withCreated(pullRequestNode("PR_kw"), "yesterday")))

		_, err := newClient(server).Resolve(ctx, createdRef)

		Expect(err).To(MatchError(forge.ErrMalformed))
	})

	It("is not asked for by the sweep's detection query", func(ctx SpecContext) {
		server := newFakeGitHub(detectResponder(nil))

		_, _, err := newClient(server).Detect(ctx, []string{"PR_a"})

		Expect(err).NotTo(HaveOccurred())
		Expect(server.received()).To(HaveLen(1))
		Expect(server.received()[0].Query).NotTo(ContainSubstring("createdAt"))
	})
})
