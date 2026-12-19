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

	// Three projects' merge requests take two batches, of two aliases and
	// of one; their issues, between them in the input, take one of three.
	It("holds one number space, defines exactly the fragment its aliases use, and leaves the merge request batches as they were",
		func(ctx SpecContext) {
			var ids, mrs []string
			for p := range int64(3) {
				path := fmt.Sprintf("p/%d", p+1)
				mr1 := w.add(path, &mergeRequest{Project: p + 1, IID: 1, Head: head})
				mr2 := w.add(path, &mergeRequest{Project: p + 1, IID: 2, Head: head})
				ids = append(ids,
					w.addIssue(path, &issue{Project: p + 1, IID: 1}), mr1,
					w.addIssue(path, &issue{Project: p + 1, IID: 2}), mr2,
				)
				mrs = append(mrs, mr1, mr2)
			}

			ds, _, err := w.client().Detect(ctx, ids)

			Expect(err).NotTo(HaveOccurred())
			Expect(ds).To(HaveLen(len(ids)))
			for i, d := range ds {
				Expect(d.NodeID).To(Equal(ids[i]))
				Expect(d.Err).NotTo(HaveOccurred())
			}
			mixed := w.seen()
			Expect(mixed).To(HaveLen(3))
			var mrCalls []call
			for _, c := range mixed {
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
				if strings.Contains(c.Document, "mergeRequests(") {
					mrCalls = append(mrCalls, c)
				}
			}

			_, _, err = w.client().Detect(ctx, mrs)

			Expect(err).NotTo(HaveOccurred())
			alone := w.seen()[len(mixed):]
			Expect(alone).To(HaveLen(2))
			Expect(mrCalls).To(HaveLen(len(alone)))
			for i := range alone {
				Expect(mrCalls[i].Document).To(Equal(alone[i].Document))
				Expect(mrCalls[i].Variables).To(Equal(alone[i].Variables))
			}
		})
})

var _ = Describe("an issue id", func() {
	var w *world

	BeforeEach(func() { w = newWorld() })

	It("is read by Detect through the issues connection, and not shown when the answer lacks it", func(ctx SpecContext) {
		ids := []string{issueID(1, 1), issueID(2, 3)}

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		Expect(ds).To(HaveLen(2))
		for i, d := range ds {
			Expect(d.NodeID).To(Equal(ids[i]))
			Expect(d.Err).To(MatchError(forge.ErrNotFound))
			Expect(d.Err).To(MatchError("the issue: not found"))
		}
		Expect(w.kinds()).To(Equal([]string{"snapshot"}))
		Expect(w.seen()[0].Document).To(ContainSubstring("issues(iids:"))
		Expect(w.seen()[0].Document).NotTo(ContainSubstring("mergeRequests("))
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

	It("is read by Content through the issues connection, and not shown when the answer lacks it", func(ctx SpecContext) {
		_, err := w.client().Content(ctx, issueDetectionOf(issueID(3, 58), "opened"), 50)

		Expect(err).To(MatchError(forge.ErrNotFound))
		Expect(err).To(MatchError("reading an issue's content: the issue: not found"))
		Expect(w.kinds()).To(Equal([]string{"content"}))
		Expect(w.seen()[0].Document).To(ContainSubstring("issues(iids:"))
		Expect(w.seen()[0].Document).NotTo(ContainSubstring("mergeRequests("))
	})
})
