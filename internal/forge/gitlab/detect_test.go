package gitlab_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
)

// recordedPipeline is headPipeline as the disposable GitLab answered it at
// the merge request's head (07-head-pipeline-lag.json).
func recordedPipeline() (head string, pipeline map[string]any) {
	GinkgoHelper()
	raw, err := readTestdata("07-head-pipeline-lag.json")
	Expect(err).NotTo(HaveOccurred())
	var doc struct {
		Series []struct {
			DiffHeadSha           string `json:"diffHeadSha"`
			HeadPipelineSha       string `json:"headPipeline_sha"`
			MergeRequestEventType string `json:"mergeRequestEventType"`
			Status                string `json:"status"`
		} `json:"series"`
	}
	Expect(json.Unmarshal(raw, &doc)).To(Succeed())
	for _, s := range doc.Series {
		if s.HeadPipelineSha == s.DiffHeadSha && s.Status == "PENDING" {
			return s.DiffHeadSha, map[string]any{"sha": s.HeadPipelineSha, "status": s.Status, "mergeRequestEventType": s.MergeRequestEventType}
		}
	}
	Fail("no pipeline at the head in the recording")
	return "", nil
}

func approversOf(n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range n {
		out[i] = map[string]any{"id": fmt.Sprintf("gid://gitlab/User/%d", 100+i), "username": fmt.Sprintf("user%d", i), "bot": i%2 == 1}
	}
	return out
}

func labelsOf(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("label-%03d", i)
	}
	return out
}

const head = "1fc992298122a6ec6f136a08ad719788a44555ee"

var _ = Describe("Resolve", func() {
	var w *world

	BeforeEach(func() { w = newWorld() })

	It("reads a merge request by its project's path and number, field by field", func(ctx SpecContext) {
		sha, pipeline := recordedPipeline()
		w.add("grp/sub/app", &mergeRequest{
			Project: 1, IID: 2, Draft: true, UpdatedAt: "2026-12-15T16:24:07Z", CreatedAt: "2026-12-15T16:07:02Z", Head: sha, Notes: 3, Author: "NOTIFY",
			Labels: []string{"b", "a"}, Approvers: approversOf(1), Pipeline: pipeline,
		})

		d, err := w.client().Resolve(ctx, forge.ThreadRef{Host: "gitlab.example.test", Repo: "grp/sub/app", Space: "merge_request", Number: 2})

		Expect(err).NotTo(HaveOccurred())
		Expect(d.Fingerprint).To(MatchRegexp(`^[0-9a-f]{64}$`))
		d.Fingerprint = ""
		Expect(d).To(Equal(forge.Detection{
			Ref:    forge.ThreadRef{Host: "gitlab.example.test", Repo: "grp/sub/app", Space: "merge_request", Number: 2},
			NodeID: "gid://gitlab/Project/1/merge_requests/2", RepoID: "gid://gitlab/Project/1",
			Kind: forge.Change, State: "opened", Draft: true, UpdatedAt: time.Date(2026, 12, 15, 16, 24, 7, 0, time.UTC),
			HeadOID: sha, Rollup: "PENDING", ViewerIsAuthor: true, Labels: []string{"b", "a"},
			CreatedAt: time.Date(2026, 12, 15, 16, 7, 2, 0, time.UTC),
		}))
		seen := w.seen()
		Expect(seen).To(HaveLen(1))
		Expect(seen[0].Kind).To(Equal("resolve"))
		Expect(seen[0].Variables).To(Equal(map[string]any{"path": "grp/sub/app", "iid": "2"}))
		Expect(seen[0].Document).NotTo(ContainSubstring("grp/sub/app"))
	})

	It("finds no project and no merge request as forge.ErrNotFound", func(ctx SpecContext) {
		w.add("grp/sub/app", &mergeRequest{Project: 1, IID: 2, Head: head})
		c := w.client()

		_, err := c.Resolve(ctx, forge.ThreadRef{Repo: "grp/other", Space: "merge_request", Number: 2})
		Expect(err).To(MatchError(forge.ErrNotFound))
		_, err = c.Resolve(ctx, forge.ThreadRef{Repo: "grp/sub/app", Space: "merge_request", Number: 3})
		Expect(err).To(MatchError(forge.ErrNotFound))
	})

	It("reads the locked state as UNKNOWN", func(ctx SpecContext) {
		w.add("grp/sub/app", &mergeRequest{Project: 1, IID: 2, State: "locked", Head: head})

		d, err := w.client().Resolve(ctx, forge.ThreadRef{Repo: "grp/sub/app", Space: "merge_request", Number: 2})

		Expect(err).NotTo(HaveOccurred())
		Expect(d.State).To(Equal(forge.Unknown))
	})

	It("fails an answer made to no user rather than read the viewer as no author", func(ctx SpecContext) {
		w.add("grp/sub/app", &mergeRequest{Project: 1, IID: 2, Author: "notify", Head: head})
		w.viewer = nil

		_, err := w.client().Resolve(ctx, forge.ThreadRef{Repo: "grp/sub/app", Space: "merge_request", Number: 2})

		Expect(err).To(MatchError(ContainSubstring("no user")))
	})
})

var _ = Describe("Detect", func() {
	var w *world

	BeforeEach(func() { w = newWorld() })

	// spread adds n merge requests to each of projects, and returns their
	// ids, interleaved across the projects.
	spread := func(n map[int64]int) []string {
		var ids []string
		for project, count := range n {
			for i := range count {
				ids = append(ids, w.add("p/"+strconv.FormatInt(project, 10), &mergeRequest{Project: project, IID: i + 1, Head: head}))
			}
		}
		return ids
	}

	It("reads 120 merge requests of three projects in batches, each alias carrying only its project's numbers", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 60, 2: 40, 3: 20})

		ds, budget, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		Expect(budget).To(Equal(forge.Budget{}))
		Expect(ds).To(HaveLen(120))
		for i, d := range ds {
			Expect(d.Err).NotTo(HaveOccurred())
			Expect(d.NodeID).To(Equal(ids[i]))
			Expect(d.Ref.Repo).To(Equal("p/" + strconv.FormatInt(projectOf(d.RepoID), 10)))
		}
		// Four aliases (60 is two of at most 50), two to a query.
		Expect(w.kinds()).To(Equal([]string{"snapshot", "snapshot"}))
		asked := 0
		for _, c := range w.seen() {
			for i := 0; ; i++ {
				alias := strconv.Itoa(i)
				if _, ok := c.Variables["p"+alias]; !ok {
					Expect(i).To(Equal(2))
					break
				}
				project := projectOf(c.strs("p" + alias)[0])
				iids := c.strs("i" + alias)
				Expect(len(iids)).To(BeNumerically("<=", 50))
				for _, iid := range iids {
					Expect(ids).To(ContainElement(nodeID(project, atoi(iid))))
					asked++
				}
			}
			Expect(c.Document).NotTo(ContainSubstring("Project/"))
		}
		Expect(asked).To(Equal(120))
	})

	DescribeTable("sends no batch after one refused, and gives the rest that cause",
		func(ctx SpecContext, cause error) {
			var ids []string
			for p := range int64(6) {
				ids = append(ids, w.add("p/"+strconv.FormatInt(p+1, 10), &mergeRequest{Project: p + 1, IID: 1, Head: head}))
			}
			c := w.refusingClient(func(n int) error {
				if n == 1 {
					return fmt.Errorf("wrapped: %w", cause)
				}
				return nil
			})

			ds, _, err := c.Detect(ctx, ids)

			Expect(err).NotTo(HaveOccurred())
			Expect(w.kinds()).To(Equal([]string{"snapshot"}))
			Expect(ds[0].Err).NotTo(HaveOccurred())
			Expect(ds[1].Err).NotTo(HaveOccurred())
			for _, d := range ds[2:] {
				Expect(d.Err).To(MatchError(forge.ErrBatchFailed))
				Expect(d.Err).To(MatchError(cause))
			}
		},
		Entry("no slot", pace.ErrNoSlot),
		Entry("a hold", pace.ErrHeldBack),
	)

	It("gives every batch the ended context's cause once it ends, sending nothing", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 1, 2: 1})
		ended, cancel := context.WithCancel(ctx)
		cancel()

		_, _, err := w.client().Detect(ended, ids)

		Expect(err).To(MatchError(context.Canceled))
		Expect(w.seen()).To(BeEmpty())
	})

	It("halves a batch answered with an error and sends it again once", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 1, 2: 1})
		w.onRequest(func(c call, _ int) *answer {
			if _, two := c.Variables["p1"]; two {
				return graphQLError()
			}
			return nil
		})

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		Expect(w.kinds()).To(Equal([]string{"snapshot", "snapshot", "snapshot"}))
		for _, d := range ds {
			Expect(d.Err).NotTo(HaveOccurred())
		}
	})

	It("fails a batch whose halves are answered with an error too, and then every batch failed", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 1, 2: 1})
		w.onRequest(func(call, int) *answer { return graphQLError() })

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).To(MatchError(ContainSubstring("graphql error")))
		Expect(err.Error()).NotTo(ContainSubstring(injected))
		Expect(err.Error()).NotTo(ContainSubstring("complexity"))
		Expect(ds).To(BeNil())
		Expect(w.kinds()).To(Equal([]string{"snapshot", "snapshot", "snapshot"}))
	})

	It("does not halve a batch of one alias", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 2})
		w.onRequest(func(call, int) *answer { return graphQLError() })

		_, _, err := w.client().Detect(ctx, ids)

		Expect(err).To(HaveOccurred())
		Expect(w.kinds()).To(Equal([]string{"snapshot"}))
	})

	It("marks only a failed batch's merge requests, and all failed returns the first error", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 1, 2: 1, 3: 1})
		w.onRequest(func(c call, n int) *answer {
			if n == 0 {
				return status(http.StatusBadGateway)
			}
			return nil
		})

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		failed := 0
		for _, d := range ds {
			if d.Err != nil {
				Expect(d.Err).To(MatchError(forge.ErrBatchFailed))
				Expect(d.Err.Error()).To(ContainSubstring("502"))
				failed++
			}
		}
		Expect(failed).To(Equal(2))

		w.onRequest(func(_ call, n int) *answer {
			if n == 1 {
				return status(http.StatusInternalServerError)
			}
			return status(http.StatusBadGateway)
		})
		ds, _, err = w.client().Detect(ctx, ids)
		Expect(ds).To(BeNil())
		Expect(err).To(MatchError(ContainSubstring("status 502")))
		Expect(err.Error()).NotTo(ContainSubstring(injected))
	})

	It("finds an id it did not make, and one the answer lacks, as forge.ErrNotFound", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 1})
		ids = append(ids, "gid://gitlab/MergeRequest/1", nodeID(1, 9), nodeID(7, 1))

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		Expect(ds[0].Err).NotTo(HaveOccurred())
		for _, d := range ds[1:] {
			Expect(d.Err).To(MatchError(forge.ErrNotFound))
		}
		Expect(ds[1].NodeID).To(Equal("gid://gitlab/MergeRequest/1"))
	})

	It("fails every batch answered as no user", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 1})
		w.viewer = nil

		_, _, err := w.client().Detect(ctx, ids)

		Expect(err).To(MatchError(ContainSubstring("no user")))
	})

	Describe("labels and approvers beyond a page", func() {
		It("reads the labels past the first hundred, so a change there moves the fingerprint", func(ctx SpecContext) {
			mr := &mergeRequest{Project: 1, IID: 1, Head: head, Labels: labelsOf(101)}
			id := w.add("grp/app", mr)
			c := w.client()

			before, _, err := c.Detect(ctx, []string{id})
			Expect(err).NotTo(HaveOccurred())
			mr.Labels[100] = "changed"
			after, _, err := c.Detect(ctx, []string{id})
			Expect(err).NotTo(HaveOccurred())

			Expect(before[0].Labels).To(HaveLen(101))
			Expect(after[0].Labels).To(ContainElement("changed"))
			Expect(after[0].LabelsTruncated).To(BeFalse())
			Expect(after[0].Fingerprint).NotTo(Equal(before[0].Fingerprint))
			Expect(w.kinds()).To(Equal([]string{"snapshot", "labels", "snapshot", "labels"}))
			Expect(w.seen()[1].Variables["after"]).To(Equal("c100"))
		})

		It("stops at ten pages of labels, marked truncated", func(ctx SpecContext) {
			id := w.add("grp/app", &mergeRequest{Project: 1, IID: 1, Head: head, Labels: labelsOf(5), LabelsNext: true})

			ds, _, err := w.client().Detect(ctx, []string{id})

			Expect(err).NotTo(HaveOccurred())
			Expect(ds[0].LabelsTruncated).To(BeTrue())
			Expect(ds[0].Fingerprint).NotTo(BeEmpty())
			Expect(w.kinds()).To(HaveLen(10))
			Expect(w.kinds()[1:]).To(HaveEach("labels"))
		})

		It("fails the detection with a refused label page's cause, with no fingerprint, and reads no further", func(ctx SpecContext) {
			id := w.add("grp/app", &mergeRequest{Project: 1, IID: 1, Head: head, Labels: labelsOf(101)})
			other := w.add("grp/app", &mergeRequest{Project: 1, IID: 2, Head: head, Labels: labelsOf(101)})
			later := w.add("grp/b", &mergeRequest{Project: 2, IID: 1, Head: head})
			last := w.add("grp/c", &mergeRequest{Project: 3, IID: 1, Head: head})
			c := w.refusingClient(func(n int) error {
				if n == 1 {
					return fmt.Errorf("held: %w", pace.ErrHeldBack)
				}
				return nil
			})

			ds, _, err := c.Detect(ctx, []string{id, other, later, last})

			Expect(err).NotTo(HaveOccurred())
			Expect(w.kinds()).To(Equal([]string{"snapshot"}))
			for _, d := range ds[:2] {
				Expect(d.Err).To(MatchError(pace.ErrHeldBack))
				Expect(d.Fingerprint).To(BeEmpty())
				Expect(d.Labels).To(BeEmpty())
			}
			Expect(ds[2].Err).NotTo(HaveOccurred())
			Expect(ds[3].Err).To(MatchError(pace.ErrHeldBack))
		})

		It("fails the detection with a label page that failed otherwise", func(ctx SpecContext) {
			id := w.add("grp/app", &mergeRequest{Project: 1, IID: 1, Head: head, Labels: labelsOf(101)})
			w.onRequest(func(c call, _ int) *answer {
				if c.Kind == "labels" {
					return status(http.StatusInternalServerError)
				}
				return nil
			})

			ds, _, err := w.client().Detect(ctx, []string{id})

			Expect(err).NotTo(HaveOccurred())
			Expect(ds[0].Err).To(MatchError(forge.ErrBatchFailed))
			Expect(ds[0].Fingerprint).To(BeEmpty())
		})

		It("reads 120 approvers in two pages into the fingerprint", func(ctx SpecContext) {
			mr := &mergeRequest{Project: 1, IID: 1, Head: head, Approvers: approversOf(120)}
			id := w.add("grp/app", mr)
			c := w.client()

			before, _, err := c.Detect(ctx, []string{id})
			Expect(err).NotTo(HaveOccurred())
			mr.Approvers = mr.Approvers[:119]
			after, _, err := c.Detect(ctx, []string{id})
			Expect(err).NotTo(HaveOccurred())

			Expect(after[0].Fingerprint).NotTo(Equal(before[0].Fingerprint))
			Expect(w.kinds()).To(Equal([]string{"snapshot", "approvers", "snapshot", "approvers"}))
		})
	})

	Describe("the fingerprint", func() {
		detect := func(ctx SpecContext, mr *mergeRequest) forge.Detection {
			GinkgoHelper()
			fresh := newWorld()
			id := fresh.add("grp/app", mr)
			ds, _, err := fresh.client().Detect(ctx, []string{id})
			Expect(err).NotTo(HaveOccurred())
			Expect(ds[0].Err).NotTo(HaveOccurred())
			return ds[0]
		}
		base := func() *mergeRequest {
			return &mergeRequest{
				Project: 1, IID: 1, Head: head, Notes: 2, Labels: []string{"a", "b"}, Approvers: approversOf(2),
				UpdatedAt: "2026-12-15T16:00:00Z",
			}
		}

		DescribeTable("moves with what content depends on",
			func(ctx SpecContext, change func(*mergeRequest)) {
				mr := base()
				change(mr)
				Expect(detect(ctx, mr).Fingerprint).NotTo(Equal(detect(ctx, base()).Fingerprint))
			},
			Entry("the user note count", func(mr *mergeRequest) { mr.Notes++ }),
			Entry("an approver", func(mr *mergeRequest) { mr.Approvers = mr.Approvers[:1] }),
			Entry("a label", func(mr *mergeRequest) { mr.Labels = []string{"a"} }),
			Entry("the state", func(mr *mergeRequest) { mr.State = "closed" }),
			Entry("the draft flag", func(mr *mergeRequest) { mr.Draft = true }),
			Entry("the head", func(mr *mergeRequest) { mr.Head = "2fc992298122a6ec6f136a08ad719788a44555ee" }),
			Entry("labels a,b against a and b", func(mr *mergeRequest) { mr.Labels = []string{"a,b"} }),
			Entry("as many labels whose titles join the same", func(mr *mergeRequest) { mr.Labels = []string{"", "ab"} }),
		)

		It("does not move with updatedAt or the order of labels and approvers", func(ctx SpecContext) {
			mr := base()
			mr.UpdatedAt = "2026-12-15T17:00:00Z"
			mr.Labels = []string{"b", "a"}
			mr.Approvers = []map[string]any{mr.Approvers[1], mr.Approvers[0]}
			Expect(detect(ctx, mr).Fingerprint).To(Equal(detect(ctx, base()).Fingerprint))
		})
	})

	Describe("the rollup", func() {
		rollupOf := func(ctx SpecContext, mr *mergeRequest) string {
			GinkgoHelper()
			id := w.add("grp/app", mr)
			ds, _, err := w.client().Detect(ctx, []string{id})
			Expect(err).NotTo(HaveOccurred())
			Expect(ds[0].Err).NotTo(HaveOccurred())
			return ds[0].Rollup
		}
		pipeline := func(sha, status string, eventType any) map[string]any {
			return map[string]any{"sha": sha, "status": status, "mergeRequestEventType": eventType}
		}

		DescribeTable("is the head pipeline's status",
			func(ctx SpecContext, status string) {
				Expect(rollupOf(ctx, &mergeRequest{Project: 1, IID: 1, Head: head, Pipeline: pipeline(head, status, "DETACHED")})).
					To(Equal(status))
			},
			Entry(nil, "SUCCESS"), Entry(nil, "FAILED"), Entry(nil, "CANCELED"), Entry(nil, "SKIPPED"),
			Entry(nil, "MANUAL"), Entry(nil, "RUNNING"),
		)

		It("is the status of a branch pipeline at the head", func(ctx SpecContext) {
			Expect(rollupOf(ctx, &mergeRequest{Project: 1, IID: 1, Head: head, Pipeline: pipeline(head, "SUCCESS", nil)})).
				To(Equal("SUCCESS"))
		})

		DescribeTable("is none for a pipeline that did not run the head",
			func(ctx SpecContext, p map[string]any) {
				Expect(rollupOf(ctx, &mergeRequest{Project: 1, IID: 1, Head: head, Pipeline: p})).To(BeEmpty())
			},
			Entry("an older head's", pipeline("0689aaa072f7a7423ec5740a2c38cbc6214a3885", "FAILED", "DETACHED")),
			Entry("none", nil),
			Entry("a merged result's", pipeline(head, "FAILED", "MERGED_RESULT")),
			Entry("a merge train's", pipeline(head, "FAILED", "MERGE_TRAIN")),
			Entry("one of an event type not known", pipeline(head, "FAILED", "SOMETHING_NEW")),
		)

		It("reads a status outside the declaration as UNKNOWN", func(ctx SpecContext) {
			Expect(rollupOf(ctx, &mergeRequest{Project: 1, IID: 1, Head: head, Pipeline: pipeline(head, "EXPLODED", "DETACHED")})).
				To(Equal(forge.Unknown))
		})
	})

	It("matches the recorded shape of an aliased query over two namespaces", func(ctx SpecContext) {
		rec := recordedIn("10-aliased-projects.json", func(r recorded) bool {
			return strings.Contains(string(r.Body), `"a":{"nodes"`) && strings.Contains(string(r.Body), `"b":{"nodes"`)
		})
		var body struct {
			Data map[string]aliasRecorded `json:"data"`
		}
		Expect(json.Unmarshal(rec.Body, &body)).To(Succeed())
		var ids []string
		for _, alias := range body.Data {
			for _, p := range alias.Nodes {
				project, err := strconv.ParseInt(strings.TrimPrefix(p.ID, "gid://gitlab/Project/"), 10, 64)
				Expect(err).NotTo(HaveOccurred())
				for _, mr := range p.MergeRequests.Nodes {
					iid, err := strconv.Atoi(mr.IID)
					Expect(err).NotTo(HaveOccurred())
					ids = append(ids, w.add(p.FullPath, &mergeRequest{Project: project, IID: iid, State: mr.State, Head: head}))
				}
			}
		}
		Expect(ids).To(HaveLen(3))

		ds, _, err := w.client().Detect(ctx, ids)

		Expect(err).NotTo(HaveOccurred())
		for i, d := range ds {
			Expect(d.Err).NotTo(HaveOccurred())
			Expect(d.NodeID).To(Equal(ids[i]))
			Expect(d.State).To(Equal("opened"))
		}
		Expect(w.kinds()).To(Equal([]string{"snapshot"}))
	})

	It("quotes nothing a hostile answer holds in an error", func(ctx SpecContext) {
		ids := spread(map[int64]int{1: 1})
		w.onRequest(func(call, int) *answer {
			return &answer{Status: http.StatusOK, Body: hostile([]byte(`{"data": {"currentUser": {"username": "x"}, "a0": 7}}`))}
		})

		_, _, err := w.client().Detect(ctx, ids)

		Expect(err).To(MatchError(forge.ErrMalformed))
		Expect(err.Error()).NotTo(ContainSubstring(injected))
		Expect(errors.Is(err, forge.ErrNotFound)).To(BeFalse())
	})
})

type aliasRecorded struct {
	Nodes []struct {
		ID            string `json:"id"`
		FullPath      string `json:"fullPath"`
		MergeRequests struct {
			Nodes []struct {
				IID   string `json:"iid"`
				State string `json:"state"`
			} `json:"nodes"`
		} `json:"mergeRequests"`
	} `json:"nodes"`
}
