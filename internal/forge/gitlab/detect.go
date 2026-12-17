package gitlab

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// snapshotFragment selects what a merge request's detection is made of.
const snapshotFragment = `fragment snapshot on MergeRequest {
  iid state draft updatedAt diffHeadSha userNotesCount
  author { username }
  labels(first: 100) { pageInfo { hasNextPage endCursor } nodes { title } }
  approvedBy(first: 100) { pageInfo { hasNextPage endCursor } nodes { id } }
  headPipeline { sha status mergeRequestEventType }
}
`

// resolveQuery reads one merge request by its project's path and number, and
// when it was created, which only a resolve asks for.
const resolveQuery = `query($path: ID!, $iid: String!) {
  currentUser { username }
  project(fullPath: $path) { id fullPath mergeRequest(iid: $iid) { ...snapshot createdAt } }
}
` + snapshotFragment

// labelsPageQuery and approversPageQuery read one further page of a merge
// request's labels or approvers.
const (
	labelsPageQuery = `query($p: [ID!]!, $i: [String!]!, $after: String!) {
  projects(ids: $p) { nodes { mergeRequests(iids: $i) { nodes {
    iid
    labels(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { title } }
  } } } }
}`
	approversPageQuery = `query($p: [ID!]!, $i: [String!]!, $after: String!) {
  projects(ids: $p) { nodes { mergeRequests(iids: $i) { nodes {
    iid
    approvedBy(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { id username bot } }
  } } } }
}`
)

// snapshotQuery returns the detection query of n aliases.
func snapshotQuery(n int) string {
	return aliasedDocument(n, "currentUser { username }", "snapshot", snapshotFragment)
}

// states are the merge request states the declaration names; GitLab's
// fourth, locked, is not one of them.
var states = []string{"opened", "closed", "merged"}

// ownHead reports whether a pipeline of event type t ran the merge
// request's head commit itself: a branch pipeline (no type) or a detached
// merge-request pipeline. A merged-results or merge-train pipeline ran
// another commit, and an event type the client does not know is not
// trusted to be the head's.
func ownHead(t *string) bool {
	return t == nil || *t == "DETACHED"
}

// nextPage is a connection's pageInfo where the read pages forward.
type nextPage struct {
	HasNextPage bool    `json:"hasNextPage"`
	EndCursor   *string `json:"endCursor"`
}

// next returns the cursor the next page starts after, and whether there is
// one. A next page with no cursor is malformed: asked for with none, GitLab
// would answer the first page again.
func (p *nextPage) next() (cursor string, more bool, err error) {
	if !p.HasNextPage {
		return "", false, nil
	}
	if p.EndCursor == nil || *p.EndCursor == "" {
		return "", false, fmt.Errorf("%w: a next page with no cursor", forge.ErrMalformed)
	}
	return *p.EndCursor, true, nil
}

type labelNode struct {
	Title string `json:"title"`
}

type labelConnection struct {
	PageInfo *nextPage    `json:"pageInfo"`
	Nodes    []*labelNode `json:"nodes"`
}

type userNode struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Bot      bool   `json:"bot"`
}

type userConnection struct {
	PageInfo *nextPage   `json:"pageInfo"`
	Nodes    []*userNode `json:"nodes"`
}

// idConnection is the snapshot's first page of approvers, which selects
// only their ids.
type idConnection struct {
	PageInfo *nextPage `json:"pageInfo"`
	Nodes    []*struct {
		ID string `json:"id"`
	} `json:"nodes"`
}

// users is c as a page of approvers of whom only the ids are known.
func (c *idConnection) users() *userConnection {
	out := &userConnection{PageInfo: c.PageInfo, Nodes: make([]*userNode, len(c.Nodes))}
	for i, n := range c.Nodes {
		out.Nodes[i] = &userNode{ID: n.ID}
	}
	return out
}

// userGID is a user's global id, the only id an approval may carry.
var userGID = regexp.MustCompile(`^gid://gitlab/User/[1-9]\d{0,18}$`)

// checkIDs returns forge.ErrMalformed for a node of c whose id is not a
// user's.
func (c *userConnection) checkIDs() error {
	for _, u := range c.Nodes {
		if !userGID.MatchString(u.ID) {
			return fmt.Errorf("%w: an approver's id is not a user's", forge.ErrMalformed)
		}
	}
	return nil
}

type pipelineNode struct {
	SHA                   string  `json:"sha"`
	Status                string  `json:"status"`
	MergeRequestEventType *string `json:"mergeRequestEventType"`
}

type authorNode struct {
	Username string `json:"username"`
}

type snapshotNode struct {
	IID            string           `json:"iid"`
	State          string           `json:"state"`
	Draft          bool             `json:"draft"`
	UpdatedAt      time.Time        `json:"updatedAt"`
	DiffHeadSha    *string          `json:"diffHeadSha"`
	UserNotesCount int              `json:"userNotesCount"`
	Author         *authorNode      `json:"author"`
	Labels         *labelConnection `json:"labels"`
	ApprovedBy     *idConnection    `json:"approvedBy"`
	HeadPipeline   *pipelineNode    `json:"headPipeline"`
}

// errAnonymous reports an answer made to no user. GitLab answers a query
// whose token it did not take as an anonymous one, not as an error, so a
// read that needs the viewer fails instead of reading everyone as not the
// viewer.
var errAnonymous = errors.New("gitlab answered as no user: the token was not accepted")

type currentUser struct {
	Username string `json:"username"`
}

// viewerLogin returns the current user's login, or errAnonymous.
func viewerLogin(u *currentUser) (string, error) {
	if u == nil || u.Username == "" {
		return "", errAnonymous
	}
	return u.Username, nil
}

// viewerAnswer is the current user of a snapshot's answer.
type viewerAnswer struct {
	CurrentUser *currentUser `json:"currentUser"`
}

// mergeRequestNodes are a project's merge requests, each decoded by the read
// that asked for them.
type mergeRequestNodes struct {
	Nodes []json.RawMessage `json:"nodes"`
}

type aliasProject struct {
	ID            string             `json:"id"`
	FullPath      string             `json:"fullPath"`
	MergeRequests *mergeRequestNodes `json:"mergeRequests"`
}

// aliasNode is one alias of an aliased query.
type aliasNode struct {
	Nodes []*aliasProject `json:"nodes"`
}

// mergeRequestKey is the number a merge request node answers.
type mergeRequestKey struct {
	IID string `json:"iid"`
}

// aliasAnswer is what one alias answered: its project's path and each of
// its merge requests by number, none when GitLab does not show the project.
type aliasAnswer struct {
	path  string
	byIID map[string]json.RawMessage
}

// decodeAliases decodes the answer of an aliased query for units, refusing
// an alias that answered for another project or one merge request twice. A
// project GitLab does not show is an empty list of projects. GitLab answers
// the merge requests newest first, not in the order asked, so they are
// matched by number.
func decodeAliases(raw map[string]json.RawMessage, units []unit) ([]aliasAnswer, error) {
	out := make([]aliasAnswer, len(units))
	for i, u := range units {
		var a *aliasNode
		if err := decode(raw["a"+strconv.Itoa(i)], &a); err != nil {
			return nil, err
		}
		switch {
		case a == nil:
			return nil, errLeftOut
		case len(a.Nodes) == 0:
			continue
		case len(a.Nodes) > 1 || a.Nodes[0].ID != projectGID(u.project):
			return nil, fmt.Errorf("%w: a project other than the one asked", forge.ErrMalformed)
		}
		p := a.Nodes[0]
		out[i] = aliasAnswer{path: p.FullPath, byIID: map[string]json.RawMessage{}}
		for _, mr := range p.MergeRequests.Nodes {
			var key mergeRequestKey
			if err := decode(mr, &key); err != nil {
				return nil, err
			}
			if _, twice := out[i].byIID[key.IID]; twice {
				return nil, fmt.Errorf("%w: a merge request answered twice", forge.ErrMalformed)
			}
			out[i].byIID[key.IID] = mr
		}
	}
	return out, nil
}

// decodeViewer returns the login of the current user raw, a whole answer,
// names.
func decodeViewer(raw json.RawMessage) (string, error) {
	var v viewerAnswer
	if err := decode(raw, &v); err != nil {
		return "", err
	}
	return viewerLogin(v.CurrentUser)
}

// errNotShown is the error of a merge request a read's answer lacks, or one
// this client did not name.
var errNotShown = fmt.Errorf("the merge request: %w", forge.ErrNotFound)

// Detect reads the detection of every node id, in input order, by one
// query per batch of at most snapshotAliases projects of at most perAlias
// merge requests each, and the further pages of labels and approvers each
// merge request needs. An id this client did not make, or one the answer
// lacks, carries forge.ErrNotFound; every merge request of a batch whose
// request failed carries forge.ErrBatchFailed wrapping its cause. Once a
// request was refused by the pace, a hold or the read's context, no further
// request is sent and every merge request not yet read carries that
// refusal. Detect fails, returning no detections, only when every batch
// failed. The budget is always zero: GitLab is paced, not metered.
func (c *Client) Detect(ctx context.Context, ids []string) ([]forge.Detection, forge.Budget, error) {
	units, foreign := group(ids)
	got := make(map[string]forge.Detection, len(ids))
	for _, id := range foreign {
		got[id] = forge.Detection{NodeID: id, Err: errNotShown}
	}
	var r read
	fail := func(us []unit, err error) {
		for _, u := range us {
			for _, id := range u.ids {
				got[id] = forge.Detection{NodeID: id, Err: batchFailed(err)}
			}
		}
	}
	send := func(us []unit) error { return c.snapshotBatch(ctx, &r, us, got) }
	for batch := range slices.Chunk(units, snapshotAliases) {
		r.batch(ctx, batch, send, fail)
	}
	if !r.anyOK && r.firstErr != nil {
		return nil, forge.Budget{}, fmt.Errorf("detecting merge requests: %w", r.firstErr)
	}
	out := make([]forge.Detection, len(ids))
	for i, id := range ids {
		out[i] = got[id]
	}
	return out, forge.Budget{}, nil
}

// snapshotBatch reads units' detections into got, or returns the error of
// the batch's query.
func (c *Client) snapshotBatch(ctx context.Context, r *read, units []unit, got map[string]forge.Detection) error {
	var raw json.RawMessage
	if err := c.query(ctx, snapshotQuery(len(units)), aliasedVariables(units), &raw); err != nil {
		return fmt.Errorf("detecting %d merge requests: %w", countIDs(units), err)
	}
	login, err := decodeViewer(raw)
	if err != nil {
		return err
	}
	var parts map[string]json.RawMessage
	if jsonErr := json.Unmarshal(raw, &parts); jsonErr != nil {
		return fmt.Errorf("decoding an answer: %w", forge.ErrMalformed)
	}
	answers, err := decodeAliases(parts, units)
	if err != nil {
		return err
	}
	for i, u := range units {
		for j, id := range u.ids {
			mr, ok := answers[i].byIID[u.iids[j]]
			if !ok {
				got[id] = forge.Detection{NodeID: id, Err: errNotShown}
				continue
			}
			d, err := c.detection(ctx, r, u.project, iidOf(id), answers[i].path, mr, login)
			if err != nil {
				d = forge.Detection{NodeID: id, Err: err}
			}
			got[id] = d
		}
	}
	return nil
}

// iidOf returns the number a node id this client made names.
func iidOf(id string) int {
	_, iid, _ := parseNodeID(id)
	return iid
}

func countIDs(units []unit) int {
	n := 0
	for _, u := range units {
		n += len(u.ids)
	}
	return n
}

type resolveProject struct {
	ID           string          `json:"id"`
	FullPath     string          `json:"fullPath"`
	MergeRequest json.RawMessage `json:"mergeRequest"`
}

// createdNode is the creation time a resolve selects beside the snapshot.
type createdNode struct {
	CreatedAt time.Time `json:"createdAt"`
}

type resolveAnswer struct {
	CurrentUser *currentUser    `json:"currentUser"`
	Project     *resolveProject `json:"project"`
}

// Resolve reads the detection of the merge request t names, by its
// project's path and number.
func (c *Client) Resolve(ctx context.Context, t forge.ThreadRef) (forge.Detection, error) {
	if t.Space != Space || !forge.ValidPath(t.Repo) || t.Number < 1 {
		return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", forge.ErrNotFound)
	}
	var out resolveAnswer
	vars := map[string]any{"path": t.Repo, "iid": strconv.Itoa(t.Number)}
	if err := c.queryStrict(ctx, resolveQuery, vars, &out); err != nil {
		return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", err)
	}
	login, err := viewerLogin(out.CurrentUser)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", err)
	}
	if out.Project == nil || isNull(out.Project.MergeRequest) {
		return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", forge.ErrNotFound)
	}
	project, err := strconv.ParseInt(strings.TrimPrefix(out.Project.ID, "gid://gitlab/Project/"), 10, 64)
	if err != nil || project < 1 || projectGID(project) != out.Project.ID {
		return forge.Detection{}, fmt.Errorf("resolving a merge request: %w: a project id", forge.ErrMalformed)
	}
	var created createdNode
	if err = decode(out.Project.MergeRequest, &created); err != nil {
		return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", err)
	}
	var r read
	d, err := c.detection(ctx, &r, project, t.Number, out.Project.FullPath, out.Project.MergeRequest, login)
	if err != nil {
		return forge.Detection{}, fmt.Errorf("resolving a merge request: %w", err)
	}
	d.CreatedAt = created.CreatedAt
	return d, nil
}

// detection decodes the snapshot of merge request iid of project and reads
// the further pages of its labels and approvers, up to maxPages of each. A
// page that fails or is malformed fails the detection, which then has no
// fingerprint: one taken over a partial list would read as a change.
func (c *Client) detection(ctx context.Context, r *read, project int64, iid int, path string, raw json.RawMessage,
	login string,
) (forge.Detection, error) {
	var n snapshotNode
	if err := decode(raw, &n); err != nil {
		return forge.Detection{}, fmt.Errorf("decoding a merge request: %w", err)
	}
	if n.IID != strconv.Itoa(iid) {
		return forge.Detection{}, fmt.Errorf("%w: a merge request other than the one asked", forge.ErrMalformed)
	}
	labels, truncated, err := c.labels(ctx, r, project, n.IID, n.Labels)
	if err != nil {
		return forge.Detection{}, pageFailed(err)
	}
	approvers, _, err := c.approvers(ctx, r, project, n.IID, n.ApprovedBy.users())
	if err != nil {
		return forge.Detection{}, pageFailed(err)
	}
	head := ""
	if n.DiffHeadSha != nil {
		head = *n.DiffHeadSha
	}
	ids := make([]string, len(approvers))
	for i, a := range approvers {
		ids[i] = a.ID
	}
	return forge.Detection{
		Ref:             forge.ThreadRef{Host: c.host, Repo: path, Space: Space, Number: iid},
		NodeID:          nodeID(project, iid),
		RepoID:          projectGID(project),
		Kind:            forge.Change,
		State:           known(n.State, states),
		Draft:           n.Draft,
		UpdatedAt:       n.UpdatedAt,
		HeadOID:         head,
		Rollup:          rollup(head, n.HeadPipeline),
		ViewerIsAuthor:  n.Author != nil && strings.EqualFold(n.Author.Username, login),
		Labels:          labels,
		LabelsTruncated: truncated,
		Fingerprint:     fingerprint(n.UserNotesCount, ids, labels, n.State, n.Draft, head),
	}, nil
}

// pageFailed is the error of a detection whose further page failed with
// err: a malformed answer is the merge request's own, any other failure the
// read's.
func pageFailed(err error) error {
	if errors.Is(err, forge.ErrMalformed) {
		return err
	}
	return batchFailed(err)
}

// rollup is the head pipeline's status when that pipeline ran head itself,
// else none: a pipeline of an older head, or of a merged result, says
// nothing of this head.
func rollup(head string, p *pipelineNode) string {
	if p == nil || head == "" || p.SHA != head || !ownHead(p.MergeRequestEventType) {
		return ""
	}
	return known(p.Status, statuses)
}

// known returns v when it is in vocabulary, and forge.Unknown otherwise.
func known(v string, vocabulary []string) string {
	if slices.Contains(vocabulary, v) {
		return v
	}
	return forge.Unknown
}

// fingerprint hashes what a merge request's content depends on: its user
// note count, its approvers and labels (each sorted), its state, its draft
// flag and its head. Every list is counted and every string
// length-prefixed, so no two different inputs write the same bytes.
func fingerprint(notes int, approvers, labels []string, state string, draft bool, head string) string {
	h := sha256.New()
	field := func(s string) { fmt.Fprintf(h, "%d:%s", len(s), s) }
	list := func(xs []string) {
		fmt.Fprintf(h, "%d[", len(xs))
		for _, x := range slices.Sorted(slices.Values(xs)) {
			field(x)
		}
	}
	fmt.Fprintf(h, "notes %d;", notes)
	list(approvers)
	list(labels)
	field(state)
	fmt.Fprintf(h, "draft %t;", draft)
	field(head)
	return hex.EncodeToString(h.Sum(nil))
}

// labels returns a merge request's label titles, first's and up to
// maxPages-1 further pages, and whether more remain beyond them. A page
// that is malformed, or that failed, fails them all.
func (c *Client) labels(ctx context.Context, r *read, project int64, iid string, first *labelConnection) (
	titles []string, truncated bool, err error,
) {
	conn := first
	for page := 1; ; page++ {
		for _, l := range conn.Nodes {
			titles = append(titles, l.Title)
		}
		cursor, more, err := conn.PageInfo.next()
		switch {
		case err != nil:
			return nil, false, fmt.Errorf("reading a page of labels: %w", err)
		case !more:
			return titles, false, nil
		case page == maxPages:
			return titles, true, nil
		}
		var next struct {
			Labels *labelConnection `json:"labels"`
		}
		if err := c.page(ctx, r, labelsPageQuery, project, iid, cursor, &next); err != nil {
			return nil, false, fmt.Errorf("reading a page of labels: %w", err)
		}
		conn = next.Labels
	}
}

// approvers returns a merge request's approvers, first's and up to
// maxPages-1 further pages, and whether they are all of them. A page that
// is malformed, names an approver by an id not a user's, or failed ends the
// read with its error, and users holds the pages read before it.
func (c *Client) approvers(ctx context.Context, r *read, project int64, iid string, first *userConnection) (
	users []*userNode, all bool, err error,
) {
	conn := first
	for page := 1; ; page++ {
		if err := conn.checkIDs(); err != nil {
			return users, false, fmt.Errorf("reading a page of approvers: %w", err)
		}
		cursor, more, err := conn.PageInfo.next()
		if err != nil {
			return users, false, fmt.Errorf("reading a page of approvers: %w", err)
		}
		users = append(users, conn.Nodes...)
		switch {
		case !more:
			return users, true, nil
		case page == maxPages:
			return users, false, nil
		}
		var next struct {
			ApprovedBy *userConnection `json:"approvedBy"`
		}
		if err := c.page(ctx, r, approversPageQuery, project, iid, cursor, &next); err != nil {
			return users, false, fmt.Errorf("reading a page of approvers: %w", err)
		}
		conn = next.ApprovedBy
	}
}

// pageAnswer is the answer of a query of one merge request of one project.
type pageAnswer struct {
	Projects *pageProjects `json:"projects"`
}

type pageProjects struct {
	Nodes []*struct {
		MergeRequests *mergeRequestNodes `json:"mergeRequests"`
	} `json:"nodes"`
}

// page reads one further page of merge request iid of project through
// document into v, the merge request's node. Once the read was refused it
// sends nothing.
func (c *Client) page(ctx context.Context, r *read, document string, project int64, iid, after string, v any) error {
	if err := r.stopped(ctx); err != nil {
		return err
	}
	var raw json.RawMessage
	vars := map[string]any{"p": []string{projectGID(project)}, "i": []string{iid}, "after": after}
	if err := c.query(ctx, document, vars, &raw); err != nil {
		r.note(ctx, err)
		return err
	}
	mr, err := oneMergeRequest(raw, iid)
	if err != nil {
		return err
	}
	return decode(mr, v)
}

// oneMergeRequest returns the one merge request, number iid, that raw, the
// answer of a query of one project by id and one merge request by number,
// holds. A project or merge request GitLab does not show is errNotShown;
// another merge request, or more than one, is malformed.
func oneMergeRequest(raw json.RawMessage, iid string) (json.RawMessage, error) {
	var out pageAnswer
	if err := decode(raw, &out); err != nil {
		return nil, err
	}
	switch {
	case len(out.Projects.Nodes) == 0:
		return nil, errNotShown
	case len(out.Projects.Nodes) > 1:
		return nil, fmt.Errorf("%w: more than the one project asked", forge.ErrMalformed)
	}
	mrs := out.Projects.Nodes[0].MergeRequests.Nodes
	switch {
	case len(mrs) == 0:
		return nil, errNotShown
	case len(mrs) > 1:
		return nil, fmt.Errorf("%w: more than the one merge request asked", forge.ErrMalformed)
	}
	var key mergeRequestKey
	if err := decode(mrs[0], &key); err != nil {
		return nil, err
	}
	if key.IID != iid {
		return nil, fmt.Errorf("%w: a merge request other than the one asked", forge.ErrMalformed)
	}
	return mrs[0], nil
}
