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
// query per batch of at most 50 aliases, and then reads the advisories
// among them (readAdvisories). A pull request or an issue takes an alias,
// and so does each repository a batch's advisories are in; a batch that
// holds an advisory also asks for the viewer. A thread GitHub reports an
// error for carries it in Err, an advisory the error GitHub reports for
// its repository's alias, and so does every thread of a batch whose
// request failed as a whole, its error matching forge.ErrBatchFailed.
// Detect fails only when the context is done before a query is sent or
// while one is in flight, or when every batch failed; when it fails it
// returns no detections. A context that ends during the advisory reads
// defers only the advisories not yet read, with its error. The Budget is
// the one the last successful batch reported, or the REST budget the
// advisory answers last reported when its reset is ahead and it is lower.
func (c *Client) Detect(ctx context.Context, nodeIDs []string) ([]forge.Detection, forge.Budget, error) {
	out := make([]forge.Detection, 0, len(nodeIDs))
	sites := map[string]advisorySite{}
	var (
		budget   forge.Budget
		firstErr error
		anyOK    bool
	)
	for _, batch := range detectBatches(nodeIDs) {
		if err := ctx.Err(); err != nil {
			return nil, forge.Budget{}, fmt.Errorf("detecting threads: %w", err)
		}
		got, b, err := c.detectBatch(ctx, batch, sites)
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
	c.readAdvisories(ctx, nodeIDs, out, sites)
	return out, c.lower(budget), nil
}

// detectBatches splits ids, in order, into batches of at most
// detectBatchSize aliases: one for each pull request's or issue's id, and
// one for each repository the batch's advisories are in. With no advisory
// among ids they are runs of detectBatchSize.
func detectBatches(ids []string) [][]string {
	var (
		out     [][]string
		batch   []string
		repos   map[string]bool
		aliases int
	)
	for _, id := range ids {
		repoID, _, isAdvisory := SplitAdvisoryID(id)
		if aliases == detectBatchSize && (!isAdvisory || !repos[repoID]) {
			out, batch, repos, aliases = append(out, batch), nil, nil, 0
		}
		batch = append(batch, id)
		switch {
		case !isAdvisory:
			aliases++
		case !repos[repoID]:
			if repos == nil {
				repos = map[string]bool{}
			}
			repos[repoID] = true
			aliases++
		}
	}
	if len(batch) > 0 {
		out = append(out, batch)
	}
	return out
}

// detectBatch reads ids with one query: each pull request's or issue's
// node, and for the advisories each repository's node and the viewer. An
// advisory found in its repository gets a detection with its node id alone
// and its site in sites, for readAdvisories to complete; one whose
// repository was not is given that error.
func (c *Client) detectBatch(ctx context.Context, ids []string, sites map[string]advisorySite) ([]forge.Detection, forge.Budget, error) {
	var (
		threads, repos []string
		repoAlias      = map[string]string{}
	)
	for _, id := range ids {
		repoID, _, isAdvisory := SplitAdvisoryID(id)
		switch {
		case !isAdvisory:
			threads = append(threads, id)
		case repoAlias[repoID] == "":
			repoAlias[repoID] = "r" + strconv.Itoa(len(repos))
			repos = append(repos, repoID)
		}
	}
	var doc strings.Builder
	vars := make(map[string]any, len(threads)+len(repos))
	aliases := make(map[string]bool, len(threads)+len(repos))
	params := make([]string, 0, len(threads)+len(repos))
	for i, id := range threads {
		params = append(params, fmt.Sprintf("$id%d: ID!", i))
		vars["id"+strconv.Itoa(i)] = id
	}
	for i, id := range repos {
		params = append(params, fmt.Sprintf("$r%d: ID!", i))
		vars["r"+strconv.Itoa(i)] = id
	}
	doc.WriteString("query(" + strings.Join(params, ", ") + ") {\n  rateLimit { remaining resetAt }\n")
	if len(repos) > 0 {
		doc.WriteString("  viewer { login }\n")
	}
	for i := range threads {
		alias := "t" + strconv.Itoa(i)
		aliases[alias] = true
		fmt.Fprintf(&doc, "  %s: node(id: $id%d) %s\n", alias, i, threadFields)
	}
	for i := range repos {
		alias := "r" + strconv.Itoa(i)
		aliases[alias] = true
		fmt.Fprintf(&doc, "  %s: node(id: $%s) { ... on Repository %s }\n", alias, alias, advisoryRepositoryFields)
	}
	doc.WriteString("}")
	if len(threads) > 0 {
		doc.WriteString(threadFragments)
	}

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

	// A viewer that does not decode is no viewer, which fails the advisories
	// alone.
	var viewer advisoryUser
	if raw := fields["viewer"]; len(repos) > 0 && !isNull(raw) && json.Unmarshal(raw, &viewer) != nil {
		viewer = advisoryUser{}
	}

	out := make([]forge.Detection, 0, len(ids))
	next := 0
	for _, id := range ids {
		repoID, _, isAdvisory := SplitAdvisoryID(id)
		if isAdvisory {
			alias := repoAlias[repoID]
			if err := threadErrs[alias]; err != nil {
				out = append(out, forge.Detection{NodeID: id, Err: err})
				continue
			}
			site, err := decodeSite(fields[alias], repoID, viewer.Login)
			if err != nil {
				out = append(out, forge.Detection{NodeID: id, Err: fmt.Errorf("reading node %s: %w", id, err)})
				continue
			}
			sites[id] = site
			out = append(out, forge.Detection{NodeID: id})
			continue
		}
		alias := "t" + strconv.Itoa(next)
		next++
		if err := threadErrs[alias]; err != nil {
			out = append(out, forge.Detection{NodeID: id, Err: err})
			continue
		}
		d, err := decodeThread(fields[alias])
		if err == nil && d.NodeID != id {
			err = fmt.Errorf("%w: node id is not the one requested", forge.ErrMalformed)
		}
		if err != nil {
			out = append(out, forge.Detection{NodeID: id, Err: fmt.Errorf("reading node %s: %w", id, err)})
			continue
		}
		out = append(out, d)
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
