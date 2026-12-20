package gitlab_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
)

// recordedRead is one GraphQL read an evidence file keeps: the document
// and variables sent, and the answer.
type recordedRead struct {
	Query     string          `json:"query"`
	Variables map[string]any  `json:"variables"`
	Status    int             `json:"status"`
	Body      json.RawMessage `json:"body"`
}

func recordedReadAt(name string, keys ...string) recordedRead {
	GinkgoHelper()
	raw, err := json.Marshal(recordedAt(name, keys...))
	Expect(err).NotTo(HaveOccurred())
	var r recordedRead
	Expect(json.Unmarshal(raw, &r)).To(Succeed())
	Expect(r.Status).To(Equal(http.StatusOK))
	return r
}

// editedBody is body, a GraphQL answer, with edit applied to its data.
func editedBody(body []byte, edit func(data map[string]any)) []byte {
	GinkgoHelper()
	var doc map[string]any
	Expect(json.Unmarshal(body, &doc)).To(Succeed())
	edit(as[map[string]any](doc["data"]))
	return mustJSON(doc)
}

// resolvedIssues is the list of issues a resolve answer's data holds.
func resolvedIssues(data map[string]any) map[string]any {
	GinkgoHelper()
	return as[map[string]any](as[map[string]any](data["project"])["issues"])
}

// firstOf is the first object of list, a JSON list.
func firstOf(list any) map[string]any {
	GinkgoHelper()
	return as[map[string]any](as[[]any](list)[0])
}

// serving returns a fake server that answers every query with body.
func serving(body []byte) *fakeGitLab {
	f := newFakeGitLab()
	f.on(http.MethodPost, "/api/graphql", answer{Status: http.StatusOK, Body: body})
	return f
}

// sentQuery is the document and variables of the GraphQL request s.
func sentQuery(s seenRequest) (string, map[string]any) {
	GinkgoHelper()
	var q struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	Expect(json.Unmarshal([]byte(s.Body), &q)).To(Succeed())
	return q.Query, q.Variables
}

// i2Issue is findings item I2's issue grp/sub/app#1 as the resolve
// document read it on the instance that made it (i5-query-complexity.json;
// the answer also holds the score asked for beside the document, which the
// client does not read).
func i2Issue() recordedRead {
	GinkgoHelper()
	return recordedReadAt("i5-query-complexity.json", "queries", "12", "response")
}

func issueRef(repo string, n int) forge.ThreadRef {
	return forge.ThreadRef{Host: "gitlab.example.test", Repo: repo, Space: gitlab.IssueSpace, Number: n}
}

var _ = Describe("resolving an issue", func() {
	It("reads it through the issues connection, field by field", func(ctx SpecContext) {
		rec := i2Issue()
		f := serving(rec.Body)

		d, err := f.client().Resolve(ctx, issueRef("grp/sub/app", 1))

		Expect(err).NotTo(HaveOccurred())
		Expect(d.Fingerprint).To(MatchRegexp(`^[0-9a-f]{64}$`))
		d.Fingerprint = ""
		Expect(d).To(Equal(forge.Detection{
			Ref:    issueRef("grp/sub/app", 1),
			NodeID: "gid://gitlab/Project/1/issues/1", RepoID: "gid://gitlab/Project/1",
			Kind: forge.Issue, State: "opened", UpdatedAt: time.Date(2026, 12, 19, 21, 11, 12, 0, time.UTC),
		}))
		Expect(f.seen()).To(HaveLen(1))
		doc, vars := sentQuery(f.seen()[0])
		Expect(doc).To(Equal(recordedQueryText("i5-query-complexity.json", "queries", "12", "response")))
		Expect(vars).To(Equal(rec.Variables))
		Expect(doc).To(ContainSubstring("issues(iids:"))
		Expect(doc).NotTo(ContainSubstring("issue(iid:"))
		Expect(doc).NotTo(ContainSubstring("mergeRequest"))
	})

	It("reads the account as its author whatever the case", func(ctx SpecContext) {
		f := serving(editedBody(i2Issue().Body, func(d map[string]any) {
			firstOf(resolvedIssues(d)["nodes"])["author"] = map[string]any{"username": "Notify"}
		}))

		d, err := f.client().Resolve(ctx, issueRef("grp/sub/app", 1))

		Expect(err).NotTo(HaveOccurred())
		Expect(d.ViewerIsAuthor).To(BeTrue())
	})

	DescribeTable("reads a state as the declaration names it, or UNKNOWN",
		func(ctx SpecContext, state, want string) {
			f := serving(editedBody(i2Issue().Body, func(d map[string]any) {
				firstOf(resolvedIssues(d)["nodes"])["state"] = state
			}))

			d, err := f.client().Resolve(ctx, issueRef("grp/sub/app", 1))

			Expect(err).NotTo(HaveOccurred())
			Expect(d.State).To(Equal(want))
		},
		Entry("closed", "closed", "closed"),
		Entry("locked, a state of GitLab's not declared", "locked", forge.Unknown),
		Entry("merged, a merge request's", "merged", forge.Unknown),
		Entry("one GitLab may add", "archived", forge.Unknown),
	)

	DescribeTable("finds what the connection does not answer as forge.ErrNotFound, never as closed",
		func(ctx SpecContext, file string, keys []string, ref forge.ThreadRef) {
			rec := recordedReadAt(file, keys...)
			f := serving(rec.Body)

			d, err := f.client().Resolve(ctx, ref)

			Expect(err).To(MatchError(forge.ErrNotFound))
			Expect(err).To(MatchError("resolving an issue: not found"))
			Expect(d).To(Equal(forge.Detection{}))
			Expect(f.seen()).To(HaveLen(1))
			doc, vars := sentQuery(f.seen()[0])
			Expect(doc).To(Equal(rec.Query))
			Expect(vars).To(Equal(rec.Variables))
		},
		Entry("a number that is no issue's", "i8-not-there.json", []string{"reads", "absent_resolve"}, issueRef("grp/sub/app", 9999)),
		Entry("a project that is not there", "i8-not-there.json", []string{"reads", "absent_project_resolve"},
			issueRef("grp/no-such-project", 1)),
		Entry("a merge request's number, no merge request read", "i8-not-there.json", []string{"reads", "mr_only_resolve"},
			issueRef("notify/own", 2)),
		Entry("a deleted issue", "i7-moved-deleted-unseen.json", []string{"deleted", "reads", "resolve"}, issueRef("grp/sub/app", 9)),
		Entry("a confidential issue the account cannot see", "i7-moved-deleted-unseen.json",
			[]string{"confidential", "reads", "dave", "resolve"}, issueRef("grp/sub/app", 10)),
	)

	It("reads a moved issue's old number as that issue, closed", func(ctx SpecContext) {
		f := serving(recordedReadAt("i7-moved-deleted-unseen.json", "moved", "reads", "resolve").Body)

		d, err := f.client().Resolve(ctx, issueRef("grp/sub/app", 8))

		Expect(err).NotTo(HaveOccurred())
		Expect(d.State).To(Equal("closed"))
		Expect(d.NodeID).To(Equal("gid://gitlab/Project/1/issues/8"))
		Expect(d.Kind).To(Equal(forge.Issue))
	})

	DescribeTable("fails an answer that is not of the issue asked as malformed",
		func(ctx SpecContext, edit func(data map[string]any)) {
			f := serving(editedBody(i2Issue().Body, edit))

			_, err := f.client().Resolve(ctx, issueRef("grp/sub/app", 1))

			Expect(err).To(MatchError(forge.ErrMalformed))
			Expect(errors.Is(err, forge.ErrNotFound)).To(BeFalse())
			Expect(err.Error()).To(HavePrefix("resolving an issue: "))
		},
		Entry("another number", func(d map[string]any) {
			firstOf(resolvedIssues(d)["nodes"])["iid"] = "2"
		}),
		Entry("two issues", func(d map[string]any) {
			nodes := as[[]any](resolvedIssues(d)["nodes"])
			resolvedIssues(d)["nodes"] = append(nodes, nodes[0])
		}),
		Entry("a project id of another shape", func(d map[string]any) {
			as[map[string]any](d["project"])["id"] = "gid://gitlab/Group/1"
		}),
	)

	It("fails an answer made to no user", func(ctx SpecContext) {
		f := serving(editedBody(i2Issue().Body, func(d map[string]any) { d["currentUser"] = nil }))

		_, err := f.client().Resolve(ctx, issueRef("grp/sub/app", 1))

		Expect(err).To(MatchError(ContainSubstring("no user")))
	})

	DescribeTable("finds a reference no issue can have without a request",
		func(ctx SpecContext, ref forge.ThreadRef) {
			f := serving(i2Issue().Body)

			_, err := f.client().Resolve(ctx, ref)

			Expect(err).To(MatchError("resolving an issue: not found"))
			Expect(f.seen()).To(BeEmpty())
		},
		Entry("number zero", issueRef("grp/sub/app", 0)),
		Entry("a path GitLab cannot have", issueRef("grp/sub/app#1", 1)),
	)
})

var _ = Describe("detecting issues from the recorded answers", func() {
	It("reads an issue, an incident and a task alike, sending the document the instance answered", func(ctx SpecContext) {
		rec := recordedReadAt("i5-query-complexity.json", "queries", "0", "response")
		f := serving(rec.Body)
		ids := []string{issueID(1, 1), issueID(1, 2), issueID(1, 3)}

		ds, _, err := f.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		Expect(ds).To(HaveLen(len(ids)))
		for i, d := range ds {
			Expect(d.Err).NotTo(HaveOccurred())
			Expect(d.Fingerprint).NotTo(BeEmpty())
			d.Fingerprint = ""
			Expect(d).To(Equal(forge.Detection{
				Ref:    issueRef("grp/sub/app", i+1),
				NodeID: ids[i], RepoID: "gid://gitlab/Project/1",
				Kind: forge.Issue, State: "opened", UpdatedAt: time.Date(2026, 12, 19, 21, 11, 12, 0, time.UTC),
			}))
		}
		Expect(f.seen()).To(HaveLen(1))
		doc, vars := sentQuery(f.seen()[0])
		Expect(doc).To(Equal(recordedQueryText("i5-query-complexity.json", "queries", "0", "response")))
		Expect(vars).To(Equal(rec.Variables))
	})

	DescribeTable("finds an issue the connection does not answer as forge.ErrNotFound, never as closed",
		func(ctx SpecContext, file string, keys []string, id string) {
			rec := recordedReadAt(file, keys...)
			f := serving(rec.Body)

			ds, _, err := f.client().Detect(ctx, []string{id})

			Expect(err).NotTo(HaveOccurred())
			Expect(ds).To(HaveExactElements(forge.Detection{NodeID: id, Err: ds[0].Err}))
			Expect(ds[0].Err).To(MatchError(forge.ErrNotFound))
			Expect(ds[0].Err).To(MatchError("the issue: not found"))
			doc, vars := sentQuery(f.seen()[0])
			Expect(doc).To(Equal(rec.Query))
			Expect(vars).To(Equal(rec.Variables))
		},
		Entry("a number that is no issue's", "i8-not-there.json", []string{"reads", "absent_batch"}, issueID(1, 9999)),
		Entry("a merge request's number", "i8-not-there.json", []string{"reads", "mr_only_batch"}, issueID(2, 2)),
		Entry("a deleted issue", "i7-moved-deleted-unseen.json", []string{"deleted", "reads", "batch"}, issueID(1, 9)),
		Entry("a confidential issue the account cannot see", "i7-moved-deleted-unseen.json",
			[]string{"confidential", "reads", "dave", "batch"}, issueID(1, 10)),
	)

	It("reads the issue the answer holds beside a number it left out", func(ctx SpecContext) {
		rec := recordedReadAt("i8-not-there.json", "reads", "mixed_batch_one_absent")
		f := serving(rec.Body)

		ds, _, err := f.client().Detect(ctx, []string{issueID(1, 9999), issueID(1, 1)})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).To(MatchError(forge.ErrNotFound))
		Expect(ds[1].Err).NotTo(HaveOccurred())
		Expect(ds[1].State).To(Equal("opened"))
		_, vars := sentQuery(f.seen()[0])
		Expect(vars).To(Equal(rec.Variables))
	})

	It("reads a moved issue's old number as that issue, closed, under the same node id", func(ctx SpecContext) {
		f := serving(recordedReadAt("i7-moved-deleted-unseen.json", "moved", "reads", "batch").Body)

		ds, _, err := f.client().Detect(ctx, []string{issueID(1, 8)})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).NotTo(HaveOccurred())
		Expect(ds[0].NodeID).To(Equal(issueID(1, 8)))
		Expect(ds[0].State).To(Equal("closed"))
	})
})

var _ = Describe("detecting issues", func() {
	var w *world

	BeforeEach(func() { w = newWorld() })

	It("reads 60 ids of two projects in both spaces, each with its own space, in input order", func(ctx SpecContext) {
		var ids []string
		// Project 1's 52 issues take two aliases: three issue aliases
		// make one request, where two merge request aliases do.
		for n := 1; n <= 52; n++ {
			ids = append(ids, w.addIssue("grp/one", &issue{Project: 1, IID: n, State: "closed"}))
			if n <= 2 {
				ids = append(ids, w.add("grp/one", &mergeRequest{Project: 1, IID: n, State: "merged", Head: head}))
			}
		}
		for n := 1; n <= 3; n++ {
			ids = append(ids,
				w.add("grp/two", &mergeRequest{Project: 2, IID: n, State: "merged", Head: head}),
				w.addIssue("grp/two", &issue{Project: 2, IID: n, State: "closed"}))
		}
		Expect(ids).To(HaveLen(60))

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		Expect(ds).To(HaveLen(60))
		for i, d := range ds {
			Expect(d.Err).NotTo(HaveOccurred())
			Expect(d.NodeID).To(Equal(ids[i]))
			project, space, n, ok := gitlab.ParseNodeID(ids[i])
			Expect(ok).To(BeTrue())
			Expect(d.Ref).To(Equal(forge.ThreadRef{
				Host: "gitlab.example.test", Repo: map[int64]string{1: "grp/one", 2: "grp/two"}[project], Space: space, Number: n,
			}))
			if space == gitlab.IssueSpace {
				Expect([]any{d.Kind, d.State, d.HeadOID}).To(Equal([]any{forge.Issue, "closed", ""}), ids[i])
			} else {
				Expect([]any{d.Kind, d.State, d.HeadOID}).To(Equal([]any{forge.Change, "merged", head}), ids[i])
			}
		}
		Expect(w.kinds()).To(Equal([]string{"snapshot", "snapshot"}))
		issueBatch := w.seen()[1]
		Expect(issueBatch.Variables).To(HaveLen(6))
	})

	It("names the id's space in every document it sends, label pages included", func(ctx SpecContext) {
		mr := w.add("grp/app", &mergeRequest{Project: 1, IID: 4, Head: head, Labels: labelsOf(101)})
		is := w.addIssue("grp/app", &issue{Project: 1, IID: 4, Labels: labelsOf(101)})

		ds, _, err := w.client().Detect(ctx, []string{is, mr})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Kind).To(Equal(forge.Issue))
		Expect(ds[1].Kind).To(Equal(forge.Change))
		Expect(w.kinds()).To(Equal([]string{"snapshot", "labels", "snapshot", "labels"}))
		for i, c := range w.seen() {
			issues := strings.Contains(c.Document, "issues(iids:")
			mrs := strings.Contains(c.Document, "mergeRequests(")
			Expect([]bool{issues, mrs}).To(Equal([]bool{i >= 2, i < 2}), "request %d", i)
		}
	})

	DescribeTable("fails an answer that is not of the issues asked as malformed",
		func(ctx SpecContext, edit func(project map[string]any)) {
			id := w.addIssue("grp/app", &issue{Project: 1, IID: 1})
			w.rewrite("snapshot", func(d map[string]any) {
				edit(firstOf(as[map[string]any](d["a0"])["nodes"]))
			})

			ds, _, err := w.client().Detect(ctx, []string{id})

			Expect(ds).To(BeNil())
			Expect(err).To(MatchError(forge.ErrMalformed))
			Expect(errors.Is(err, forge.ErrNotFound)).To(BeFalse())
		},
		Entry("an issue under another number", func(p map[string]any) {
			firstOf(as[map[string]any](p["issues"])["nodes"])["iid"] = "7"
		}),
		Entry("another project", func(p map[string]any) { p["id"] = "gid://gitlab/Project/9" }),
	)

	It("reads labels past the first hundred, so a change there moves the fingerprint", func(ctx SpecContext) {
		is := &issue{Project: 1, IID: 1, Labels: labelsOf(101)}
		id := w.addIssue("grp/app", is)
		c := w.client()

		before, _, err := c.Detect(ctx, []string{id})
		Expect(err).NotTo(HaveOccurred())
		is.Labels[100] = "changed"
		after, _, err := c.Detect(ctx, []string{id})
		Expect(err).NotTo(HaveOccurred())

		Expect(before[0].Labels).To(HaveLen(101))
		Expect(after[0].Labels).To(ContainElement("changed"))
		Expect(after[0].LabelsTruncated).To(BeFalse())
		Expect(after[0].Fingerprint).NotTo(Equal(before[0].Fingerprint))
		Expect(w.kinds()).To(Equal([]string{"snapshot", "labels", "snapshot", "labels"}))
		Expect(w.seen()[1].Variables).To(Equal(map[string]any{"p": []any{"gid://gitlab/Project/1"}, "i": []any{"1"}, "after": "c100"}))
	})

	It("stops at ten pages of labels, marked truncated", func(ctx SpecContext) {
		id := w.addIssue("grp/app", &issue{Project: 1, IID: 1, Labels: labelsOf(5), LabelsNext: true})

		ds, _, err := w.client().Detect(ctx, []string{id})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].LabelsTruncated).To(BeTrue())
		Expect(ds[0].Fingerprint).NotTo(BeEmpty())
		Expect(w.kinds()).To(HaveLen(10))
	})

	It("fails the detection with a refused label page's cause, with no fingerprint", func(ctx SpecContext) {
		id := w.addIssue("grp/app", &issue{Project: 1, IID: 1, Labels: labelsOf(101)})
		c := w.refusingClient(func(n int) error {
			if n == 1 {
				return fmt.Errorf("refused: %w", pace.ErrNoSlot)
			}
			return nil
		})

		ds, _, err := c.Detect(ctx, []string{id})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).To(MatchError(pace.ErrNoSlot))
		Expect(ds[0].Err).To(MatchError(forge.ErrBatchFailed))
		Expect(ds[0].Fingerprint).To(BeEmpty())
		Expect(w.kinds()).To(Equal([]string{"snapshot"}))
	})

	It("fails a label page answering another issue as malformed", func(ctx SpecContext) {
		id := w.addIssue("grp/app", &issue{Project: 1, IID: 1, Labels: labelsOf(101)})
		w.rewrite("labels", func(d map[string]any) {
			project := firstOf(as[map[string]any](d["projects"])["nodes"])
			firstOf(as[map[string]any](project["issues"])["nodes"])["iid"] = "8"
		})

		ds, _, err := w.client().Detect(ctx, []string{id})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).To(MatchError(forge.ErrMalformed))
		Expect(ds[0].Err).To(MatchError(ContainSubstring("an issue other than the one asked")))
	})

	DescribeTable("names the spaces it read when every batch failed",
		func(ctx SpecContext, mrs, issues int, want string) {
			var ids []string
			for p := range mrs {
				ids = append(ids, w.add(fmt.Sprintf("p/%d", p+1), &mergeRequest{Project: int64(p + 1), IID: 1, Head: head}))
			}
			for p := range issues {
				ids = append(ids, w.addIssue(fmt.Sprintf("p/%d", p+1), &issue{Project: int64(p + 1), IID: 1}))
			}
			w.onRequest(func(call, int) *answer { return status(http.StatusBadGateway) })

			ds, _, err := w.client().Detect(ctx, ids)

			Expect(ds).To(BeNil())
			Expect(err).To(MatchError(want))
		},
		Entry("merge requests alone, as before issues were read", 1, 0,
			"detecting merge requests: detecting 1 merge requests: querying gitlab: status 502 Bad Gateway"),
		Entry("issues alone", 0, 1, "detecting issues: detecting 1 issues: querying gitlab: status 502 Bad Gateway"),
		Entry("both", 1, 1,
			"detecting merge requests and issues: detecting 1 merge requests: querying gitlab: status 502 Bad Gateway"),
	)

	Describe("the fingerprint", func() {
		detect := func(ctx SpecContext, is *issue) forge.Detection {
			GinkgoHelper()
			fresh := newWorld()
			id := fresh.addIssue("grp/app", is)
			ds, _, err := fresh.client().Detect(ctx, []string{id})
			Expect(err).NotTo(HaveOccurred())
			Expect(ds[0].Err).NotTo(HaveOccurred())
			return ds[0]
		}
		base := func() *issue {
			return &issue{Project: 1, IID: 1, Notes: 2, Labels: []string{"a", "b"}, UpdatedAt: "2026-12-15T16:00:00Z"}
		}

		DescribeTable("moves with what content depends on",
			func(ctx SpecContext, change func(*issue)) {
				is := base()
				change(is)
				Expect(detect(ctx, is).Fingerprint).NotTo(Equal(detect(ctx, base()).Fingerprint))
			},
			Entry("the user note count", func(is *issue) { is.Notes++ }),
			Entry("a label", func(is *issue) { is.Labels = []string{"a"} }),
			Entry("the state", func(is *issue) { is.State = "closed" }),
		)

		It("does not move with updatedAt or the order of labels", func(ctx SpecContext) {
			is := base()
			is.UpdatedAt = "2026-12-15T17:00:00Z"
			is.Labels = []string{"b", "a"}
			Expect(detect(ctx, is).Fingerprint).To(Equal(detect(ctx, base()).Fingerprint))
		})
	})

	It("is read with the merge request of its number, each its own", func(ctx SpecContext) {
		mr := w.add("grp/app", &mergeRequest{Project: 1, IID: 7, State: "merged", Head: head, Labels: []string{"mr"}})
		is := w.addIssue("grp/app", &issue{Project: 1, IID: 7, State: "opened", Labels: []string{"issue"}})

		ds, _, err := w.client().Detect(ctx, []string{mr, is})

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0]).To(HaveField("Ref.Space", gitlab.Space))
		Expect(ds[1]).To(HaveField("Ref.Space", gitlab.IssueSpace))
		Expect([]string{ds[0].NodeID, ds[1].NodeID}).To(Equal([]string{mr, is}))
		Expect([]string{ds[0].State, ds[1].State}).To(Equal([]string{"merged", "opened"}))
		Expect([][]string{ds[0].Labels, ds[1].Labels}).To(Equal([][]string{{"mr"}, {"issue"}}))
		Expect([]int{ds[0].Ref.Number, ds[1].Ref.Number}).To(Equal([]int{7, 7}))
	})
})
