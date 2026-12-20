package gitlab

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// checksFragment selects a merge request's head and its head pipeline's
// jobs, the latest attempt of each.
const checksFragment = `fragment checks on MergeRequest {
  iid diffHeadSha
  headPipeline { sha status mergeRequestEventType
    jobs(retried: false, first: 100) { pageInfo { hasNextPage } nodes { name status allowFailure } } }
}
`

// checksQuery returns the checks query of n aliases.
func checksQuery(n int) string {
	return aliasedDocument(&spaceMergeRequests, n, "", "checks", checksFragment)
}

type jobNode struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	AllowFailure bool   `json:"allowFailure"`
}

type jobsPage struct {
	HasNextPage bool `json:"hasNextPage"`
}

type jobConnection struct {
	PageInfo *jobsPage  `json:"pageInfo"`
	Nodes    []*jobNode `json:"nodes"`
}

type checksPipeline struct {
	pipelineNode

	Jobs *jobConnection `json:"jobs"`
}

// checksNode is one merge request's head and head pipeline; the values
// nullable lists may be null.
type checksNode struct {
	IID          string          `json:"iid"`
	DiffHeadSha  *string         `json:"diffHeadSha"`
	HeadPipeline *checksPipeline `json:"headPipeline"`
}

// Checks reads, for each merge request in ds, its head and one check per
// job of its head pipeline, by one query per batch of at most checksAliases
// projects of at most perAlias merge requests each, keyed by node id. A
// pipeline of another commit, or none, gives no checks: none has reported
// on this head. A merged-results or merge-train pipeline gives no checks
// and Incomplete, so it is never reported. A head with more than 100 jobs
// is Incomplete. A merge request the client did not name, or the answer
// lacks, carries forge.ErrNotFound, as does an issue, which has no head;
// one of a failed batch, or one left unread after a refusal, carries
// forge.ErrBatchFailed wrapping the cause. Checks fails only when every
// batch failed.
func (c *Client) Checks(ctx context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
	ids := make([]string, len(ds))
	for i := range ds {
		ids[i] = ds[i].NodeID
	}
	units, foreign := group(ids)
	out := make(map[string]forge.HeadChecks, len(ids))
	for _, id := range foreign {
		out[id] = forge.HeadChecks{Err: errNotShown}
	}
	batched, unread := batches(units, []*numberSpace{&spaceMergeRequests},
		func(*numberSpace) int { return checksAliases })
	for _, u := range unread {
		for _, id := range u.ids {
			out[id] = forge.HeadChecks{Err: u.space.notShown}
		}
	}
	var r read
	fail := func(us []unit, err error) {
		for _, u := range us {
			for _, id := range u.ids {
				out[id] = forge.HeadChecks{Err: batchFailed(err)}
			}
		}
	}
	send := func(us []unit) error { return c.checksBatch(ctx, us, out) }
	for _, batch := range batched {
		r.batch(ctx, batch, send, fail)
	}
	if !r.anyOK && r.firstErr != nil {
		return nil, fmt.Errorf("reading checks: %w", r.firstErr)
	}
	return out, nil
}

func (c *Client) checksBatch(ctx context.Context, units []unit, out map[string]forge.HeadChecks) error {
	var raw map[string]json.RawMessage
	if err := c.query(ctx, checksQuery(len(units)), aliasedVariables(units), &raw); err != nil {
		return fmt.Errorf("reading the checks of %d merge requests: %w", countIDs(units), err)
	}
	answers, err := decodeAliases(raw, units)
	if err != nil {
		return err
	}
	for i, u := range units {
		for j, id := range u.ids {
			mr, ok := answers[i].byIID[u.iids[j]]
			if !ok {
				out[id] = forge.HeadChecks{Err: errNotShown}
				continue
			}
			var n checksNode
			if err := decode(mr, &n); err != nil {
				out[id] = forge.HeadChecks{Err: fmt.Errorf("decoding a merge request's checks: %w", err)}
				continue
			}
			out[id] = n.headChecks()
		}
	}
	return nil
}

// headChecks is n's head and the checks of its head pipeline.
func (n checksNode) headChecks() forge.HeadChecks {
	var hc forge.HeadChecks
	if n.DiffHeadSha != nil {
		hc.HeadOID = *n.DiffHeadSha
	}
	p := n.HeadPipeline
	switch {
	case p == nil || hc.HeadOID == "" || p.SHA != hc.HeadOID:
		return hc
	case !ownHead(p.MergeRequestEventType):
		hc.Incomplete = true
		return hc
	}
	hc.Incomplete = p.Jobs.PageInfo.HasNextPage
	for _, j := range p.Jobs.Nodes {
		hc.Checks = append(hc.Checks, j.check())
	}
	slices.SortStableFunc(hc.Checks, func(a, b forge.Check) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Status, b.Status))
	})
	return hc
}

// check is j as a check, in the classes the declaration's CI sets place. A
// successful or skipped job passes. A failed or canceled job allowed
// to fail is an allowed failure. A manual job allowed to fail is optional:
// it neither waits nor holds back a pass; one not allowed to fail blocks,
// awaiting. A canceled job not allowed to fail concludes in no declared
// set, so it holds back green and reports no failure.
func (j jobNode) check() forge.Check {
	ch := forge.Check{Name: j.Name, Status: known(j.Status, statuses)}
	switch ch.Status {
	case "SUCCESS", "SKIPPED":
		ch.Conclusion = ch.Status
	case "FAILED", "CANCELED":
		ch.Conclusion = ch.Status
		if j.AllowFailure {
			ch.Conclusion = "ALLOWED_FAILURE"
		}
	case "MANUAL":
		if j.AllowFailure {
			ch.Status, ch.Conclusion = "SKIPPED", "OPTIONAL"
		}
	}
	return ch
}
