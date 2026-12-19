package gitlab_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

var (
	fragmentDefinition = regexp.MustCompile(`fragment (\w+) on `)
	fragmentSpread     = regexp.MustCompile(`\.\.\.(\w+)`)
)

var _ = Describe("a node id", func() {
	DescribeTable("names a merge request or an issue of a project",
		func(id string, project int64, space string, iid int) {
			p, s, n, ok := gitlab.ParseNodeID(id)
			Expect(ok).To(BeTrue())
			Expect([]any{p, s, n}).To(Equal([]any{project, space, iid}))
			Expect(gitlab.NodeID(space, project, iid)).To(Equal(id))
		},
		Entry("a merge request", "gid://gitlab/Project/1/merge_requests/2", int64(1), gitlab.Space, 2),
		Entry("an issue", "gid://gitlab/Project/7/issues/3", int64(7), gitlab.IssueSpace, 3),
		Entry("the largest numbers", "gid://gitlab/Project/999999999999999999/issues/2147483647",
			int64(999999999999999999), gitlab.IssueSpace, 2147483647),
	)

	DescribeTable("is foreign in any other shape",
		func(id string) {
			_, _, _, ok := gitlab.ParseNodeID(id)
			Expect(ok).To(BeFalse())
		},
		Entry("a singular segment", "gid://gitlab/Project/1/merge_request/1"),
		Entry("issue zero", "gid://gitlab/Project/1/issues/0"),
		Entry("a leading zero in the number", "gid://gitlab/Project/1/issues/01"),
		Entry("a leading zero in the project", "gid://gitlab/Project/01/issues/1"),
		Entry("another case", "gid://gitlab/Project/1/Issues/1"),
		Entry("a 19-digit project", "gid://gitlab/Project/1234567890123456789/issues/1"),
		Entry("a number beyond 32 bits", "gid://gitlab/Project/1/issues/2147483648"),
		Entry("an issue's own global id", "gid://gitlab/Issue/5"),
		Entry("a trailing slash", "gid://gitlab/Project/1/issues/1/"),
		Entry("a work item", "gid://gitlab/Project/1/work_items/1"),
	)
})

var _ = Describe("a batch", func() {
	var w *world

	BeforeEach(func() { w = newWorld() })

	It("holds one number space, and defines exactly the fragment its aliases use", func(ctx SpecContext) {
		var ids []string
		for p := range int64(2) {
			ids = append(ids,
				w.add(fmt.Sprintf("p/%d", p+1), &mergeRequest{Project: p + 1, IID: 1, Head: head}),
				issueID(p+1, 1),
				w.add(fmt.Sprintf("p/%d", p+1), &mergeRequest{Project: p + 1, IID: 2, Head: head}),
				issueID(p+1, 2),
			)
		}

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		Expect(ds).To(HaveLen(len(ids)))
		for i, d := range ds {
			Expect(d.NodeID).To(Equal(ids[i]))
			if strings.Contains(ids[i], "/merge_requests/") {
				Expect(d.Err).NotTo(HaveOccurred())
			}
		}
		Expect(w.seen()).NotTo(BeEmpty())
		for _, c := range w.seen() {
			Expect(strings.Contains(c.Document, "mergeRequests(") && strings.Contains(c.Document, "issues(")).
				To(BeFalse(), "a document holding both connections")
			var defined, used []string
			for _, m := range fragmentDefinition.FindAllStringSubmatch(c.Document, -1) {
				defined = append(defined, m[1])
			}
			for _, m := range fragmentSpread.FindAllStringSubmatch(c.Document, -1) {
				used = append(used, m[1])
			}
			Expect(defined).To(HaveLen(1))
			Expect(slices.Compact(used)).To(Equal(defined))
		}
	})
})

var _ = Describe("an issue id", func() {
	var w *world

	BeforeEach(func() { w = newWorld() })

	It("is not shown by Detect, and nothing is sent for it", func(ctx SpecContext) {
		ids := []string{issueID(1, 1), issueID(2, 3)}

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		Expect(ds).To(HaveLen(2))
		for i, d := range ds {
			Expect(d.NodeID).To(Equal(ids[i]))
			Expect(d.Err).To(MatchError(forge.ErrNotFound))
			Expect(d.Err).To(MatchError("the issue: not found"))
		}
		Expect(w.seen()).To(BeEmpty())
	})

	It("is not shown by Checks, which reads only the merge requests beside it", func(ctx SpecContext) {
		mr := w.add("p/1", &mergeRequest{Project: 1, IID: 1, Head: head})
		ds := []forge.Detection{{NodeID: issueID(1, 1)}, {NodeID: mr}, {NodeID: issueID(2, 1)}}

		res, err := w.client().Checks(ctx, ds)

		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(HaveLen(3))
		Expect(res[mr].Err).NotTo(HaveOccurred())
		for _, id := range []string{issueID(1, 1), issueID(2, 1)} {
			Expect(res[id].Err).To(MatchError(forge.ErrNotFound))
			Expect(res[id].Err).To(MatchError("the issue: not found"))
		}
		Expect(w.kinds()).To(Equal([]string{"checks"}))
		Expect(w.seen()[0].Variables).To(Equal(map[string]any{"p0": []any{"gid://gitlab/Project/1"}, "i0": []any{"1"}}))

		res, err = w.client().Checks(ctx, ds[:1])
		Expect(err).NotTo(HaveOccurred())
		Expect(res[issueID(1, 1)].Err).To(MatchError(forge.ErrNotFound))
		Expect(w.seen()).To(HaveLen(1))
	})

	It("is not shown by Content, and nothing is sent for it", func(ctx SpecContext) {
		_, err := w.client().Content(ctx, detectionOf(issueID(3, 58), "opened"), 50)

		Expect(err).To(MatchError(forge.ErrNotFound))
		Expect(w.seen()).To(BeEmpty())
	})
})
