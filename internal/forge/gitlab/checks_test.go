package gitlab_test

import (
	"fmt"
	"net/http"
	"strconv"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
)

func job(name, status string, allowFailure bool) map[string]any {
	return map[string]any{"name": name, "status": status, "allowFailure": allowFailure}
}

func detached(sha, status string) map[string]any {
	return map[string]any{"sha": sha, "status": status, "mergeRequestEventType": "DETACHED"}
}

var _ = Describe("Checks", func() {
	var w *world

	BeforeEach(func() { w = newWorld() })

	checksOf := func(ctx SpecContext, mr *mergeRequest) forge.HeadChecks {
		GinkgoHelper()
		id := w.add("grp/sub/app", mr)
		res, err := w.client().Checks(ctx, []forge.Detection{{NodeID: id, Kind: forge.Change}})
		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(HaveKey(id))
		Expect(res[id].Err).NotTo(HaveOccurred())
		return res[id]
	}

	It("reads the recorded seed pipeline's jobs into their classes", func(ctx SpecContext) {
		p := as[map[string]any](recordedAt("08-jobs.json", "seed_pipeline_retried_false", "body", "data", "project", "mergeRequest", "headPipeline"))
		jobs := nodesAt("08-jobs.json", "seed_pipeline_retried_false", "body", "data", "project", "mergeRequest", "headPipeline", "jobs", "nodes")
		sha := as[string](p["sha"])

		hc := checksOf(ctx, &mergeRequest{Project: 1, IID: 2, Head: sha, Pipeline: detached(sha, as[string](p["status"])), Jobs: jobs})

		Expect(hc).To(Equal(forge.HeadChecks{HeadOID: sha, Checks: []forge.Check{
			{Name: "allowed-to-fail", Status: "FAILED", Conclusion: "ALLOWED_FAILURE"},
			{Name: "failing", Status: "FAILED", Conclusion: "FAILED"},
			{Name: "manual", Status: "SKIPPED", Conclusion: "OPTIONAL"},
			{Name: "on-failure", Status: "SUCCESS", Conclusion: "SUCCESS"},
			{Name: "passing", Status: "SUCCESS", Conclusion: "SUCCESS"},
		}}))
		Expect(w.seen()[0].Document).To(ContainSubstring("jobs(retried: false, first: 100)"))
	})

	It("reads the recorded latest attempt of a retried job only", func(ctx SpecContext) {
		jobs := nodesAt("08-jobs.json", "after_retrying_failing_retried_false", "body", "data", "project", "mergeRequest", "headPipeline", "jobs", "nodes")

		hc := checksOf(ctx, &mergeRequest{Project: 1, IID: 2, Head: head, Pipeline: detached(head, "FAILED"), Jobs: jobs})

		Expect(hc.Checks).To(HaveLen(5))
		Expect(hc.Checks).To(ContainElement(forge.Check{Name: "failing", Status: "FAILED", Conclusion: "FAILED"}))
	})

	It("classifies an optional manual job as passing and a blocking one as awaiting", func(ctx SpecContext) {
		jobs := nodesAt("08-jobs.json", "blocking_manual", "body", "data", "project", "mergeRequest", "headPipeline", "jobs", "nodes")
		jobs = append(jobs, job("optional", "MANUAL", true))

		hc := checksOf(ctx, &mergeRequest{Project: 1, IID: 2, Head: head, Pipeline: detached(head, "MANUAL"), Jobs: jobs})

		ci := gitlab.Declaration().CI
		classes := map[string]forge.CheckClass{}
		for _, ch := range hc.Checks {
			classes[ch.Name] = ci.Classify(ch)
		}
		Expect(classes).To(Equal(map[string]forge.CheckClass{
			"blocking-manual": forge.CheckAwaiting, "optional": forge.CheckPassed, "passing": forge.CheckPassed,
		}))
	})

	DescribeTable("reads a job",
		func(ctx SpecContext, j map[string]any, want forge.Check, class forge.CheckClass) {
			hc := checksOf(ctx, &mergeRequest{Project: 1, IID: 2, Head: head, Pipeline: detached(head, "RUNNING"), Jobs: []map[string]any{j}})

			Expect(hc.Checks).To(Equal([]forge.Check{want}))
			Expect(gitlab.Declaration().CI.Classify(hc.Checks[0])).To(Equal(class))
		},
		Entry("a success", job("j", "SUCCESS", false), forge.Check{Name: "j", Status: "SUCCESS", Conclusion: "SUCCESS"}, forge.CheckPassed),
		Entry("a failure", job("j", "FAILED", false), forge.Check{Name: "j", Status: "FAILED", Conclusion: "FAILED"}, forge.CheckFailed),
		Entry("an allowed failure", job("j", "FAILED", true), forge.Check{Name: "j", Status: "FAILED", Conclusion: "ALLOWED_FAILURE"}, forge.CheckPassed),
		Entry("a cancel allowed to fail", job("j", "CANCELED", true), forge.Check{Name: "j", Status: "CANCELED", Conclusion: "ALLOWED_FAILURE"}, forge.CheckPassed),
		Entry("a cancel", job("j", "CANCELED", false), forge.Check{Name: "j", Status: "CANCELED", Conclusion: "CANCELED"}, forge.CheckOther),
		Entry("a skipped on_failure job", job("j", "SKIPPED", false), forge.Check{Name: "j", Status: "SKIPPED", Conclusion: "SKIPPED"}, forge.CheckPassed),
		Entry("an optional manual job", job("j", "MANUAL", true), forge.Check{Name: "j", Status: "SKIPPED", Conclusion: "OPTIONAL"}, forge.CheckPassed),
		Entry("a blocking manual job", job("j", "MANUAL", false), forge.Check{Name: "j", Status: "MANUAL"}, forge.CheckAwaiting),
		Entry("a running job", job("j", "RUNNING", false), forge.Check{Name: "j", Status: "RUNNING"}, forge.CheckRunning),
		Entry("a status outside the declaration", job("j", injected, false), forge.Check{Name: "j", Status: forge.Unknown}, forge.CheckQueued),
	)

	DescribeTable("reads no checks of a pipeline that did not run the head",
		func(ctx SpecContext, p map[string]any, incomplete bool) {
			hc := checksOf(ctx, &mergeRequest{Project: 1, IID: 2, Head: head, Pipeline: p, Jobs: []map[string]any{job("j", "FAILED", false)}})

			Expect(hc).To(Equal(forge.HeadChecks{HeadOID: head, Incomplete: incomplete}))
		},
		Entry("an older head's", detached("0689aaa072f7a7423ec5740a2c38cbc6214a3885", "FAILED"), false),
		Entry("none", nil, false),
		Entry("a merged result's", map[string]any{"sha": head, "status": "FAILED", "mergeRequestEventType": "MERGED_RESULT"}, true),
		Entry("a merge train's", map[string]any{"sha": head, "status": "FAILED", "mergeRequestEventType": "MERGE_TRAIN"}, true),
	)

	It("marks a pipeline of more than 100 jobs incomplete", func(ctx SpecContext) {
		var jobs []map[string]any
		for i := range 100 {
			jobs = append(jobs, job("j"+strconv.Itoa(i), "SUCCESS", false))
		}

		hc := checksOf(ctx, &mergeRequest{Project: 1, IID: 2, Head: head, Pipeline: detached(head, "SUCCESS"), Jobs: jobs, JobsNext: true})

		Expect(hc.Incomplete).To(BeTrue())
		Expect(hc.Checks).To(HaveLen(100))
	})

	It("reads in batches of three projects and gives each request its own", func(ctx SpecContext) {
		var ds []forge.Detection
		for p := range int64(4) {
			for i := range 2 {
				ds = append(ds, forge.Detection{NodeID: w.add(fmt.Sprintf("p/%d", p+1), &mergeRequest{
					Project: p + 1, IID: i + 1, Head: head, Pipeline: detached(head, "SUCCESS"), Jobs: []map[string]any{job("j", "SUCCESS", false)},
				})})
			}
		}

		res, err := w.client().Checks(ctx, ds)

		Expect(err).NotTo(HaveOccurred())
		Expect(res).To(HaveLen(8))
		for _, d := range ds {
			Expect(res[d.NodeID].Err).NotTo(HaveOccurred())
			Expect(res[d.NodeID].Checks).To(HaveLen(1))
		}
		Expect(w.kinds()).To(Equal([]string{"checks", "checks"}))
		_, threeAliases := w.seen()[0].Variables["p2"]
		Expect(threeAliases).To(BeTrue())
	})

	It("fails every merge request of a batch answering one not asked for, and no other batch", func(ctx SpecContext) {
		var ds []forge.Detection
		for p := range int64(4) {
			ds = append(ds, forge.Detection{NodeID: w.add(fmt.Sprintf("p/%d", p+1), &mergeRequest{Project: p + 1, IID: 1, Head: head})})
		}
		w.onRequest(func(c call, n int) *answer {
			if n != 0 {
				return nil
			}
			w.mu.Lock()
			a := w.answer(c)
			w.mu.Unlock()
			body := editedBody(a.Body, func(d map[string]any) { firstMR(d, "a0")["iid"] = "8" })
			return &answer{Status: a.Status, Header: a.Header, Body: body}
		})

		res, err := w.client().Checks(ctx, ds)

		Expect(err).NotTo(HaveOccurred())
		for _, d := range ds[:3] {
			Expect(res[d.NodeID].Err).To(MatchError(forge.ErrBatchFailed))
			Expect(res[d.NodeID].Err).To(MatchError(forge.ErrMalformed))
			Expect(res[d.NodeID].Err).To(MatchError("batch request failed: malformed response: a merge request not asked for"))
			Expect(res[d.NodeID].Err).NotTo(MatchError(forge.ErrNotFound))
		}
		Expect(res[ds[3].NodeID].Err).NotTo(HaveOccurred())
		Expect(w.kinds()).To(Equal([]string{"checks", "checks"}))
	})

	It("carries a refusal to every batch after it, and a lacking or foreign one as not found", func(ctx SpecContext) {
		var ds []forge.Detection
		for p := range int64(7) {
			ds = append(ds, forge.Detection{NodeID: w.add(fmt.Sprintf("p/%d", p+1), &mergeRequest{Project: p + 1, IID: 1, Head: head})})
		}
		ds = append(ds, forge.Detection{NodeID: nodeID(1, 9)}, forge.Detection{NodeID: "x"})
		c := w.refusingClient(func(n int) error {
			if n == 1 {
				return fmt.Errorf("refused: %w", pace.ErrNoSlot)
			}
			return nil
		})

		res, err := c.Checks(ctx, ds)

		Expect(err).NotTo(HaveOccurred())
		Expect(res[ds[0].NodeID].Err).NotTo(HaveOccurred())
		for _, d := range ds[3:7] {
			Expect(res[d.NodeID].Err).To(MatchError(pace.ErrNoSlot))
			Expect(res[d.NodeID].Err).To(MatchError(forge.ErrBatchFailed))
		}
		Expect(res[ds[7].NodeID].Err).To(MatchError(forge.ErrNotFound))
		Expect(res["x"].Err).To(MatchError(forge.ErrNotFound))
		Expect(w.kinds()).To(Equal([]string{"checks"}))
	})

	It("halves a batch answered with an error, then fails what fails again", func(ctx SpecContext) {
		var ds []forge.Detection
		for p := range int64(3) {
			ds = append(ds, forge.Detection{NodeID: w.add(fmt.Sprintf("p/%d", p+1), &mergeRequest{Project: p + 1, IID: 1, Head: head})})
		}
		w.onRequest(func(c call, _ int) *answer {
			if _, two := c.Variables["p1"]; two {
				return graphQLError()
			}
			return nil
		})

		res, err := w.client().Checks(ctx, ds)

		Expect(err).NotTo(HaveOccurred())
		Expect(w.kinds()).To(Equal([]string{"checks", "checks", "checks"}))
		Expect(res[ds[0].NodeID].Err).To(MatchError(forge.ErrBatchFailed))
		Expect(res[ds[1].NodeID].Err).To(MatchError(forge.ErrBatchFailed))
		Expect(res[ds[2].NodeID].Err).NotTo(HaveOccurred())
	})

	It("fails when every batch failed, quoting nothing the server sent", func(ctx SpecContext) {
		ds := []forge.Detection{{NodeID: w.add("p/1", &mergeRequest{Project: 1, IID: 1, Head: head})}}
		w.onRequest(func(call, int) *answer { return status(http.StatusTooManyRequests) })

		res, err := w.client().Checks(ctx, ds)

		Expect(res).To(BeNil())
		Expect(err).To(MatchError(ContainSubstring("status 429")))
		Expect(err.Error()).NotTo(ContainSubstring(injected))
	})
})
