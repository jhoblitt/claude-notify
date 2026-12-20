package gitlab_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// call is one request a world received: a GraphQL query, by its kind, or
// a REST GET.
type call struct {
	// Kind is what the request read: snapshot, resolve, checks, content,
	// labels, approvers, member, member-page, or for a REST GET its path
	// under /api.
	Kind      string
	Document  string
	Variables map[string]any
	Query     url.Values
}

// mergeRequest is one merge request a world holds, in the shapes GitLab
// answers.
type mergeRequest struct {
	Project   int64
	IID       int
	State     string
	Draft     bool
	UpdatedAt string
	// CreatedAt is what a resolve answers as the creation time.
	CreatedAt string
	Head      any // a commit id, or nil
	Notes     int
	Author    string
	Labels    []string
	// LabelsNext makes every labels page say it has a next one.
	LabelsNext bool
	Approvers  []map[string]any // {id, username, bot}
	Pipeline   map[string]any   // {sha, status, mergeRequestEventType}, or nil
	Jobs       []map[string]any
	JobsNext   bool
	// Comments are the notes the comments-only filter answers, and
	// Earlier whether older ones precede them.
	Comments []map[string]any
	Earlier  bool
	// StateEvents and LabelEvents are the REST events, oldest first.
	StateEvents, LabelEvents []map[string]any
}

// world is a fake GitLab of projects and their merge requests. It answers
// every read the client makes from what it holds, unless Intercept answers
// first, and records every request.
type world struct {
	*httptest.Server

	mu        sync.Mutex
	viewer    any // the current user's username, or nil
	projects  map[int64]string
	mrs       map[string]*mergeRequest
	issues    map[string]*issue           // by issue node id
	members   map[string][]map[string]any // by project path
	users     map[string]map[string]any   // user(username:) answers, by lower-case login
	calls     []call
	intercept func(c call, n int) *answer // n: the request's index among those of its kind
	perKind   map[string]int
}

func newWorld() *world {
	w := &world{
		viewer:   "notify",
		projects: map[int64]string{},
		mrs:      map[string]*mergeRequest{},
		issues:   map[string]*issue{},
		members:  map[string][]map[string]any{},
		users:    map[string]map[string]any{},
		perKind:  map[string]int{},
	}
	w.Server = httptest.NewTLSServer(http.HandlerFunc(w.serve))
	DeferCleanup(w.Close)
	return w
}

// client returns a client of the world, named host gitlab.example.test.
func (w *world) client() *gitlab.Client {
	token := &forgefakes.FakeTokenSource{}
	token.TokenReturns(testToken, nil)
	return gitlab.NewClient(w.Client(), "gitlab.example.test", w.URL+"/api", token)
}

// refusingClient returns a client of the world whose transport fails the
// nth request it is given (from 0) with refuse(n), when not nil, before it
// leaves: as a pace or a hold refuses one.
func (w *world) refusingClient(refuse func(n int) error) *gitlab.Client {
	token := &forgefakes.FakeTokenSource{}
	token.TokenReturns(testToken, nil)
	hc := &http.Client{Transport: &refusing{next: w.Client().Transport, refuse: refuse}}
	return gitlab.NewClient(hc, "gitlab.example.test", w.URL+"/api", token)
}

type refusing struct {
	next   http.RoundTripper
	refuse func(n int) error
	mu     sync.Mutex
	n      int
}

func (r *refusing) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	n := r.n
	r.n++
	r.mu.Unlock()
	if err := r.refuse(n); err != nil {
		if req.Body != nil {
			Expect(req.Body.Close()).To(Succeed())
		}
		return nil, err
	}
	return r.next.RoundTrip(req)
}

// add puts mr in project at path.
func (w *world) add(path string, mr *mergeRequest) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.projects[mr.Project] = path
	if mr.State == "" {
		mr.State = "opened"
	}
	if mr.UpdatedAt == "" {
		mr.UpdatedAt = "2026-12-15T16:00:00Z"
	}
	if mr.CreatedAt == "" {
		mr.CreatedAt = "2026-12-15T15:00:00Z"
	}
	id := nodeID(mr.Project, mr.IID)
	w.mrs[id] = mr
	return id
}

// issue is one issue a world holds. GitLab answers an issue with the
// fields a merge request has, less its head, draft, approvers and pipeline,
// which the world then leaves unread.
type issue = mergeRequest

// addIssue puts is in project at path.
func (w *world) addIssue(path string, is *issue) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.projects[is.Project] = path
	if is.State == "" {
		is.State = "opened"
	}
	if is.UpdatedAt == "" {
		is.UpdatedAt = "2026-12-15T16:00:00Z"
	}
	id := issueID(is.Project, is.IID)
	w.issues[id] = is
	return id
}

// onRequest makes f answer a request before the world does, when it
// returns an answer.
func (w *world) onRequest(f func(c call, n int) *answer) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.intercept = f
}

// rewrite makes the world answer every request of kind as it would, with
// edit applied to the answer's data.
func (w *world) rewrite(kind string, edit func(data map[string]any)) {
	w.onRequest(func(c call, _ int) *answer {
		if c.Kind != kind {
			return nil
		}
		w.mu.Lock()
		a := w.answer(c)
		w.mu.Unlock()
		var doc map[string]any
		Expect(json.Unmarshal(a.Body, &doc)).To(Succeed())
		edit(as[map[string]any](doc["data"]))
		raw, err := json.Marshal(doc)
		Expect(err).NotTo(HaveOccurred())
		return &answer{Status: a.Status, Header: a.Header, Body: raw}
	})
}

// firstMR returns the first merge request in data under the alias, or
// under projects when alias is "".
func firstMR(data map[string]any, alias string) map[string]any {
	GinkgoHelper()
	if alias == "" {
		alias = "projects"
	}
	project := as[map[string]any](as[[]any](as[map[string]any](data[alias])["nodes"])[0])
	return as[map[string]any](as[[]any](as[map[string]any](project["mergeRequests"])["nodes"])[0])
}

// seen returns the requests received, in order.
func (w *world) seen() []call {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

// kinds returns the kind of each request received, in order.
func (w *world) kinds() []string {
	var out []string
	for _, c := range w.seen() {
		out = append(out, c.Kind)
	}
	return out
}

func readTestdata(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join("testdata", name))
}

// recordedAt returns the value at keys in the evidence file name, decoded
// into a generic value.
func recordedAt(name string, keys ...string) any {
	GinkgoHelper()
	raw, err := readTestdata(name)
	Expect(err).NotTo(HaveOccurred())
	var v any
	Expect(json.Unmarshal(raw, &v)).To(Succeed())
	for _, k := range keys {
		if list, ok := v.([]any); ok {
			i, err := strconv.Atoi(k)
			Expect(err).NotTo(HaveOccurred())
			Expect(i).To(BeNumerically("<", len(list)))
			v = list[i]
			continue
		}
		m, ok := v.(map[string]any)
		Expect(ok).To(BeTrue(), "%s at %v", name, keys)
		v, ok = m[k]
		Expect(ok).To(BeTrue(), "%s has no %q", name, k)
	}
	return v
}

// nodesAt returns the list of objects at keys in the evidence file name.
func nodesAt(name string, keys ...string) []map[string]any {
	GinkgoHelper()
	list, ok := recordedAt(name, keys...).([]any)
	Expect(ok).To(BeTrue())
	out := make([]map[string]any, len(list))
	for i, x := range list {
		out[i], ok = x.(map[string]any)
		Expect(ok).To(BeTrue())
	}
	return out
}

func nodeID(project int64, iid int) string {
	return fmt.Sprintf("gid://gitlab/Project/%d/merge_requests/%d", project, iid)
}

func issueID(project int64, iid int) string {
	return fmt.Sprintf("gid://gitlab/Project/%d/issues/%d", project, iid)
}

func gid(project int64) string { return fmt.Sprintf("gid://gitlab/Project/%d", project) }

func (w *world) serve(rw http.ResponseWriter, r *http.Request) {
	defer GinkgoRecover()
	body, err := io.ReadAll(r.Body)
	Expect(err).NotTo(HaveOccurred())
	c := call{Query: r.URL.Query()}
	if r.Method == http.MethodPost {
		var q struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		Expect(json.Unmarshal(body, &q)).To(Succeed())
		c.Document, c.Variables, c.Kind = q.Query, q.Variables, kindOf(q.Query)
	} else {
		c.Kind = strings.TrimPrefix(r.URL.Path, "/api")
	}
	w.mu.Lock()
	w.calls = append(w.calls, c)
	n := w.perKind[c.Kind]
	w.perKind[c.Kind]++
	intercept := w.intercept
	w.mu.Unlock()
	var a *answer
	if intercept != nil {
		a = intercept(c, n)
	}
	if a == nil {
		w.mu.Lock()
		a = w.answer(c)
		w.mu.Unlock()
	}
	for k, v := range a.Header {
		rw.Header().Set(k, v)
	}
	rw.WriteHeader(a.Status)
	_, err = rw.Write(a.Body)
	Expect(err).NotTo(HaveOccurred())
}

func kindOf(document string) string {
	switch {
	case strings.Contains(document, "fragment snapshot") && strings.Contains(document, "fullPath: $path"),
		strings.Contains(document, "fragment issueSnapshot") && strings.Contains(document, "fullPath: $path"):
		return "resolve"
	case strings.Contains(document, "fragment snapshot"), strings.Contains(document, "fragment issueSnapshot"):
		return "snapshot"
	case strings.Contains(document, "fragment checks"):
		return "checks"
	case strings.Contains(document, "notes("):
		return "content"
	case strings.Contains(document, "labels(first: 100, after"):
		return "labels"
	case strings.Contains(document, "approvedBy(first: 100, after"):
		return "approvers"
	case strings.Contains(document, "projectMembers") && strings.Contains(document, "$after"):
		return "member-page"
	case strings.Contains(document, "projectMembers"):
		return "member"
	}
	return "unknown"
}

// data is a GraphQL answer of v.
func data(v any) *answer {
	raw, err := json.Marshal(map[string]any{"data": v})
	Expect(err).NotTo(HaveOccurred())
	return &answer{Status: http.StatusOK, Body: raw}
}

// graphQLError is an answer GitLab makes to a query too complex to run: an
// error and no data.
func graphQLError() *answer {
	return &answer{Status: http.StatusOK, Body: []byte(`{"errors":[{"message":"Query has complexity of 283, which exceeds max complexity of 250 ` + injected + `"}]}`)}
}

func status(code int) *answer {
	return &answer{Status: code, Body: []byte(`{"message":"` + injected + `"}`)}
}

var eventsPath = regexp.MustCompile(`^/v4/projects/(\d+)/(merge_requests|issues)/(\d+)/resource_(state|label)_events$`)

// as returns v as a T, failing the spec when it is not one.
func as[T any](v any) T {
	GinkgoHelper()
	t, ok := v.(T)
	Expect(ok).To(BeTrue(), "%T is not %T", v, t)
	return t
}

func atoi(s string) int {
	GinkgoHelper()
	n, err := strconv.Atoi(s)
	Expect(err).NotTo(HaveOccurred())
	return n
}

// projectOf returns the id of a project's global id.
func projectOf(gid string) int64 {
	GinkgoHelper()
	n, err := strconv.ParseInt(strings.TrimPrefix(gid, "gid://gitlab/Project/"), 10, 64)
	Expect(err).NotTo(HaveOccurred())
	return n
}

// str is the string variable k; strs the list of strings k.
func (c call) str(k string) string { return as[string](c.Variables[k]) }

func (c call) strs(k string) []string {
	var out []string
	for _, v := range as[[]any](c.Variables[k]) {
		out = append(out, as[string](v))
	}
	return out
}

func (w *world) answer(c call) *answer {
	switch c.Kind {
	case "snapshot", "checks":
		return w.aliased(c)
	case "resolve":
		return w.resolve(c)
	case "content":
		mr := w.one(c)
		if mr == nil {
			return data(map[string]any{"currentUser": w.currentUser(), "projects": map[string]any{"nodes": []any{}}})
		}
		n := int(as[float64](c.Variables["n"]))
		comments := []map[string]any{}
		for _, n := range mr.Comments[max(0, len(mr.Comments)-n):] {
			comments = append(comments, answeredNote(n))
		}
		node := map[string]any{
			"notes": map[string]any{
				"pageInfo": map[string]any{"hasPreviousPage": mr.Earlier || len(mr.Comments) > n},
				"nodes":    comments,
			},
		}
		if !readsIssues(c.Document) {
			node["approvedBy"] = page(mr.Approvers, "", false)
		}
		return data(map[string]any{"currentUser": w.currentUser(), "projects": nodesOf(c, mr, node)})
	case "labels":
		mr := w.one(c)
		conn := page(labelNodes(mr.Labels), c.str("after"), mr.LabelsNext)
		return data(map[string]any{"projects": nodesOf(c, mr, map[string]any{"labels": conn})})
	case "approvers":
		mr := w.one(c)
		return data(map[string]any{"projects": nodesOf(c, mr, map[string]any{"approvedBy": page(mr.Approvers, c.str("after"), false)})})
	case "member", "member-page":
		return w.member(c)
	}
	if m := eventsPath.FindStringSubmatch(c.Kind); m != nil {
		mr := w.mrs[nodeID(projectOf(m[1]), atoi(m[3]))]
		if m[2] == "issues" {
			mr = w.issues[issueID(projectOf(m[1]), atoi(m[3]))]
		}
		if mr == nil {
			return status(http.StatusNotFound)
		}
		events := mr.StateEvents
		if m[4] == "label" {
			events = mr.LabelEvents
		}
		return pagedREST(events, c.Query)
	}
	return status(http.StatusNotFound)
}

// noteDefaults are the values GitLab answers as null for a note's selected
// fields a recording or a spec leaves unset: never edited, no membership,
// not a diff note.
var noteDefaults = []string{"lastEditedBy", "maxAccessLevelOfAuthor", "position"}

// answeredNote is n as GitLab answers it: every selected field present,
// those n leaves unset null, and a never-edited note's lastEditedAt its
// creation time, as 16.11 answers it. n itself is not changed.
func answeredNote(n map[string]any) map[string]any {
	out := maps.Clone(n)
	for _, k := range noteDefaults {
		if _, ok := out[k]; !ok {
			out[k] = nil
		}
	}
	if _, ok := out["lastEditedAt"]; !ok {
		out["lastEditedAt"] = out["createdAt"]
	}
	return out
}

// pagedREST answers page and per_page of events as GitLab pages a list.
func pagedREST(events []map[string]any, q url.Values) *answer {
	per, pg := atoi(q.Get("per_page")), atoi(q.Get("page"))
	Expect(per).To(BeNumerically(">", 0))
	Expect(pg).To(BeNumerically(">", 0))
	pages := max(1, (len(events)+per-1)/per)
	from, to := min(len(events), (pg-1)*per), min(len(events), pg*per)
	raw, err := json.Marshal(append([]map[string]any{}, events[from:to]...))
	Expect(err).NotTo(HaveOccurred())
	return &answer{
		Status: http.StatusOK,
		Header: map[string]string{"X-Total-Pages": strconv.Itoa(pages), "X-Page": strconv.Itoa(pg)},
		Body:   raw,
	}
}

func (w *world) currentUser() any {
	if w.viewer == nil {
		return nil
	}
	return map[string]any{"username": w.viewer}
}

// readsIssues reports whether document reads a project's issues rather
// than its merge requests.
func readsIssues(document string) bool { return strings.Contains(document, "issues(iids:") }

// one returns the merge request, or the issue, a query of one thread names.
func (w *world) one(c call) *mergeRequest {
	project, iid := projectOf(c.strs("p")[0]), atoi(c.strs("i")[0])
	if readsIssues(c.Document) {
		return w.issues[issueID(project, iid)]
	}
	return w.mrs[nodeID(project, iid)]
}

// asksIID is a document that selects a thread's number.
var asksIID = regexp.MustCompile(`(mergeRequests|issues)\(iids: \$i\) \{ nodes \{\s+iid\s`)

// nodesOf is the projects connection of c, a query of one thread, mr,
// answering fields, and its number when c asks for it, as GitLab answers
// only what was asked.
func nodesOf(c call, mr *mergeRequest, fields map[string]any) map[string]any {
	if asksIID.MatchString(c.Document) {
		fields["iid"] = strconv.Itoa(mr.IID)
	}
	connection := "mergeRequests"
	if readsIssues(c.Document) {
		connection = "issues"
	}
	return map[string]any{"nodes": []any{map[string]any{connection: map[string]any{"nodes": []any{fields}}}}}
}

// page is the page of xs after cursor after ("" for the first), 100 long,
// with the cursor of its end; it says a next page follows when one does,
// or always when alwaysNext is set.
func page(xs []map[string]any, after string, alwaysNext bool) map[string]any {
	from := 0
	if after != "" {
		from = atoi(strings.TrimPrefix(after, "c"))
	}
	from = min(from, len(xs))
	to := min(len(xs), from+100)
	return map[string]any{
		"pageInfo": map[string]any{"hasNextPage": alwaysNext || to < len(xs), "endCursor": "c" + strconv.Itoa(to)},
		"nodes":    append([]map[string]any{}, xs[from:to]...),
	}
}

func labelNodes(labels []string) []map[string]any {
	out := make([]map[string]any, len(labels))
	for i, l := range labels {
		out[i] = map[string]any{"title": l}
	}
	return out
}

func (w *world) snapshotNode(mr *mergeRequest) map[string]any {
	ids := make([]map[string]any, len(mr.Approvers))
	for i, a := range mr.Approvers {
		ids[i] = map[string]any{"id": a["id"]}
	}
	author := map[string]any{"username": cmp.Or(mr.Author, "alice")}
	var pipeline any
	if mr.Pipeline != nil {
		pipeline = mr.Pipeline
	}
	return map[string]any{
		"iid": strconv.Itoa(mr.IID), "state": mr.State, "draft": mr.Draft, "updatedAt": mr.UpdatedAt,
		"diffHeadSha": mr.Head, "userNotesCount": mr.Notes, "author": author,
		"labels": page(labelNodes(mr.Labels), "", mr.LabelsNext), "approvedBy": page(ids, "", false), "headPipeline": pipeline,
	}
}

// issueSnapshotNode is is as the issue fragment reads it.
func (w *world) issueSnapshotNode(is *issue) map[string]any {
	return map[string]any{
		"iid": strconv.Itoa(is.IID), "state": is.State, "updatedAt": is.UpdatedAt, "userNotesCount": is.Notes,
		"author": map[string]any{"username": cmp.Or(is.Author, "alice")}, "labels": page(labelNodes(is.Labels), "", is.LabelsNext),
	}
}

func (w *world) checksNode(mr *mergeRequest) map[string]any {
	var pipeline any
	if mr.Pipeline != nil {
		p := maps.Clone(mr.Pipeline)
		p["jobs"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": mr.JobsNext}, "nodes": append([]map[string]any{}, mr.Jobs...)}
		pipeline = p
	}
	return map[string]any{"iid": strconv.Itoa(mr.IID), "diffHeadSha": mr.Head, "headPipeline": pipeline}
}

// aliased answers a snapshot or checks query, each alias's merge requests
// or issues newest first, as GitLab does.
func (w *world) aliased(c call) *answer {
	issues := readsIssues(c.Document)
	out := map[string]any{}
	if c.Kind == "snapshot" {
		out["currentUser"] = w.currentUser()
	}
	for i := 0; ; i++ {
		alias := strconv.Itoa(i)
		if _, ok := c.Variables["p"+alias]; !ok {
			break
		}
		p := c.strs("p" + alias)[0]
		project := projectOf(p)
		path, ok := w.projects[project]
		if !ok {
			out["a"+alias] = map[string]any{"nodes": []any{}}
			continue
		}
		var iids []int
		for _, s := range c.strs("i" + alias) {
			iids = append(iids, atoi(s))
		}
		slices.Sort(iids)
		slices.Reverse(iids)
		mrs := []any{}
		for _, iid := range iids {
			if issues {
				if is := w.issues[issueID(project, iid)]; is != nil {
					mrs = append(mrs, w.issueSnapshotNode(is))
				}
				continue
			}
			mr := w.mrs[nodeID(project, iid)]
			switch {
			case mr == nil:
			case c.Kind == "snapshot":
				mrs = append(mrs, w.snapshotNode(mr))
			default:
				mrs = append(mrs, w.checksNode(mr))
			}
		}
		connection := "mergeRequests"
		if issues {
			connection = "issues"
		}
		out["a"+alias] = map[string]any{"nodes": []any{map[string]any{
			"id": p, "fullPath": path, connection: map[string]any{"nodes": mrs},
		}}}
	}
	return data(out)
}

func (w *world) resolve(c call) *answer {
	path, iid := c.str("path"), atoi(c.str("iid"))
	for project, p := range w.projects {
		if p != path {
			continue
		}
		if readsIssues(c.Document) {
			nodes := []any{}
			if is := w.issues[issueID(project, iid)]; is != nil {
				nodes = append(nodes, w.issueSnapshotNode(is))
			}
			return data(map[string]any{"currentUser": w.currentUser(), "project": map[string]any{
				"id": gid(project), "fullPath": p, "issues": map[string]any{"nodes": nodes},
			}})
		}
		var mr any
		if m := w.mrs[nodeID(project, iid)]; m != nil {
			node := w.snapshotNode(m)
			node["createdAt"] = m.CreatedAt
			mr = node
		}
		return data(map[string]any{"currentUser": w.currentUser(), "project": map[string]any{
			"id": gid(project), "fullPath": p, "mergeRequest": mr,
		}})
	}
	return data(map[string]any{"currentUser": w.currentUser(), "project": nil})
}

// member answers a member search: the members of the path whose username
// holds the login without regard to case, 100 a page, and the user.
func (w *world) member(c call) *answer {
	path, login := c.str("path"), strings.ToLower(c.str("login"))
	members, ok := w.members[path]
	if !ok {
		return data(map[string]any{"user": w.users[login], "project": nil})
	}
	var found []map[string]any
	for _, m := range members {
		if strings.Contains(strings.ToLower(as[string](as[map[string]any](m["user"])["username"])), login) {
			found = append(found, m)
		}
	}
	after := ""
	if _, ok := c.Variables["after"]; ok {
		after = c.str("after")
	}
	out := map[string]any{"project": map[string]any{"projectMembers": page(found, after, false)}}
	if c.Kind == "member" {
		out["user"] = w.users[login]
	}
	return data(out)
}
