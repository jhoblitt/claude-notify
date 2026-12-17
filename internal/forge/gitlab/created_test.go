package gitlab_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// createdRef is the merge request the specs below resolve.
var createdRef = forge.ThreadRef{Repo: "grp/sub/app", Space: "merge_request", Number: 2}

var _ = Describe("when a merge request was created", func() {
	var w *world

	BeforeEach(func() { w = newWorld() })

	It("is reported by Resolve, which alone asks for it", func(ctx SpecContext) {
		id := w.add("grp/sub/app", &mergeRequest{Project: 1, IID: 2, Head: head, CreatedAt: "2026-12-15T16:07:02Z"})
		c := w.client()

		d, err := c.Resolve(ctx, createdRef)
		Expect(err).NotTo(HaveOccurred())
		Expect(d.CreatedAt).To(Equal(time.Date(2026, 12, 15, 16, 7, 2, 0, time.UTC)))

		ds, _, err := c.Detect(ctx, []string{id})
		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).NotTo(HaveOccurred())
		Expect(ds[0].CreatedAt).To(BeZero())
		d.CreatedAt = time.Time{}
		Expect(ds[0]).To(Equal(d), "the rest of the detection is the sweep's")

		seen := w.seen()
		Expect(seen).To(HaveLen(2))
		Expect(seen[0].Kind).To(Equal("resolve"))
		Expect(seen[0].Document).To(ContainSubstring("createdAt"))
		Expect(seen[1].Kind).To(Equal("snapshot"))
		Expect(seen[1].Document).NotTo(ContainSubstring("createdAt"))
	})

	DescribeTable("refuses an answer that leaves the creation time out or nulls it as malformed",
		func(ctx SpecContext, edit func(mr map[string]any)) {
			w.add("grp/sub/app", &mergeRequest{Project: 1, IID: 2, Head: head})
			w.rewrite("resolve", func(data map[string]any) {
				edit(as[map[string]any](as[map[string]any](data["project"])["mergeRequest"]))
			})

			_, err := w.client().Resolve(ctx, createdRef)

			Expect(err).To(MatchError(forge.ErrMalformed))
		},
		Entry("left out", func(mr map[string]any) { delete(mr, "createdAt") }),
		Entry("null", func(mr map[string]any) { mr["createdAt"] = nil }),
	)

	It("refuses a creation time that is not a time as malformed", func(ctx SpecContext) {
		w.add("grp/sub/app", &mergeRequest{Project: 1, IID: 2, Head: head, CreatedAt: "yesterday " + injected})

		_, err := w.client().Resolve(ctx, createdRef)

		Expect(err).To(MatchError(forge.ErrMalformed))
		Expect(err.Error()).NotTo(ContainSubstring(injected))
	})
})
