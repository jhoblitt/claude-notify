package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	// CommitBatchSize is the most pull requests one CommitsBy call reads,
	// all in one request.
	CommitBatchSize = 20
	// CommitWindow is how many of a pull request's most recent commits
	// CommitsBy reads.
	CommitWindow = 30
)

// errCommitBatch reports a batch CommitsBy will not read.
var errCommitBatch = errors.New("a commit read is empty, too large, names a pull request GitHub could not name, " +
	"or names a login that is not an account's")

// commitFields selects what CommitsBy reads of a pull request: what tells
// whether it is an open pull request the viewer did not open, and its
// CommitWindow most recent commits' ids and committing accounts. An issue
// is read only far enough to be told apart.
var commitFields = `{ __typename
  ... on PullRequest { id number url state viewerDidAuthor repository { id nameWithOwner }
    commits(last: ` + strconv.Itoa(CommitWindow) + `) { nodes { commit { oid committer { user { login } } } } } }
  ... on Issue { id number url state viewerDidAuthor repository { id nameWithOwner } }
}`

// Commits is what CommitsBy read of one pull request.
type Commits struct {
	// Ref is the reference as it was asked for.
	Ref ThreadRef
	// Detection holds GitHub's name for the thread, its node and repository
	// ids, its kind, its state and whether the viewer opened it; no other
	// field is set.
	Detection Detection
	// OIDs are the ids, in lower case, of those of its CommitWindow most
	// recent commits whose committer GitHub links to the login asked
	// about, oldest first; an id that is not a full hexadecimal commit id
	// is left out.
	OIDs []string
	// Err is set when this pull request alone could not be read; it matches
	// ErrNotFound when GitHub does not show it.
	Err error
}

// CommitsBy reads refs, at most CommitBatchSize pull requests of this
// client's host, in one query, and returns for each, in order, what it is
// and which of its CommitWindow most recent commits GitHub credits to
// login as committer. The names travel as variables. GitHub's error for one
// reference is that one's Err; CommitsBy fails when the request fails as a
// whole, or, sending nothing, for a batch that is empty, too large, names a
// reference GitHub could not name, or a login that is not an account's.
// Logins and commit ids are compared and checked here and leave the client
// only as validated ids.
func (c *Client) CommitsBy(ctx context.Context, refs []ThreadRef, login string) ([]Commits, error) {
	if len(refs) == 0 || len(refs) > CommitBatchSize || !ValidOwner(login) ||
		slices.ContainsFunc(refs, func(r ThreadRef) bool { return !ValidRef(r.Repo, r.Number) }) {
		return nil, fmt.Errorf("reading commits: %w", errCommitBatch)
	}
	var doc strings.Builder
	vars := make(map[string]any, 3*len(refs))
	doc.WriteString("query(")
	for i, r := range refs {
		if i > 0 {
			doc.WriteString(", ")
		}
		fmt.Fprintf(&doc, "$o%d: String!, $n%d: String!, $p%d: Int!", i, i, i)
		owner, name, _ := splitRepo(r.Repo)
		n := strconv.Itoa(i)
		vars["o"+n], vars["n"+n], vars["p"+n] = owner, name, r.Number
	}
	doc.WriteString(") {\n")
	aliases := make(map[string]bool, len(refs))
	for i := range refs {
		aliases["t"+strconv.Itoa(i)] = true
		fmt.Fprintf(&doc, "  t%d: repository(owner: $o%d, name: $n%d) { issueOrPullRequest(number: $p%d) %s }\n",
			i, i, i, i, commitFields)
	}
	doc.WriteString("}")

	data, gqlErrs, err := c.graphQL(ctx, doc.String(), vars)
	if err != nil {
		return nil, fmt.Errorf("reading commits of %d pull requests: %w", len(refs), err)
	}
	refErrs := map[string]error{}
	for _, e := range gqlErrs {
		alias := e.alias()
		if !aliases[alias] {
			return nil, fmt.Errorf("reading commits of %d pull requests: %w", len(refs), e.err())
		}
		if _, seen := refErrs[alias]; !seen {
			refErrs[alias] = e.err()
		}
	}
	var fields map[string]*struct {
		IssueOrPullRequest json.RawMessage `json:"issueOrPullRequest"`
	}
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("reading commits of %d pull requests: %w: no data", len(refs), ErrMalformed)
	}
	out := make([]Commits, len(refs))
	for i, r := range refs {
		alias := "t" + strconv.Itoa(i)
		out[i].Ref = r
		repo := fields[alias]
		switch {
		case refErrs[alias] != nil:
			out[i].Err = refErrs[alias]
		case repo == nil:
			out[i].Err = fmt.Errorf("reading commits of %s: repository %w", r, ErrNotFound)
		default:
			out[i].Detection, out[i].OIDs, out[i].Err = decodeCommits(repo.IssueOrPullRequest, login)
			if out[i].Err != nil {
				out[i].Err = fmt.Errorf("reading commits of %s: %w", r, out[i].Err)
			}
		}
	}
	return out, nil
}

// decodeCommits returns what raw, one issueOrPullRequest of a CommitsBy
// query, is, and the ids of its commits whose committer is login's.
func decodeCommits(raw json.RawMessage, login string) (Detection, []string, error) {
	d, err := decodeThread(raw)
	if err != nil {
		return Detection{}, nil, err
	}
	d = Detection{
		Ref: d.Ref, NodeID: d.NodeID, RepoID: d.RepoID, Kind: d.Kind, State: d.State, ViewerIsAuthor: d.ViewerIsAuthor,
	}
	var n struct {
		Commits struct {
			Nodes []struct {
				Commit struct {
					OID       string `json:"oid"`
					Committer struct {
						User *loginNode `json:"user"`
					} `json:"committer"`
				} `json:"commit"`
			} `json:"nodes"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(raw, &n); err != nil {
		return Detection{}, nil, fmt.Errorf("%w: undecodable commits", ErrMalformed)
	}
	var oids []string
	for _, c := range n.Commits.Nodes {
		if c.Commit.Committer.User.is(login) && CommitID(c.Commit.OID) {
			oids = append(oids, strings.ToLower(c.Commit.OID))
		}
	}
	return d, oids, nil
}

// CommitID reports whether oid is a full SHA-1 or SHA-256 commit id in
// hexadecimal, so that it can reach a git command line or be compared with
// git's output.
func CommitID(oid string) bool {
	if len(oid) != 40 && len(oid) != 64 {
		return false
	}
	for _, c := range oid {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
