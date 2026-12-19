package gitlab_test

import (
	"fmt"
	"net/http"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// An answer that leaves out a list or an object, or answers null for it,
// says nothing of what it holds: reading it as empty or complete would
// report every label removed or every approver withdrawn.
var _ = Describe("an answer missing a list or an object", func() {
	var (
		w  *world
		mr *mergeRequest
		id string
	)

	BeforeEach(func() {
		w = newWorld()
		mr = &mergeRequest{Project: 1, IID: 7, Head: head, Labels: labelsOf(3), Approvers: approversOf(2)}
		id = w.add("grp/app", mr)
	})

	detectOne := func(ctx SpecContext) forge.Detection {
		GinkgoHelper()
		ds, _, err := w.client().Detect(ctx, []string{id})
		Expect(err).NotTo(HaveOccurred())
		return ds[0]
	}

	Describe("in a detection", func() {
		DescribeTable("fails the detection, with no fingerprint",
			func(ctx SpecContext, kind string, edit func(data map[string]any)) {
				mr.Labels, mr.Approvers = labelsOf(101), approversOf(101)
				w.rewrite(kind, edit)

				d := detectOne(ctx)

				Expect(d.Err).To(MatchError(forge.ErrMalformed))
				Expect(d.Fingerprint).To(BeEmpty())
				Expect(d.Labels).To(BeNil())
			},
			Entry("labels null", "snapshot", func(d map[string]any) { firstMR(d, "a0")["labels"] = nil }),
			Entry("labels missing", "snapshot", func(d map[string]any) { delete(firstMR(d, "a0"), "labels") }),
			Entry("a label page's labels null", "labels", func(d map[string]any) { firstMR(d, "")["labels"] = nil }),
			Entry("approvedBy null", "snapshot", func(d map[string]any) { firstMR(d, "a0")["approvedBy"] = nil }),
			Entry("an approver page's approvedBy null", "approvers", func(d map[string]any) { firstMR(d, "")["approvedBy"] = nil }),
			Entry("the labels' nodes null", "snapshot", func(d map[string]any) {
				as[map[string]any](firstMR(d, "a0")["labels"])["nodes"] = nil
			}),
			Entry("the labels' pageInfo missing", "snapshot", func(d map[string]any) {
				delete(as[map[string]any](firstMR(d, "a0")["labels"]), "pageInfo")
			}),
			Entry("a label page's merge request null", "labels", func(d map[string]any) {
				project := as[map[string]any](as[[]any](as[map[string]any](d["projects"])["nodes"])[0])
				as[map[string]any](project["mergeRequests"])["nodes"] = []any{nil}
			}),
			Entry("a label page answering another merge request", "labels", func(d map[string]any) { firstMR(d, "")["iid"] = "8" }),
			Entry("an approver's id not a user's", "snapshot", func(d map[string]any) {
				nodes := as[[]any](as[map[string]any](firstMR(d, "a0")["approvedBy"])["nodes"])
				as[map[string]any](nodes[0])["id"] = "gid://gitlab/Note/1"
			}),
		)

		DescribeTable("fails the batch rather than find its merge requests gone",
			func(ctx SpecContext, edit func(data map[string]any)) {
				w.rewrite("snapshot", edit)

				// The batch is the read's only one, so the read fails.
				ds, _, err := w.client().Detect(ctx, []string{id})

				Expect(ds).To(BeNil())
				Expect(err).To(MatchError(forge.ErrMalformed))
				Expect(err).NotTo(MatchError(forge.ErrNotFound))
			},
			Entry("the alias null", func(d map[string]any) { d["a0"] = nil }),
			Entry("the projects' nodes null", func(d map[string]any) { as[map[string]any](d["a0"])["nodes"] = nil }),
			Entry("the merge requests' nodes null", func(d map[string]any) {
				project := as[map[string]any](as[[]any](as[map[string]any](d["a0"])["nodes"])[0])
				as[map[string]any](project["mergeRequests"])["nodes"] = nil
			}),
			Entry("a merge request not asked for", func(d map[string]any) { firstMR(d, "a0")["iid"] = "8" }),
		)

		It("fails every merge request of a batch answering one not asked for, and no other batch", func(ctx SpecContext) {
			var ids []string
			for p := range int64(3) {
				ids = append(ids, w.add(fmt.Sprintf("p/%d", p+2), &mergeRequest{Project: p + 2, IID: 1, Head: head}))
			}
			w.onRequest(func(c call, n int) *answer {
				if c.Kind != "snapshot" || n != 0 {
					return nil
				}
				w.mu.Lock()
				a := w.answer(c)
				w.mu.Unlock()
				body := editedBody(a.Body, func(d map[string]any) { firstMR(d, "a0")["iid"] = "8" })
				return &answer{Status: a.Status, Header: a.Header, Body: body}
			})

			ds, _, err := w.client().Detect(ctx, ids)

			Expect(err).NotTo(HaveOccurred())
			for _, d := range ds[:2] {
				Expect(d.Err).To(MatchError(forge.ErrBatchFailed))
				Expect(d.Err).To(MatchError(forge.ErrMalformed))
				Expect(d.Err).To(MatchError("batch request failed: malformed response: a merge request not asked for"))
				Expect(d.Err).NotTo(MatchError(forge.ErrNotFound))
			}
			Expect(ds[2].Err).NotTo(HaveOccurred())
			Expect(w.kinds()).To(Equal([]string{"snapshot", "snapshot"}))
		})

		It("fails a merge request whose author is left out (null is the ghost's: not the viewer's)", func(ctx SpecContext) {
			w.rewrite("snapshot", func(d map[string]any) { delete(firstMR(d, "a0"), "author") })

			Expect(detectOne(ctx).Err).To(MatchError(forge.ErrMalformed))
		})

		It("reads a null head pipeline as no pipeline", func(ctx SpecContext) {
			d := detectOne(ctx)

			Expect(d.Err).NotTo(HaveOccurred())
			Expect(d.Rollup).To(BeEmpty())
		})
	})

	Describe("in a content read", func() {
		read := func(ctx SpecContext) (forge.Content, error) {
			return w.client().Content(ctx, detectionOf(id, "opened"), 50)
		}

		DescribeTable("fails the read",
			func(ctx SpecContext, edit func(data map[string]any)) {
				w.rewrite("content", edit)

				ct, err := read(ctx)

				Expect(err).To(MatchError(forge.ErrMalformed))
				Expect(ct).To(Equal(forge.Content{}))
			},
			Entry("approvedBy null", func(d map[string]any) { firstMR(d, "")["approvedBy"] = nil }),
			Entry("approvedBy missing", func(d map[string]any) { delete(firstMR(d, ""), "approvedBy") }),
			Entry("notes null", func(d map[string]any) { firstMR(d, "")["notes"] = nil }),
			Entry("the notes' nodes null", func(d map[string]any) { as[map[string]any](firstMR(d, "")["notes"])["nodes"] = nil }),
			Entry("the notes' pageInfo missing", func(d map[string]any) { delete(as[map[string]any](firstMR(d, "")["notes"]), "pageInfo") }),
			Entry("the merge request another", func(d map[string]any) { firstMR(d, "")["iid"] = "8" }),
			Entry("the projects' nodes null", func(d map[string]any) { as[map[string]any](d["projects"])["nodes"] = nil }),
		)

		It("fails the read on a note that does not say whether it is a system note", func(ctx SpecContext) {
			n := note("gid://gitlab/Note/1", "bob", "2026-12-15T16:00:00Z")
			delete(n, "system")
			mr.Comments = []map[string]any{n}

			_, err := read(ctx)

			Expect(err).To(MatchError(forge.ErrMalformed))
		})

		DescribeTable("leaves the approvers incomplete, withdrawing nobody",
			func(ctx SpecContext, kind string, edit func(data map[string]any), kept int) {
				mr.Approvers = approversOf(150)
				w.rewrite(kind, edit)

				ct, err := read(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(ct.ReviewsComplete).To(BeFalse())
				reviews := 0
				for _, it := range ct.Items {
					Expect(it.ID).To(MatchRegexp(`^gid://gitlab/User/\d+$`))
					reviews++
				}
				Expect(reviews).To(Equal(kept))
			},
			Entry("a later page's approvedBy null", "approvers", func(d map[string]any) { firstMR(d, "")["approvedBy"] = nil }, 100),
			Entry("a later page's nodes null", "approvers", func(d map[string]any) {
				as[map[string]any](firstMR(d, "")["approvedBy"])["nodes"] = nil
			}, 100),
			Entry("a later page's pageInfo missing", "approvers", func(d map[string]any) {
				delete(as[map[string]any](firstMR(d, "")["approvedBy"]), "pageInfo")
			}, 100),
			Entry("a later page answering another merge request", "approvers", func(d map[string]any) { firstMR(d, "")["iid"] = "8" }, 100),
			Entry("an approver's id not a user's", "content", func(d map[string]any) {
				nodes := as[[]any](as[map[string]any](firstMR(d, "")["approvedBy"])["nodes"])
				as[map[string]any](nodes[3])["id"] = "gid://gitlab/Note/1"
			}, 0),
		)

		DescribeTable("fails the read on a REST events answer",
			func(ctx SpecContext, body string) {
				w.onRequest(func(c call, _ int) *answer {
					if isREST(c.Kind) {
						return &answer{Status: http.StatusOK, Header: map[string]string{"X-Total-Pages": "1"}, Body: []byte(body)}
					}
					return nil
				})

				_, err := read(ctx)

				Expect(err).To(MatchError(forge.ErrMalformed))
			},
			Entry("of null", `null`),
			Entry("holding a null event", `[null]`),
		)

		It("reads a null maxAccessLevelOfAuthor as no membership", func(ctx SpecContext) {
			n := note("gid://gitlab/Note/1", "dave", "2026-12-15T16:00:00Z")
			n["maxAccessLevelOfAuthor"] = nil
			mr.Comments, mr.Approvers = []map[string]any{n}, nil

			ct, err := read(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(ct.Items[0].Actor.Standing).To(Equal("NONE"))
		})
	})

	Describe("in a checks read", func() {
		DescribeTable("fails the merge request's checks rather than read no jobs",
			func(ctx SpecContext, edit func(pipeline map[string]any)) {
				mr.Pipeline = detached(head, "FAILED")
				mr.Jobs = []map[string]any{job("failing", "FAILED", false)}
				w.rewrite("checks", func(d map[string]any) { edit(as[map[string]any](firstMR(d, "a0")["headPipeline"])) })

				res, err := w.client().Checks(ctx, []forge.Detection{{NodeID: id}})

				Expect(err).NotTo(HaveOccurred())
				Expect(res[id].Err).To(MatchError(forge.ErrMalformed))
			},
			Entry("jobs null", func(p map[string]any) { p["jobs"] = nil }),
			Entry("jobs missing", func(p map[string]any) { delete(p, "jobs") }),
			Entry("the jobs' nodes null", func(p map[string]any) { as[map[string]any](p["jobs"])["nodes"] = nil }),
			Entry("the jobs' pageInfo missing", func(p map[string]any) { delete(as[map[string]any](p["jobs"]), "pageInfo") }),
			Entry("a job's allowFailure missing", func(p map[string]any) {
				delete(as[map[string]any](as[[]any](as[map[string]any](p["jobs"])["nodes"])[0]), "allowFailure")
			}),
		)
	})

	Describe("in a member lookup", func() {
		BeforeEach(func() {
			w.members["grp/sub/app"] = []map[string]any{member("alice", 40)}
			w.users["alice"] = user(false)
		})

		DescribeTable("fails the lookup rather than find no membership",
			func(ctx SpecContext, edit func(data map[string]any)) {
				w.rewrite("member", edit)

				_, err := w.client().Member(ctx, "grp/sub/app", "alice")

				Expect(err).To(MatchError(forge.ErrMalformed))
				Expect(err).NotTo(MatchError(forge.ErrNotFound))
			},
			Entry("the user's bot flag missing", func(d map[string]any) {
				delete(as[map[string]any](d["user"]), "bot")
			}),
			Entry("projectMembers null", func(d map[string]any) {
				as[map[string]any](d["project"])["projectMembers"] = nil
			}),
			Entry("the members' nodes null", func(d map[string]any) {
				as[map[string]any](as[map[string]any](d["project"])["projectMembers"])["nodes"] = nil
			}),
			Entry("the members' pageInfo missing", func(d map[string]any) {
				delete(as[map[string]any](as[map[string]any](d["project"])["projectMembers"]), "pageInfo")
			}),
			Entry("a member's access level null", func(d map[string]any) {
				nodes := as[[]any](as[map[string]any](as[map[string]any](d["project"])["projectMembers"])["nodes"])
				as[map[string]any](nodes[0])["accessLevel"] = nil
			}),
		)
	})
})
