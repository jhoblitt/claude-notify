package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// detectBatchSize is the most node ids one detection query carries; C15's
// one-point cost was measured at 50.
const detectBatchSize = 50

// threadFields selects the Detection fields of a pull request or an issue.
const threadFields = `{ __typename ...pullRequestFields ...issueFields }`

const threadFragments = `
fragment pullRequestFields on PullRequest {
  id number url state isDraft updatedAt headRefOid reviewDecision viewerDidAuthor
  repository { id nameWithOwner }
  labels(first: 20) { totalCount nodes { name } }
  commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
}
fragment issueFields on Issue {
  id number url state updatedAt viewerDidAuthor
  repository { id nameWithOwner }
  labels(first: 20) { totalCount nodes { name } }
}`

// resolveQuery reads one thread by its name: the Detection fields, and when it
// was created, which only a resolve asks for.
const resolveQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { issueOrPullRequest(number: $number) {
    __typename ...pullRequestFields ...issueFields
    ... on PullRequest { createdAt }
    ... on Issue { createdAt }
  } }
}` + threadFragments

// The closed vocabularies of GitHub's enums; anything else is malformed.
var (
	pullRequestStates = []string{"OPEN", "CLOSED", "MERGED"}
	issueStates       = []string{"OPEN", "CLOSED"}
	reviewDecisions   = []string{"", "APPROVED", "CHANGES_REQUESTED", "REVIEW_REQUIRED"}
	rollupStates      = []string{"", "SUCCESS", "FAILURE", "PENDING", "ERROR", "EXPECTED"}
)

// Detect reads the Detection of every node id, in input order, with one
// query per batch of at most 50. An advisory's node id is never sent: its
// detection carries forge.ErrDeferred, and the other ids are batched as
// though it were not there. A thread GitHub reports an error for carries it
// in Err, and so does every thread of a batch whose request failed as a
// whole, its error matching forge.ErrBatchFailed. Detect fails only when
// the context is done before a batch is sent or while one is in flight, or
// when every batch failed; when it fails it returns no detections. The
// Budget is the one the last successful batch reported.
func (c *Client) Detect(ctx context.Context, nodeIDs []string) ([]forge.Detection, forge.Budget, error) {
	threads := make([]string, 0, len(nodeIDs))
	for _, id := range nodeIDs {
		if _, _, ok := SplitAdvisoryID(id); !ok {
			threads = append(threads, id)
		}
	}
	got, budget, err := c.detectThreads(ctx, threads)
	if err != nil {
		return nil, forge.Budget{}, err
	}
	if len(threads) == len(nodeIDs) {
		return got, budget, nil
	}
	out := make([]forge.Detection, 0, len(nodeIDs))
	for _, id := range nodeIDs {
		if _, _, ok := SplitAdvisoryID(id); ok {
			out = append(out, forge.Detection{NodeID: id, Err: fmt.Errorf("reading node %s: %w", id, forge.ErrDeferred)})
			continue
		}
		out = append(out, got[0])
		got = got[1:]
	}
	return out, budget, nil
}

// detectThreads is Detect of pull requests' and issues' node ids.
func (c *Client) detectThreads(ctx context.Context, nodeIDs []string) ([]forge.Detection, forge.Budget, error) {
	out := make([]forge.Detection, 0, len(nodeIDs))
	var (
		budget   forge.Budget
		firstErr error
		anyOK    bool
	)
	for batch := range slices.Chunk(nodeIDs, detectBatchSize) {
		if err := ctx.Err(); err != nil {
			return nil, forge.Budget{}, fmt.Errorf("detecting threads: %w", err)
		}
		got, b, err := c.detectBatch(ctx, batch)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, forge.Budget{}, fmt.Errorf("detecting threads: %w", ctxErr)
			}
			if firstErr == nil {
				firstErr = err
			}
			for _, id := range batch {
				out = append(out, forge.Detection{NodeID: id, Err: fmt.Errorf("%w: %w", forge.ErrBatchFailed, err)})
			}
			continue
		}
		out = append(out, got...)
		budget, anyOK = b, true
	}
	if !anyOK && firstErr != nil {
		return nil, forge.Budget{}, firstErr
	}
	return out, budget, nil
}

func (c *Client) detectBatch(ctx context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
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
	doc.WriteString(") {\n  rateLimit { remaining resetAt }\n")
	for i := range ids {
		alias := "t" + strconv.Itoa(i)
		aliases[alias] = true
		fmt.Fprintf(&doc, "  %s: node(id: $id%d) %s\n", alias, i, threadFields)
	}
	doc.WriteString("}" + threadFragments)

	data, gqlErrs, err := c.graphQL(ctx, doc.String(), vars)
	if err != nil {
		return nil, forge.Budget{}, fmt.Errorf("detecting %d threads: %w", len(ids), err)
	}
	threadErrs := make(map[string]error)
	for _, e := range gqlErrs {
		alias := e.alias()
		if !aliases[alias] {
			return nil, forge.Budget{}, fmt.Errorf("detecting %d threads: %w", len(ids), e.err())
		}
		if _, seen := threadErrs[alias]; !seen {
			threadErrs[alias] = e.err()
		}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, forge.Budget{}, fmt.Errorf("detecting %d threads: %w: no data", len(ids), forge.ErrMalformed)
	}
	var rate struct {
		Remaining int       `json:"remaining"`
		ResetAt   time.Time `json:"resetAt"`
	}
	if raw, ok := fields["rateLimit"]; ok && !isNull(raw) {
		if err := json.Unmarshal(raw, &rate); err != nil {
			return nil, forge.Budget{}, fmt.Errorf("detecting %d threads: %w: rate limit", len(ids), forge.ErrMalformed)
		}
	}

	out := make([]forge.Detection, len(ids))
	for i, id := range ids {
		alias := "t" + strconv.Itoa(i)
		if err := threadErrs[alias]; err != nil {
			out[i] = forge.Detection{NodeID: id, Err: err}
			continue
		}
		d, err := decodeThread(fields[alias])
		if err == nil && d.NodeID != id {
			err = fmt.Errorf("%w: node id is not the one requested", forge.ErrMalformed)
		}
		if err != nil {
			out[i] = forge.Detection{NodeID: id, Err: fmt.Errorf("reading node %s: %w", id, err)}
			continue
		}
		out[i] = d
	}
	return out, forge.Budget{Remaining: rate.Remaining, ResetAt: rate.ResetAt}, nil
}

// Resolve reads the Detection of the thread ref names, which fills in its
// node id, repository id and kind; an advisory's as resolveAdvisory reads
// it.
func (c *Client) Resolve(ctx context.Context, ref forge.ThreadRef) (forge.Detection, error) {
	if ref.Space == AdvisorySpace {
		return c.resolveAdvisory(ctx, ref)
	}
	owner, name, ok := splitRepo(ref.Repo)
	if !ok {
		return forge.Detection{}, fmt.Errorf("resolving %s: repository is not owner/name", ref)
	}
	vars := map[string]any{"owner": owner, "name": name, "number": ref.Number}
	data, gqlErrs, err := c.graphQL(ctx, resolveQuery, vars)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w", ref, err)
	}
	if len(gqlErrs) > 0 {
		errs := make([]error, len(gqlErrs))
		for i, e := range gqlErrs {
			errs[i] = e.err()
		}
		return forge.Detection{}, fmt.Errorf("resolving %s: %w", ref, errors.Join(errs...))
	}
	var out struct {
		Repository *struct {
			IssueOrPullRequest json.RawMessage `json:"issueOrPullRequest"`
		} `json:"repository"`
	}
	if err = json.Unmarshal(data, &out); err != nil {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w: undecodable response", ref, forge.ErrMalformed)
	}
	if out.Repository == nil {
		return forge.Detection{}, fmt.Errorf("resolving %s: repository %w", ref, forge.ErrNotFound)
	}
	d, err := decodeThread(out.Repository.IssueOrPullRequest)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving %s: %w", ref, err)
	}
	return d, nil
}

type threadNode struct {
	Typename        string    `json:"__typename"`
	ID              string    `json:"id"`
	Number          int       `json:"number"`
	URL             string    `json:"url"`
	State           string    `json:"state"`
	IsDraft         bool      `json:"isDraft"`
	UpdatedAt       time.Time `json:"updatedAt"`
	CreatedAt       time.Time `json:"createdAt"`
	HeadRefOid      string    `json:"headRefOid"`
	ReviewDecision  string    `json:"reviewDecision"`
	ViewerDidAuthor bool      `json:"viewerDidAuthor"`
	Repository      struct {
		ID            string `json:"id"`
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Labels struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					State string `json:"state"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// decodeThread turns one pull request or issue node into a Detection,
// refusing any enum value outside its closed vocabulary.
func decodeThread(raw json.RawMessage) (forge.Detection, error) {
	if isNull(raw) {
		return forge.Detection{}, forge.ErrNotFound
	}
	var n threadNode
	if err := json.Unmarshal(raw, &n); err != nil {
		return forge.Detection{}, fmt.Errorf("%w: undecodable thread", forge.ErrMalformed)
	}
	u, err := url.Parse(n.URL)
	if err != nil || u.Host == "" {
		return forge.Detection{}, fmt.Errorf("%w: thread url", forge.ErrMalformed)
	}
	d := forge.Detection{
		Ref:            forge.ThreadRef{Host: u.Host, Repo: n.Repository.NameWithOwner, Number: n.Number},
		NodeID:         n.ID,
		RepoID:         n.Repository.ID,
		UpdatedAt:      n.UpdatedAt,
		CreatedAt:      n.CreatedAt,
		ViewerIsAuthor: n.ViewerDidAuthor,
	}
	for _, l := range n.Labels.Nodes {
		d.Labels = append(d.Labels, l.Name)
	}
	d.LabelsTruncated = n.Labels.TotalCount > len(n.Labels.Nodes)
	switch n.Typename {
	case "PullRequest":
		d.Kind = forge.Change
		if !slices.Contains(pullRequestStates, n.State) {
			return forge.Detection{}, fmt.Errorf("%w: pull request state", forge.ErrMalformed)
		}
		if !slices.Contains(reviewDecisions, n.ReviewDecision) {
			return forge.Detection{}, fmt.Errorf("%w: review decision", forge.ErrMalformed)
		}
		var rollup string
		if nodes := n.Commits.Nodes; len(nodes) > 0 && nodes[len(nodes)-1].Commit.StatusCheckRollup != nil {
			rollup = nodes[len(nodes)-1].Commit.StatusCheckRollup.State
		}
		if !slices.Contains(rollupStates, rollup) {
			return forge.Detection{}, fmt.Errorf("%w: rollup state", forge.ErrMalformed)
		}
		d.State, d.Draft, d.HeadOID, d.ReviewDecision, d.Rollup = n.State, n.IsDraft, n.HeadRefOid, n.ReviewDecision, rollup
	case "Issue":
		d.Kind = forge.Issue
		if !slices.Contains(issueStates, n.State) {
			return forge.Detection{}, fmt.Errorf("%w: issue state", forge.ErrMalformed)
		}
		d.State = n.State
	default:
		return forge.Detection{}, fmt.Errorf("%w: node is not a pull request or issue", forge.ErrMalformed)
	}
	return d, nil
}

func isNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

// known returns v when it is in vocabulary, and forge.Unknown otherwise.
func known(v string, vocabulary []string) string {
	if slices.Contains(vocabulary, v) {
		return v
	}
	return forge.Unknown
}
