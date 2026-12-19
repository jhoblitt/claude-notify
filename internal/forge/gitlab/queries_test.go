package gitlab_test

import (
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// mergeRequestQueries writes every document a merge request read sends,
// each under a heading naming it.
func mergeRequestQueries() string {
	docs := []struct{ name, doc string }{
		{"snapshot 1", gitlab.SnapshotQuery(1)},
		{"snapshot 2", gitlab.SnapshotQuery(2)},
		{"checks 1", gitlab.ChecksQuery(1)},
		{"checks 2", gitlab.ChecksQuery(2)},
		{"checks 3", gitlab.ChecksQuery(3)},
		{"resolve", gitlab.ResolveQuery},
		{"content", gitlab.ContentQuery},
		{"labels", gitlab.LabelsPageQuery},
		{"approvers", gitlab.ApproversPageQuery},
	}
	var b strings.Builder
	for _, d := range docs {
		b.WriteString("=== " + d.name + "\n" + d.doc + "\n")
	}
	return b.String()
}

// issueQueries writes every document an issue read sends, each under a
// heading naming it.
func issueQueries() string {
	docs := []struct{ name, doc string }{
		{"snapshot 1", gitlab.IssueSnapshotQuery(1)},
		{"snapshot 2", gitlab.IssueSnapshotQuery(2)},
		{"snapshot 3", gitlab.IssueSnapshotQuery(3)},
		{"resolve", gitlab.IssueResolveQuery},
		{"content", gitlab.IssueContentQuery},
		{"labels", gitlab.IssueLabelsPageQuery},
	}
	var b strings.Builder
	for _, d := range docs {
		b.WriteString("=== " + d.name + "\n" + d.doc + "\n")
	}
	return b.String()
}

// recordedQueryText is the document of the read recorded at keys in the
// evidence file name, without the score it was asked for beside it.
func recordedQueryText(name string, keys ...string) string {
	GinkgoHelper()
	doc := as[string](recordedAt(name, append(keys, "query")...))
	return strings.Replace(doc, "  queryComplexity { score limit }\n", "", 1)
}

var _ = Describe("the issue documents", func() {
	It("are pinned byte for byte", func() {
		want, err := os.ReadFile("testdata/issue-queries.golden")
		Expect(err).NotTo(HaveOccurred())
		Expect(issueQueries()).To(Equal(string(want)))
		Expect(gitlab.IssueSnapshotAliases).To(Equal(3))
	})

	// The batch size rests on the scores the disposable GitLab gave these
	// exact texts, and the recorded answers were made to them.
	It("are the documents the disposable GitLab scored and answered", func() {
		Expect(gitlab.IssueSnapshotQuery(1)).To(Equal(recordedQueryText("i7-moved-deleted-unseen.json", "moved", "reads", "batch")))
		Expect(gitlab.IssueSnapshotQuery(2)).To(Equal(recordedQueryText("i5-query-complexity.json", "queries", "1", "response")))
		Expect(gitlab.IssueSnapshotQuery(3)).To(Equal(recordedQueryText("i5-query-complexity.json", "queries", "2", "response")))
		Expect(gitlab.IssueResolveQuery).To(Equal(recordedQueryText("i7-moved-deleted-unseen.json", "moved", "reads", "resolve")))
		Expect(gitlab.IssueResolveQuery).To(Equal(recordedQueryText("i5-query-complexity.json", "queries", "12", "response")))
		Expect(gitlab.IssueLabelsPageQuery).To(Equal(recordedQueryText("i8-not-there.json", "reads", "absent_label_page")))
		for _, read := range []string{"issue_1_last_3", "issue_1_last_100", "absent_9999_last_50"} {
			Expect(gitlab.IssueContentQuery).To(Equal(recordedQueryText("i5b-query-complexity.json", "client_content", read)), read)
		}
	})
})

var _ = Describe("the merge request documents", func() {
	// Their batch sizes rest on the scores the disposable GitLab gave these
	// exact texts.
	It("are pinned byte for byte", func() {
		want, err := os.ReadFile("testdata/merge-request-queries.golden")
		Expect(err).NotTo(HaveOccurred())
		Expect(mergeRequestQueries()).To(Equal(string(want)))
		Expect(gitlab.SnapshotAliases).To(Equal(2))
		Expect(gitlab.ChecksAliases).To(Equal(3))
	})
})
