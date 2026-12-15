package gitlab_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

func pageInfoOf(conn any) map[string]any {
	GinkgoHelper()
	return as[map[string]any](as[map[string]any](conn)["pageInfo"])
}

// A paging flag that says nothing must not end a list: what follows it
// would read as gone.
var _ = Describe("a paging flag left out", func() {
	var (
		w  *world
		mr *mergeRequest
		id string
	)

	BeforeEach(func() {
		w = newWorld()
		mr = &mergeRequest{Project: 1, IID: 7, Head: head}
		id = w.add("grp/app", mr)
	})

	It("fails a content read over 150 approvers rather than withdraw 50", func(ctx SpecContext) {
		mr.Approvers = approversOf(150)
		w.rewrite("content", func(d map[string]any) { delete(pageInfoOf(firstMR(d, "")["approvedBy"]), "hasNextPage") })

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).To(MatchError(forge.ErrMalformed))
		Expect(ct.ReviewsComplete).To(BeFalse())
		Expect(w.kinds()).NotTo(ContainElement("approvers"))
	})

	It("fails a detection over 150 labels rather than fingerprint the first hundred", func(ctx SpecContext) {
		mr.Labels = labelsOf(150)
		w.rewrite("snapshot", func(d map[string]any) { delete(pageInfoOf(firstMR(d, "a0")["labels"]), "hasNextPage") })

		ds, _, err := w.client().Detect(ctx, []string{id})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).To(MatchError(forge.ErrMalformed))
		Expect(ds[0].Fingerprint).To(BeEmpty())
	})

	It("fails a next page of labels with no cursor rather than read the first page again", func(ctx SpecContext) {
		mr.Labels = labelsOf(150)
		w.rewrite("snapshot", func(d map[string]any) { pageInfoOf(firstMR(d, "a0")["labels"])["endCursor"] = nil })

		ds, _, err := w.client().Detect(ctx, []string{id})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).To(MatchError(forge.ErrMalformed))
		Expect(w.kinds()).To(Equal([]string{"snapshot"}))
	})

	It("fails the checks of 101 jobs rather than claim the first hundred complete", func(ctx SpecContext) {
		mr.Pipeline = detached(head, "SUCCESS")
		for range 100 {
			mr.Jobs = append(mr.Jobs, job("j", "SUCCESS", false))
		}
		mr.JobsNext = true
		w.rewrite("checks", func(d map[string]any) {
			delete(pageInfoOf(as[map[string]any](firstMR(d, "a0")["headPipeline"])["jobs"]), "hasNextPage")
		})

		res, err := w.client().Checks(ctx, []forge.Detection{{NodeID: id}})

		Expect(err).NotTo(HaveOccurred())
		Expect(res[id].Err).To(MatchError(forge.ErrMalformed))
		Expect(res[id].Checks).To(BeEmpty())
	})

	It("fails a content read whose notes do not say whether an earlier one exists", func(ctx SpecContext) {
		mr.Comments = []map[string]any{note("gid://gitlab/Note/1", "bob", "2026-12-15T16:00:00Z")}
		w.rewrite("content", func(d map[string]any) { delete(pageInfoOf(firstMR(d, "")["notes"]), "hasPreviousPage") })

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).To(MatchError(forge.ErrMalformed))
		Expect(ct.Totals).To(BeNil())
	})

	It("fails a member search that does not say whether a later page follows", func(ctx SpecContext) {
		w.members["grp/sub/app"] = []map[string]any{member("alice", 40)}
		w.users["alice"] = user(false)
		w.rewrite("member", func(d map[string]any) {
			delete(pageInfoOf(as[map[string]any](d["project"])["projectMembers"]), "hasNextPage")
		})

		_, err := w.client().Member(ctx, "grp/sub/app", "alice")

		Expect(err).To(MatchError(forge.ErrMalformed))
	})
})

var _ = Describe("a value left out with consequences", func() {
	It("fails the content read of a bot's comment whose bot flag is left out, rather than read a known non-bot", func(ctx SpecContext) {
		w := newWorld()
		n := note("gid://gitlab/Note/1", "project_1_bot", "2026-12-15T16:00:00Z")
		n["maxAccessLevelOfAuthor"] = "Maintainer"
		delete(as[map[string]any](n["author"]), "bot")
		id := w.add("grp/app", &mergeRequest{Project: 1, IID: 7, Head: head, Comments: []map[string]any{n}})

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).To(MatchError(forge.ErrMalformed))
		Expect(ct.Items).To(BeEmpty())
	})

	DescribeTable("fails an alias's merge requests rather than find one gone or keep one of two",
		func(ctx SpecContext, edit func(mrs []any) []any) {
			w := newWorld()
			id := w.add("grp/app", &mergeRequest{Project: 1, IID: 7, Head: head})
			w.rewrite("snapshot", func(d map[string]any) {
				project := as[map[string]any](as[[]any](as[map[string]any](d["a0"])["nodes"])[0])
				mrs := as[map[string]any](project["mergeRequests"])
				mrs["nodes"] = edit(as[[]any](mrs["nodes"]))
			})

			_, _, err := w.client().Detect(ctx, []string{id})

			Expect(err).To(MatchError(forge.ErrMalformed))
			Expect(err).NotTo(MatchError(forge.ErrNotFound))
		},
		Entry("its number left out", func(mrs []any) []any {
			delete(as[map[string]any](mrs[0]), "iid")
			return mrs
		}),
		Entry("its number null", func(mrs []any) []any {
			as[map[string]any](mrs[0])["iid"] = nil
			return mrs
		}),
		Entry("the same number twice", func(mrs []any) []any { return append(mrs, mrs[0]) }),
	)
})

// A healthy answer with nothing in it is not refused.
var _ = Describe("a healthy answer holding nothing", func() {
	It("reads a merge request with no labels, approvers, comments or pipeline", func(ctx SpecContext) {
		w := newWorld()
		id := w.add("grp/app", &mergeRequest{Project: 1, IID: 7, Head: head})
		c := w.client()

		ds, _, err := c.Detect(ctx, []string{id})
		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).NotTo(HaveOccurred())
		Expect(ds[0].Labels).To(BeEmpty())
		Expect(ds[0].LabelsTruncated).To(BeFalse())
		Expect(ds[0].Rollup).To(BeEmpty())
		Expect(ds[0].Fingerprint).NotTo(BeEmpty())

		ct, err := c.Content(ctx, ds[0], 50)
		Expect(err).NotTo(HaveOccurred())
		Expect(ct).To(Equal(forge.Content{
			Totals: map[forge.ItemKind]int{forge.Comment: 0, forge.InlineComment: 0}, ReviewsComplete: true, Events: []forge.Event{},
		}))

		res, err := c.Checks(ctx, ds)
		Expect(err).NotTo(HaveOccurred())
		Expect(res[id]).To(Equal(forge.HeadChecks{HeadOID: head}))
	})

	It("reads a head pipeline with no jobs as no checks, complete", func(ctx SpecContext) {
		w := newWorld()
		id := w.add("grp/app", &mergeRequest{Project: 1, IID: 7, Head: head, Pipeline: detached(head, "SUCCESS")})

		res, err := w.client().Checks(ctx, []forge.Detection{{NodeID: id}})

		Expect(err).NotTo(HaveOccurred())
		Expect(res[id]).To(Equal(forge.HeadChecks{HeadOID: head}))
	})

	It("reads a project with no member matching the search as no membership", func(ctx SpecContext) {
		w := newWorld()
		w.members["grp/sub/app"] = []map[string]any{member("bob", 40)}
		w.users["alice"] = user(false)

		m, err := w.client().Member(ctx, "grp/sub/app", "alice")

		Expect(err).NotTo(HaveOccurred())
		Expect(m).To(Equal(forge.Membership{Standing: "NONE"}))
	})

	It("reads the recorded note of a deleted author, the ghost user, with no membership", func(ctx SpecContext) {
		w := newWorld()
		n := nodesAt("09-members.json", "deleted_user_note", "notes", "body", "data", "project", "mergeRequest", "notes", "nodes")[0]
		n["id"], n["createdAt"], n["system"] = "gid://gitlab/Note/9", "2026-12-15T16:00:00Z", false
		id := w.add("grp/app", &mergeRequest{Project: 1, IID: 7, Head: head, Comments: []map[string]any{n}})

		ct, err := w.client().Content(ctx, detectionOf(id, "opened"), 50)

		Expect(err).NotTo(HaveOccurred())
		Expect(ct.Items).To(HaveExactElements(HaveField("Actor", forge.Actor{Login: "ghost", Standing: "NONE"})))
	})
})
