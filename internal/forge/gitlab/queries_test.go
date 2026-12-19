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
