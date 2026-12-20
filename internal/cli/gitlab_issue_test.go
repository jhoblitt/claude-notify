package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"go.yaml.in/yaml/v3"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// issueGitLab is createdGitLab with issues of grp/app beside its merge
// requests, each issue answered to a resolve, a snapshot, a content read
// and the REST event reads, and every one of those reads counted.
type issueGitLab struct {
	*createdGitLab
	// issues holds who opened each issue, by number.
	issues     map[int]string
	issueReads int
	// answered counts the event reads answered, by the REST path's
	// segment of their space.
	answered map[string]int
}

var issueEventsRoute = regexp.MustCompile(`^/api/v4/projects/7/issues/(\d+)/resource_(state|label)_events$`)

func newIssueGitLab() *issueGitLab {
	g := &issueGitLab{
		createdGitLab: &createdGitLab{
			mrGitLab: &mrGitLab{mrs: map[int]*fakeMR{}, contents: map[int]int{}, events: map[int]int{}},
			made:     map[int]madeMR{}, resolves: map[int]int{},
		},
		issues:   map[int]string{},
		answered: map[string]int{},
	}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(g.handleIssues))
	DeferCleanup(g.Close)
	return g
}

// openIssue makes issue iid, opened by author.
func (g *issueGitLab) openIssue(iid int, author string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.issues[iid] = author
}

// reads returns how many requests read an issue.
func (g *issueGitLab) reads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.issueReads
}

// eventsAnswered returns how many event reads of the space whose REST
// segment is segment, issues or merge_requests, were answered.
func (g *issueGitLab) eventsAnswered(segment string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.answered[segment]
}

// answer counts an event read of the space segment names as answered.
func (g *issueGitLab) answer(segment string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answered[segment]++
}

func (g *issueGitLab) handleIssues(w http.ResponseWriter, r *http.Request) {
	defer GinkgoRecover()
	if issueEventsRoute.MatchString(r.URL.Path) {
		g.mu.Lock()
		g.issueReads++
		g.mu.Unlock()
		w.Header().Set("X-Total-Pages", "1")
		Expect(json.NewEncoder(w).Encode([]any{})).To(Succeed())
		g.answer("issues")
		return
	}
	if eventsRoute.MatchString(r.URL.Path) {
		g.handle(w, r)
		g.answer("merge_requests")
		return
	}
	if r.URL.Path == "/api/graphql" {
		raw, err := io.ReadAll(r.Body)
		Expect(err).NotTo(HaveOccurred())
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var q struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		Expect(json.Unmarshal(raw, &q)).To(Succeed())
		if strings.Contains(q.Query, "issues(") {
			g.answerIssues(w, q.Query, q.Variables)
			return
		}
	}
	g.handle(w, r)
}

// answerIssues answers a GraphQL read of issues.
func (g *issueGitLab) answerIssues(w http.ResponseWriter, query string, vars map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.issueReads++
	viewer := map[string]any{"username": "notify"}
	nodes := func(iids ...any) []any {
		out := []any{}
		for _, v := range iids {
			s, ok := v.(string)
			Expect(ok).To(BeTrue())
			iid, err := strconv.Atoi(s)
			Expect(err).NotTo(HaveOccurred())
			author, ok := g.issues[iid]
			if !ok {
				continue
			}
			out = append(out, map[string]any{
				"iid": s, "state": "opened", "updatedAt": "2026-12-15T16:00:00Z", "userNotesCount": 0,
				"author": map[string]any{"username": author},
				"labels": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": "c0"}, "nodes": []any{}},
				"notes":  map[string]any{"pageInfo": map[string]any{"hasPreviousPage": false}, "nodes": []any{}},
			})
		}
		return out
	}
	project := func(issues []any) map[string]any {
		return map[string]any{"id": "gid://gitlab/Project/7", "fullPath": "grp/app", "issues": map[string]any{"nodes": issues}}
	}
	data := map[string]any{"currentUser": viewer}
	switch {
	case strings.Contains(query, "fullPath: $path"):
		Expect(vars["path"]).To(Equal("grp/app"))
		data["project"] = project(nodes(vars["iid"]))
	case strings.Contains(query, "notes("):
		iids, ok := vars["i"].([]any)
		Expect(ok).To(BeTrue())
		data["projects"] = map[string]any{"nodes": []any{project(nodes(iids...))}}
	case strings.Contains(query, "fragment issueSnapshot"):
		for i := 0; vars["i"+strconv.Itoa(i)] != nil; i++ {
			iids, ok := vars["i"+strconv.Itoa(i)].([]any)
			Expect(ok).To(BeTrue())
			data["a"+strconv.Itoa(i)] = map[string]any{"nodes": []any{project(nodes(iids...))}}
		}
	default:
		Fail("an issue query the fake GitLab does not answer")
	}
	Expect(json.NewEncoder(w).Encode(map[string]any{"data": data})).To(Succeed())
}

// keyPaths returns the key paths of a decoded YAML document: a list's
// items under "[]", and the keys of a map whose path is in data, which
// hold names and not fields, as "*".
func keyPaths(raw []byte, data ...string) map[string]bool {
	GinkgoHelper()
	var doc any
	Expect(yaml.Unmarshal(raw, &doc)).To(Succeed())
	paths := map[string]bool{}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				if slices.Contains(data, path) {
					k = "*"
				}
				p := strings.TrimPrefix(path+"."+k, ".")
				paths[p] = true
				walk(child, p)
			}
		case []any:
			for _, child := range v {
				walk(child, path+"[]")
			}
		}
	}
	walk(doc, "")
	return paths
}

// fileKeyPaths is keyPaths of the file at path.
func fileKeyPaths(path string, data ...string) map[string]bool {
	GinkgoHelper()
	raw, err := os.ReadFile(path) //nolint:gosec // a spec's own file or golden
	Expect(err).NotTo(HaveOccurred())
	return keyPaths(raw, data...)
}

var _ = Describe("the daemon command reading GitLab issues", func() {
	const sid = "aaaaaaaa-0000-4000-8000-000000000031"

	var (
		g     *issueGitLab
		gh    *fakeGitHub
		edges cli.TestEdges
		ctl   string
		state string
		stop  func()
	)

	BeforeEach(func(ctx SpecContext) {
		GinkgoT().Setenv("CLAUDE_NOTIFY_INTERVAL", "100ms")
		g = newIssueGitLab()
		for _, iid := range []int{3, 7} {
			g.open(iid, madeMR{author: "notify", state: "opened", created: time.Now().Add(-time.Minute)})
		}
		g.openIssue(7, "bob")
		gh = newFakeGitHub(nil)
		ca := writeFile(filepath.Join(home, "ca.pem"),
			string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: g.Certificate().Raw})))
		writeFile(configPath(), "hosts:\n  github.com: {provider: github, enabled: false}\n"+
			"  gitlab.example.test: {provider: gitlab, web: '"+g.URL+"', ca-file: "+ca+"}\n")
		edges = cli.TestEdges{Run: glabRunner("glpat-from-glab"), GitHubAPI: gh.URL, HookDeadline: unhurried}
		ctl = control.SocketPath(runtimeDir())
		state = filepath.Join(home, "state", "claude-notify")

		// The daemon outlives this node, whose context ends with it.
		runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		done := make(chan error, 1)
		go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, &syncBuffer{}) }()
		stopped := false
		stop = func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		}
		DeferCleanup(func() { stop() })
		Eventually(func() error {
			_, err := control.Call(ctx, ctl, control.Request{Op: control.OpStatus})
			return err
		}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
	})

	// command runs claude-notify args and returns what it printed.
	command := func(ctx context.Context, args ...string) (string, error) {
		out := &syncBuffer{}
		err := cli.RunWith(ctx, edges, args, nil, out, &syncBuffer{})
		return out.String(), err
	}

	// register registers the session sid, as its session-start hook does.
	register := func(ctx context.Context) {
		GinkgoHelper()
		body, err := json.Marshal(daemon.HookBody{Event: deliver.EventSessionStart})
		Expect(err).NotTo(HaveOccurred())
		resp, err := control.Call(ctx, ctl, control.Request{Op: control.OpHook, Session: sid, Body: body})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
	}

	// owners returns the owner bindings status shows.
	owners := func(ctx context.Context) []string {
		out, err := command(ctx, "status")
		Expect(err).NotTo(HaveOccurred())
		var got []string
		for line := range strings.SplitSeq(out, "\n") {
			if o, ok := strings.CutPrefix(line, "  owner "); ok {
				got = append(got, o)
			}
		}
		return got
	}

	It("refuses an issue whose number only a merge request has, as one GitLab does not show, and binds nothing",
		func(ctx SpecContext) {
			_, err := command(ctx, "subscribe", "gitlab.example.test/grp/app#3", "--session", "s1")

			Expect(err).To(MatchError("daemon refused the request: GitLab does not show that thread (not_found)"))
			Expect(owners(ctx)).To(BeEmpty())
			Expect(g.reads()).To(Equal(1), "the one resolve of the issue")
			Expect(g.resolvedAll()).To(BeEmpty(), "merge request 3 was never read")
		})

	It("refuses a path's #N, read only on the switched-off github.com, naming a GitLab issue's forms, and binds nothing",
		func(ctx SpecContext) {
			_, err := command(ctx, "subscribe", "grp/app#7", "--session", "s1")

			Expect(err).To(MatchError("daemon refused the request: the thread is on another host (wrong_host); " +
				"for an issue on a GitLab host, use HOST/PATH#N or https://HOST/PATH/-/issues/N"))
			Expect(owners(ctx)).To(BeEmpty())
			Expect(g.reads()).To(BeZero())
			Expect(gh.received()).To(BeEmpty())
		})

	It("binds an issue and the merge request of its number as two threads, kept apart in every state file",
		func(ctx SpecContext) {
			issue7 := forge.ThreadRef{Host: "gitlab.example.test", Repo: "grp/app", Space: gitlab.IssueSpace, Number: 7}
			mr7 := forge.ThreadRef{Host: "gitlab.example.test", Repo: "grp/app", Space: gitlab.Space, Number: 7}
			register(ctx)
			out, err := command(ctx, "subscribe", g.URL+"/grp/app/-/issues/7", "--session", sid)
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("subscribed gitlab.example.test/grp/app#7 for session " + sid + "\n"))
			out, err = command(ctx, "subscribe", "gitlab.example.test/grp/app!7", "--session", sid)
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("subscribed gitlab.example.test/grp/app!7 for session " + sid + "\n"))

			Expect(owners(ctx)).To(ConsistOf("gitlab.example.test/grp/app#7 (explicit)",
				"gitlab.example.test/grp/app!7 (own, explicit)"))
			// Each one's state and label events are answered; the content
			// reads that asked for them have ended, and their memory is
			// kept, once the next sweep's detection begins.
			Eventually(func(g2 Gomega) {
				g2.Expect(g.eventsAnswered("issues")).To(BeNumerically(">=", 2), "the issue's events")
				g2.Expect(g.eventsAnswered("merge_requests")).To(BeNumerically(">=", 2), "the merge request's events")
			}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
			sweeps := g.sweepsSeen()
			Eventually(g.sweepsSeen).WithTimeout(timeout).WithPolling(polling).Should(BeNumerically(">", sweeps))
			Eventually(func() error {
				_, statErr := os.Stat(filepath.Join(state, "events.yaml"))
				return statErr
			}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
			stop()

			store, _, err := registry.Open(state)
			Expect(err).NotTo(HaveOccurred())
			defer func() { Expect(store.Close()).To(Succeed()) }()
			Expect(store.Bindings()).To(ConsistOf(
				SatisfyAll(HaveField("Thread", issue7), HaveField("Kind", forge.Issue),
					HaveField("NodeID", "gid://gitlab/Project/7/issues/7"), HaveField("RepoID", "gid://gitlab/Project/7")),
				SatisfyAll(HaveField("Thread", mr7), HaveField("Kind", forge.Change),
					HaveField("NodeID", "gid://gitlab/Project/7/merge_requests/7"), HaveField("RepoID", "gid://gitlab/Project/7")),
			))
			for _, t := range []forge.ThreadRef{issue7, mr7} {
				_, ok := store.Delivered(sid, t)
				Expect(ok).To(BeTrue(), "a record of %v", t)
			}
			var learned []string
			for _, m := range store.ReadMemory() {
				learned = append(learned, m.Host+" "+m.NodeID)
			}
			Expect(learned).To(ConsistOf("gitlab.example.test gid://gitlab/Project/7/issues/7",
				"gitlab.example.test gid://gitlab/Project/7/merge_requests/7"))
			var remembered []string
			for host, entries := range store.TakeEventMemory() {
				for _, e := range entries {
					remembered = append(remembered, host+" "+e.NodeID)
				}
			}
			Expect(remembered).To(ConsistOf("gitlab.example.test gid://gitlab/Project/7/issues/7",
				"gitlab.example.test gid://gitlab/Project/7/merge_requests/7"))

			raw, err := os.ReadFile(filepath.Join(state, "bindings.yaml")) //nolint:gosec // a spec's own file
			Expect(err).NotTo(HaveOccurred())
			Expect(string(raw)).To(SatisfyAll(ContainSubstring("\n      space: issue\n"), ContainSubstring("\n    kind: 2\n")))
			// A GitLab thread's space is the one key the GitHub-only golden
			// lacks; every release that writes YAML writes it.
			keys := func(path string, data ...string) []string {
				return slices.Sorted(maps.Keys(fileKeyPaths(path, data...)))
			}
			Expect(keys(filepath.Join(state, "bindings.yaml"))).To(HaveEach(BeElementOf(
				append(keys("../registry/testdata/bindings.yaml.golden"), "bindings[].thread.space"))))
			Expect(keys(filepath.Join(state, "events.yaml"))).To(HaveEach(BeElementOf(
				keys("../registry/testdata/events.yaml.golden"))))
			names := []string{"pending", "digests", "wakes.sessions", "delivered[].delivered.seen_items", "delivered[].delivered.totals"}
			Expect(keys(filepath.Join(state, "state.yaml"), names...)).To(HaveEach(BeElementOf(
				append(keys("../registry/testdata/state.v4.yaml.golden", names...),
					"delivered[].thread.space", "pending.*[].thread.space"))))
			var version struct{ Version int }
			raw, err = os.ReadFile(filepath.Join(state, "state.yaml")) //nolint:gosec // a spec's own file
			Expect(err).NotTo(HaveOccurred())
			Expect(yaml.Unmarshal(raw, &version)).To(Succeed())
			Expect(version.Version).To(Equal(4))
			Expect(gh.received()).To(BeEmpty())
		})

	It("nominates the merge request a tool's output names after ten issues, and reads none of the issues",
		func(ctx SpecContext) {
			register(ctx)
			var stdout strings.Builder
			for n := 1; n <= 10; n++ {
				fmt.Fprintf(&stdout, "%s/grp/app/-/issues/%d\n", g.URL, n)
			}
			stdout.WriteString(g.URL + "/grp/app/-/merge_requests/7\n")
			event := map[string]any{"session_id": sid, "transcript_path": "/home/u/.claude/projects/-work/" + sid + ".jsonl"}

			out := &syncBuffer{}
			Expect(cli.RunWith(ctx, edges, []string{"hook", "post-tool-use"},
				strings.NewReader(toolEvent(event, map[string]any{"command": "glab issue list"},
					map[string]any{"stdout": stdout.String()})), out, &syncBuffer{})).To(Succeed())

			Expect(out.String()).To(BeEmpty())
			Eventually(owners).WithContext(ctx).WithTimeout(timeout).WithPolling(polling).
				Should(ConsistOf("gitlab.example.test/grp/app!7 (own, inferred)"))
			Expect(g.resolvedAll()).To(Equal(map[int]int{7: 1}))
			Expect(g.reads()).To(BeZero(), "no request read an issue")
		})
})
