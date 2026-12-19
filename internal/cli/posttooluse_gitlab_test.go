package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// pushCreateRemote is the message GitLab 16.11 at web sends `git push` of
// branch, a new branch of project path, as git prints it to standard error:
// a link that invites creating a merge request.
func pushCreateRemote(web, path, branch string) string {
	return "remote: \nremote: To create a merge request for " + branch + ", visit:        \n" +
		"remote:   " + web + "/" + path + "/-/merge_requests/new?merge_request%5Bsource_branch%5D=" + branch + "        \n" +
		"remote: \n"
}

// pushCreateOutput is all `git push REMOTE HEAD:refs/heads/BRANCH` of a new
// branch printed to standard error on the disposable instance.
func pushCreateOutput(web, path, branch string) string {
	return pushCreateRemote(web, path, branch) + "To " + web + "/" + path + ".git\n * [new branch]      HEAD -> " +
		branch + "\n"
}

// pushViewRemote is the message GitLab 16.11 at web sends `git push` to
// branch of project path when merge request n is open from it, as git
// prints it to standard error: a link to n.
func pushViewRemote(web, path, branch string, n int) string {
	return fmt.Sprintf("remote: \nremote: View merge request for %s:        \n"+
		"remote:   %s/%s/-/merge_requests/%d        \nremote: \n", branch, web, path, n)
}

// pushViewOutput is all `git push REMOTE HEAD:refs/heads/BRANCH` to a merge
// request's branch printed to standard error on the disposable instance,
// with the commits it recorded.
func pushViewOutput(web, path, branch string, n int) string {
	return pushViewRemote(web, path, branch, n) + "To " + web + "/" + path + ".git\n   89e43ed..b566026  HEAD -> " +
		branch + "\n"
}

// mergeRequestOn is merge request n of path on host, as the hook names it.
func mergeRequestOn(host, path string, n int) daemon.ThreadBody {
	return daemon.ThreadBody{Host: host, Repo: path, Space: gitlab.Space, Number: n}
}

var _ = Describe("hook post-tool-use on a GitLab host", func() {
	const web = "https://gitlab.example.test"

	var stdout, stderr *syncBuffer

	BeforeEach(func() {
		stdout, stderr = &syncBuffer{}, &syncBuffer{}
		GinkgoT().Setenv(cli.EnvSessionID, "env-session")
		writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab}\n")
	})

	run := func(ctx context.Context, stdin io.Reader) {
		GinkgoHelper()
		Expect(cli.RunWith(ctx, cli.TestEdges{HookDeadline: unhurried}, []string{"hook", "post-tool-use"}, stdin, stdout,
			stderr)).To(Succeed())
		Expect(stdout.String()).To(BeEmpty())
	}

	okDaemon := func() func() []control.Request {
		h := startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK}
		})
		return func() []control.Request { return requests(h) }
	}

	It("nominates what an MCP tool's nested result links, once, and none of its API or other links", func(ctx SpecContext) {
		got := okDaemon()
		inner, err := json.Marshal(map[string]any{
			"iid": 3, "web_url": web + "/grp/sub/app/-/merge_requests/3", "references": map[string]any{"full": "grp/sub/app!3"},
			"_links": map[string]any{
				"self":  web + "/api/v4/projects/7/merge_requests/3",
				"notes": web + "/api/v4/projects/7/merge_requests/3/notes",
			},
			"diff_url":       web + "/grp/sub/app/-/merge_requests/3/diffs",
			"source_project": map[string]any{"web_url": web + "/grp/sub/app"},
			"head_pipeline":  map[string]any{"web_url": web + "/grp/sub/app/-/pipelines/9"},
			"description":    toolText,
		})
		Expect(err).NotTo(HaveOccurred())

		run(ctx, strings.NewReader(toolEvent(map[string]any{"tool_name": "mcp__gitlab__create_merge_request"},
			map[string]any{"title": "x"}, []any{map[string]any{"type": "text", "text": string(inner)}})))

		Expect(got()).To(HaveLen(1))
		Expect(got()[0].Body).NotTo(ContainSubstring(toolText))
		Expect(nominateBody(got()[0]).Threads).To(Equal([]daemon.ThreadBody{mergeRequestOn("gitlab.example.test", "grp/sub/app", 3)}))
	})

	It("nominates from a subagent, for the event's session, with its agent's id and type and its transcript path",
		func(ctx SpecContext) {
			got := okDaemon()
			transcript := "/home/u/.claude/projects/-work/stdin-session/subagents/agent-a1.jsonl"

			run(ctx, strings.NewReader(toolEvent(
				map[string]any{"agent_id": "agent-a1", "agent_type": "code-worker", "transcript_path": transcript},
				map[string]any{"command": "./make-mr.sh"}, map[string]any{"stdout": "opened " + web + "/grp/sub/app/-/merge_requests/4."})))

			Expect(got()).To(HaveLen(1))
			Expect(got()[0].Session).To(Equal("stdin-session"))
			Expect(nominateBody(got()[0])).To(Equal(daemon.NominateBody{
				Threads: []daemon.ThreadBody{mergeRequestOn("gitlab.example.test", "grp/sub/app", 4)},
				Agent:   "agent-a1", AgentType: "code-worker", Transcript: transcript,
			}))
		})

	It("nominates a merge request under a web base with a port and a path, and none beside it", func(ctx SpecContext) {
		writeFile(configPath(), "hosts:\n  code.example.test: {provider: gitlab, web: 'https://code.example.test:8443/gitlab'}\n")
		got := okDaemon()

		run(ctx, strings.NewReader(toolEvent(nil, map[string]any{"command": "glab mr create"}, map[string]any{
			"stdout": "https://code.example.test:8443/gitlab/team/svc/-/merge_requests/12\n" +
				"https://code.example.test/gitlab/team/svc/-/merge_requests/13\n" +
				"https://code.example.test:8443/team/svc/-/merge_requests/14\n" +
				"https://code.example.test:9443/gitlab/team/svc/-/merge_requests/15\n",
		})))

		Expect(got()).To(HaveLen(1))
		Expect(nominateBody(got()[0]).Threads).To(Equal([]daemon.ThreadBody{mergeRequestOn("code.example.test", "team/svc", 12)}))
	})

	Describe("git push's output", func() {
		It("sends nothing for a new branch, whose link invites creating a merge request", func(ctx SpecContext) {
			got := okDaemon()

			run(ctx, strings.NewReader(toolEvent(nil, map[string]any{"command": "git push origin HEAD:refs/heads/feature"},
				map[string]any{"stdout": "", "stderr": pushCreateOutput(web, "grp/sub/app", "feature")})))

			Expect(got()).To(BeEmpty())
		})

		It("nominates the merge request open from the branch it pushed to", func(ctx SpecContext) {
			got := okDaemon()

			run(ctx, strings.NewReader(toolEvent(nil, map[string]any{"command": "git push origin HEAD:refs/heads/feature"},
				map[string]any{"stdout": "", "stderr": pushViewOutput(web, "grp/sub/app", "feature", 6)})))

			Expect(got()).To(HaveLen(1))
			Expect(nominateBody(got()[0]).Threads).To(Equal([]daemon.ThreadBody{mergeRequestOn("gitlab.example.test", "grp/sub/app", 6)}))
		})
	})
})
