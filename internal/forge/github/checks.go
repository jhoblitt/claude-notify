package github

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// checksBatchSize is the most pull requests one CI query carries.
const checksBatchSize = 50

const checksFields = `{ ... on PullRequest { commits(last: 1) { nodes { commit { oid statusCheckRollup {
    contexts(first: 100) { totalCount nodes {
      __typename
      ... on CheckRun { name status conclusion startedAt completedAt }
      ... on StatusContext { context state createdAt }
    } }
  } } } } } }`

// The closed vocabularies of GitHub's check-run and commit-status enums; a
// value outside one becomes forge.Unknown.
var (
	checkStatuses    = []string{"REQUESTED", "QUEUED", "IN_PROGRESS", "COMPLETED", "WAITING", "PENDING"}
	checkConclusions = []string{
		"", "ACTION_REQUIRED", "TIMED_OUT", "CANCELLED", "FAILURE", "SUCCESS", //nolint:misspell // GitHub's spelling
		"NEUTRAL", "SKIPPED", "STARTUP_FAILURE", "STALE",
	}
	// statusChecks maps a commit status's state onto the check-run
	// vocabulary: a pending status is a running check, and an expected one,
	// which has not reported at all, is a queued check.
	statusChecks = map[string]forge.Check{
		"SUCCESS":  {Status: "COMPLETED", Conclusion: "SUCCESS"},
		"FAILURE":  {Status: "COMPLETED", Conclusion: "FAILURE"},
		"ERROR":    {Status: "COMPLETED", Conclusion: "ERROR"},
		"PENDING":  {Status: "IN_PROGRESS"},
		"EXPECTED": {Status: "QUEUED"},
	}
)

// Checks reads, for each pull request in ds, its current head commit and
// that commit's checks and commit statuses, at most 100 per head, with one
// query per batch of at most 50 pull requests. The result is keyed by node
// id; issues are not read. A pull request GitHub reports an error for, or
// whose response is malformed, carries the error in Err, and so does every
// pull request of a batch whose request failed as a whole, its error
// matching forge.ErrBatchFailed. A head with more checks than were read, or with
// a check of a type the client does not know, is Incomplete. Each head's
// checks are ordered by name, and checks sharing a name by the time they
// last started or finished, a check with no such time last. Checks fails
// only when the context is done or every batch failed, and then returns no
// result.
func (c *Client) Checks(ctx context.Context, ds []forge.Detection) (map[string]forge.HeadChecks, error) {
	var ids []string
	for i := range ds {
		if ds[i].Kind == forge.Change {
			ids = append(ids, ds[i].NodeID)
		}
	}
	out := make(map[string]forge.HeadChecks, len(ids))
	var (
		firstErr error
		anyOK    bool
	)
	for batch := range slices.Chunk(ids, checksBatchSize) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("reading checks: %w", err)
		}
		err := c.checksBatch(ctx, batch, out)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("reading checks: %w", ctxErr)
			}
			if firstErr == nil {
				firstErr = err
			}
			for _, id := range batch {
				out[id] = forge.HeadChecks{Err: fmt.Errorf("%w: %w", forge.ErrBatchFailed, err)}
			}
			continue
		}
		anyOK = true
	}
	if !anyOK && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func (c *Client) checksBatch(ctx context.Context, ids []string, out map[string]forge.HeadChecks) error {
	var doc strings.Builder
	vars := make(map[string]any, len(ids))
	aliases := make(map[string]bool, len(ids))
	doc.WriteString("query(")
	for i, id := range ids {
		if i > 0 {
			doc.WriteString(", ")
		}
		fmt.Fprintf(&doc, "$id%d: ID!", i)
		vars["id"+strconv.Itoa(i)] = id
	}
	doc.WriteString(") {\n")
	for i := range ids {
		aliases["t"+strconv.Itoa(i)] = true
		fmt.Fprintf(&doc, "  t%d: node(id: $id%d) %s\n", i, i, checksFields)
	}
	doc.WriteString("}")

	data, gqlErrs, err := c.graphQL(ctx, doc.String(), vars)
	if err != nil {
		return fmt.Errorf("reading checks of %d pull requests: %w", len(ids), err)
	}
	threadErrs := make(map[string]error, len(gqlErrs))
	for _, e := range gqlErrs {
		alias := e.alias()
		if !aliases[alias] {
			return fmt.Errorf("reading checks of %d pull requests: %w", len(ids), e.err())
		}
		if _, seen := threadErrs[alias]; !seen {
			threadErrs[alias] = e.err()
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return fmt.Errorf("reading checks of %d pull requests: %w: no data", len(ids), forge.ErrMalformed)
	}
	for i, id := range ids {
		alias := "t" + strconv.Itoa(i)
		if err := threadErrs[alias]; err != nil {
			out[id] = forge.HeadChecks{Err: err}
			continue
		}
		if isNull(fields[alias]) {
			out[id] = forge.HeadChecks{Err: fmt.Errorf("reading checks of %s: %w", id, forge.ErrNotFound)}
			continue
		}
		hc, err := decodeHeadChecks(fields[alias])
		if err != nil {
			hc = forge.HeadChecks{Err: fmt.Errorf("reading checks of %s: %w", id, err)}
		}
		out[id] = hc
	}
	return nil
}

type checkNode struct {
	Typename    string     `json:"__typename"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	StartedAt   *time.Time `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt"`
	Context     string     `json:"context"`
	State       string     `json:"state"`
	CreatedAt   *time.Time `json:"createdAt"`
}

// decodeHeadChecks reads one pull request's head and its checks. A status,
// conclusion or state outside its closed vocabulary becomes forge.Unknown on that
// check alone; a check of an unknown type is left out and makes the set
// incomplete.
func decodeHeadChecks(raw json.RawMessage) (forge.HeadChecks, error) {
	var n struct {
		Commits *struct {
			Nodes []struct {
				Commit struct {
					OID               string `json:"oid"`
					StatusCheckRollup *struct {
						Contexts struct {
							TotalCount int         `json:"totalCount"`
							Nodes      []checkNode `json:"nodes"`
						} `json:"contexts"`
					} `json:"statusCheckRollup"`
				} `json:"commit"`
			} `json:"nodes"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(raw, &n); err != nil {
		return forge.HeadChecks{}, fmt.Errorf("%w: undecodable checks", forge.ErrMalformed)
	}
	if n.Commits == nil || len(n.Commits.Nodes) == 0 {
		return forge.HeadChecks{}, fmt.Errorf("%w: no head commit", forge.ErrMalformed)
	}
	head := n.Commits.Nodes[len(n.Commits.Nodes)-1].Commit
	out := forge.HeadChecks{HeadOID: head.OID, Checks: []forge.Check{}}
	if head.StatusCheckRollup == nil {
		return out, nil
	}
	type timed struct {
		check forge.Check
		at    *time.Time
	}
	contexts := head.StatusCheckRollup.Contexts
	out.Incomplete = contexts.TotalCount > len(contexts.Nodes)
	var checks []timed
	for _, cn := range contexts.Nodes {
		switch cn.Typename {
		case "CheckRun":
			var conclusion string
			if cn.Conclusion != nil {
				conclusion = known(*cn.Conclusion, checkConclusions)
			}
			at := cn.CompletedAt
			if at == nil {
				at = cn.StartedAt
			}
			checks = append(checks, timed{forge.Check{Name: cn.Name, Status: known(cn.Status, checkStatuses), Conclusion: conclusion}, at})
		case "StatusContext":
			c, ok := statusChecks[cn.State]
			if !ok {
				c = forge.Check{Status: "COMPLETED", Conclusion: forge.Unknown}
			}
			c.Name = cn.Context
			checks = append(checks, timed{c, cn.CreatedAt})
		default:
			out.Incomplete = true
		}
	}
	slices.SortStableFunc(checks, func(a, b timed) int {
		if c := strings.Compare(a.check.Name, b.check.Name); c != 0 {
			return c
		}
		switch {
		case a.at == nil && b.at == nil:
			return 0
		case a.at == nil:
			return 1
		case b.at == nil:
			return -1
		}
		return a.at.Compare(*b.at)
	})
	for _, t := range checks {
		out.Checks = append(out.Checks, t.check)
	}
	return out, nil
}
