package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
)

// madeMR is what the fake GitLab answers a resolve of one merge request
// with: who opened it, its state and when it was created.
type madeMR struct {
	author, state string
	created       time.Time
}

// createdGitLab is the fake GitLab of grp/app with the read a nomination's
// judgement makes, a resolve, answered from made and counted by merge
// request; every other read is mrGitLab's.
type createdGitLab struct {
	*mrGitLab
	made     map[int]madeMR
	resolves map[int]int
}

func newCreatedGitLab() *createdGitLab {
	g := &createdGitLab{
		mrGitLab: &mrGitLab{mrs: map[int]*fakeMR{}, contents: map[int]int{}, events: map[int]int{}},
		made:     map[int]madeMR{}, resolves: map[int]int{},
	}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(g.handle))
	DeferCleanup(g.Close)
	return g
}

// open makes merge request iid, as m describes it.
func (g *createdGitLab) open(iid int, m madeMR) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mrs[iid] = &fakeMR{state: m.state, updatedAt: m.created.UTC().Format(time.RFC3339)}
	g.made[iid] = m
}

// resolved returns how many times merge request iid was resolved.
func (g *createdGitLab) resolved(iid int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.resolves[iid]
}

// resolvedAll returns how many times each merge request was resolved.
func (g *createdGitLab) resolvedAll() map[int]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.resolves)
}

func (g *createdGitLab) handle(w http.ResponseWriter, r *http.Request) {
	defer GinkgoRecover()
	if r.URL.Path == "/api/graphql" {
		raw, err := io.ReadAll(r.Body)
		Expect(err).NotTo(HaveOccurred())
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var q struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		Expect(json.Unmarshal(raw, &q)).To(Succeed())
		if strings.Contains(q.Query, "fragment snapshot") && strings.Contains(q.Query, "fullPath: $path") {
			g.resolve(w, q.Variables)
			return
		}
	}
	g.serve(w, r)
}

// resolve answers a resolve of the merge request vars name.
func (g *createdGitLab) resolve(w http.ResponseWriter, vars map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	Expect(vars["path"]).To(Equal("grp/app"))
	s, ok := vars["iid"].(string)
	Expect(ok).To(BeTrue())
	iid, err := strconv.Atoi(s)
	Expect(err).NotTo(HaveOccurred())
	g.resolves[iid]++
	project := map[string]any{"id": "gid://gitlab/Project/7", "fullPath": "grp/app", "mergeRequest": nil}
	if m, ok := g.made[iid]; ok {
		node := g.snapshot(iid)
		node["author"] = map[string]any{"username": m.author}
		node["createdAt"] = m.created.UTC().Format(time.RFC3339)
		project["mergeRequest"] = node
	}
	Expect(json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{"currentUser": map[string]any{"username": "notify"}, "project": project},
	})).To(Succeed())
}

var _ = Describe("the daemon command judging a merge request a tool's output named on GitLab", func() {
	const sid = "aaaaaaaa-0000-4000-8000-000000000021"

	var (
		g     *createdGitLab
		edges cli.TestEdges
		logs  *syncBuffer
	)

	BeforeEach(func(ctx SpecContext) {
		g = newCreatedGitLab()
		ca := writeFile(filepath.Join(home, "ca.pem"),
			string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: g.Certificate().Raw})))
		writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab, web: '"+g.URL+"', ca-file: "+ca+"}\n")
		edges = cli.TestEdges{Run: glabRunner("glpat-from-glab"), HookDeadline: unhurried}
		socket := control.SocketPath(runtimeDir())

		// The daemon outlives this node, whose context ends with it.
		runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
		logs = &syncBuffer{}
		done := make(chan error, 1)
		go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, logs) }()
		DeferCleanup(func() {
			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		})
		Eventually(func() error {
			_, err := control.Call(ctx, socket, control.Request{Op: control.OpStatus})
			return err
		}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
		body, err := json.Marshal(daemon.HookBody{Event: deliver.EventSessionStart})
		Expect(err).NotTo(HaveOccurred())
		resp, err := control.Call(ctx, socket, control.Request{Op: control.OpHook, Session: sid, Body: body})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
	})

	// hook runs the post-tool-use hook for the session's Bash tool, its
	// event's fields replaced by extra, which response came back from.
	hook := func(ctx context.Context, extra map[string]any, response any) {
		GinkgoHelper()
		event := map[string]any{"session_id": sid, "transcript_path": "/home/u/.claude/projects/-work/" + sid + ".jsonl"}
		maps.Copy(event, extra)
		out := &syncBuffer{}
		Expect(cli.RunWith(ctx, edges, []string{"hook", "post-tool-use"},
			strings.NewReader(toolEvent(event, map[string]any{"command": toolText}, response)), out, &syncBuffer{})).To(Succeed())
		Expect(out.String()).To(BeEmpty())
	}

	// subscribers returns the subscriber bindings status shows.
	subscribers := func(ctx context.Context) []string {
		out := &syncBuffer{}
		Expect(cli.RunWith(ctx, edges, []string{"status"}, nil, out, &syncBuffer{})).To(Succeed())
		var got []string
		for line := range strings.SplitSeq(out.String(), "\n") {
			if o, ok := strings.CutPrefix(line, "  subscriber "); ok {
				got = append(got, o)
			}
		}
		return got
	}

	DescribeTable("binds as the session's inferred subscriber a merge request the account opened a minute ago",
		func(ctx SpecContext, extra map[string]any, response func(web string) any) {
			g.open(1, madeMR{author: "notify", state: "opened", created: time.Now().Add(-time.Minute)})

			hook(ctx, extra, response(g.URL))

			Eventually(subscribers).WithContext(ctx).WithTimeout(timeout).WithPolling(polling).
				Should(ConsistOf("gitlab.example.test/grp/app!1 (own, inferred at creation)"))
			Expect(g.resolved(1)).To(Equal(1))
			Expect(logs.String()).To(ContainSubstring(`"level":"INFO","msg":"session subscribed automatically","session":"` + sid +
				`","thread":"gitlab.example.test/grp/app!1"`))
			Expect(logs.String()).NotTo(ContainSubstring(toolText))
		},
		Entry("named by glab mr create's output", nil, func(web string) any {
			return map[string]any{
				"stdout": web + "/grp/app/-/merge_requests/1\n", "stderr": "\nCreating merge request for feature into main in grp/app\n",
			}
		}),
		Entry("named by git push's output", nil, func(web string) any {
			return map[string]any{"stdout": "", "stderr": pushViewOutput(web, "grp/app", "feature", 1)}
		}),
		Entry("named in an MCP tool's nested result", map[string]any{"tool_name": "mcp__gitlab__create_merge_request"},
			func(web string) any {
				inner, err := json.Marshal(map[string]any{
					"iid": 1, "web_url": web + "/grp/app/-/merge_requests/1", "description": toolText,
					"_links": map[string]any{"self": web + "/api/v4/projects/7/merge_requests/1"},
				})
				Expect(err).NotTo(HaveOccurred())
				return []any{map[string]any{"type": "text", "text": string(inner)}}
			}),
		Entry("named by a subagent's tool, the event giving only the subagent's transcript",
			map[string]any{
				"session_id": "", "agent_id": "agent-a1", "agent_type": "code-worker",
				"transcript_path": "/home/u/.claude/projects/-work/" + sid + "/subagents/agent-a1.jsonl",
			},
			func(web string) any {
				return map[string]any{"stdout": "opened " + web + "/grp/app/-/merge_requests/1."}
			}),
	)

	DescribeTable("reads once and does not bind a merge request a tool's output names that another account opened, "+
		"that is not open or that is not new, and reads nothing for a link that names no merge request",
		func(ctx SpecContext, author, state string, age time.Duration, output func(web string) string, reads int) {
			if author != "" {
				g.open(2, madeMR{author: author, state: state, created: time.Now().Add(-age)})
			}
			g.open(9, madeMR{author: "notify", state: "opened", created: time.Now().Add(-time.Minute)})

			hook(ctx, nil, map[string]any{"stdout": "", "stderr": output(g.URL)})
			// Judged in the order named, so merge request 2 is judged once 9,
			// named after it, is bound.
			hook(ctx, nil, map[string]any{"stdout": g.URL + "/grp/app/-/merge_requests/9\n"})

			Eventually(subscribers).WithContext(ctx).WithTimeout(timeout).WithPolling(polling).
				Should(ConsistOf("gitlab.example.test/grp/app!9 (own, inferred at creation)"))
			want := map[int]int{9: 1}
			if reads > 0 {
				want[2] = reads
			}
			Expect(g.resolvedAll()).To(Equal(want), "no other merge request was read")
		},
		Entry("opened by another account", "alice", "opened", time.Minute,
			func(web string) string { return pushViewOutput(web, "grp/app", "feature", 2) }, 1),
		Entry("closed", "notify", "closed", time.Minute,
			func(web string) string { return pushViewOutput(web, "grp/app", "feature", 2) }, 1),
		Entry("merged", "notify", "merged", time.Minute,
			func(web string) string { return pushViewOutput(web, "grp/app", "feature", 2) }, 1),
		Entry("created eleven minutes ago", "notify", "opened", 11*time.Minute,
			func(web string) string { return pushViewOutput(web, "grp/app", "feature", 2) }, 1),
		Entry("only invited to be created, by a new branch's push", "", "", time.Duration(0),
			func(web string) string { return pushCreateOutput(web, "grp/app", "feature") }, 0),
		Entry("an issue, not a merge request", "", "", time.Duration(0),
			func(web string) string { return "remote:   " + web + "/grp/app/-/issues/2        \n" }, 0),
	)
})
