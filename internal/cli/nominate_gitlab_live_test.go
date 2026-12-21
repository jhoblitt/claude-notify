//go:build gitlab

package cli_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// These specs run the daemon command against the disposable instance `make
// gitlab-up` built, and feed its post-tool-use hook what glab and git
// print there.
var _ = Describe("binding at creation on the disposable GitLab", Label("integration", "gitlab"), func() {
	const (
		sid   = "aaaaaaaa-0000-4000-8000-000000000022"
		path  = "grp/sub/app"
		poll  = time.Second
		bound = 2 * time.Minute
	)

	var (
		env     map[string]string
		web     string
		edges   cli.TestEdges
		notify  liveActor
		alice   liveActor
		project int64
		logs    *syncBuffer
		outputs *syncBuffer
	)

	BeforeEach(func(ctx SpecContext) {
		env = liveEnv()
		web = env["CLAUDE_NOTIFY_GITLAB_WEB"]
		root := newLiveActor(env, "ROOT", "")
		notify = liveActor{http: root.http, api: root.api, token: root.token, sudo: "notify"}
		alice = newLiveActor(env, "ALICE", "")
		var p struct {
			ID int64 `json:"id"`
		}
		root.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(path), nil, &p)
		project = p.ID
		edges = cli.TestEdges{Run: fakeRunner(""), HookDeadline: timeout}
		logs, outputs = &syncBuffer{}, &syncBuffer{}
		writeFile(configPath(), fmt.Sprintf(`hosts:
  localhost:
    provider: gitlab
    web: %s
    api: %s
    ca-file: %s
    token-file: %s
    requests-per-minute: 300
`, web, env["CLAUDE_NOTIFY_GITLAB_API"], env["CLAUDE_NOTIFY_GITLAB_CA"], env["CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_NOTIFY"]))

		socket := control.SocketPath(runtimeDir())
		// The daemon outlives this node, whose context ends with it.
		runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
		done := make(chan error, 1)
		go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, logs) }()
		DeferCleanup(func() {
			stop()
			Eventually(done).WithTimeout(bound).WithPolling(polling).Should(Receive(BeNil()))
		})
		Eventually(func() error {
			_, err := control.Call(ctx, socket, control.Request{Op: control.OpStatus})
			return err
		}).WithContext(ctx).WithTimeout(bound).WithPolling(polling).Should(Succeed())
		body, err := json.Marshal(daemon.HookBody{Event: deliver.EventSessionStart})
		Expect(err).NotTo(HaveOccurred())
		resp, err := control.Call(ctx, socket, control.Request{Op: control.OpHook, Session: sid, Body: body})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.OK).To(BeTrue(), "outcome %q", resp.Outcome)
	})

	// event is the session's PostToolUse event for a Bash command that
	// printed stdout and stderr.
	event := func(command, stdout, stderr string) string {
		return toolEvent(map[string]any{"session_id": sid, "transcript_path": "/home/u/.claude/projects/-work/" + sid + ".jsonl"},
			map[string]any{"command": command}, map[string]any{"stdout": stdout, "stderr": stderr, "interrupted": false})
	}

	// hook runs the post-tool-use hook for ev.
	hook := func(ctx context.Context, ev string) {
		GinkgoHelper()
		out := &syncBuffer{}
		Expect(cli.RunWith(ctx, edges, []string{"hook", "post-tool-use"}, strings.NewReader(ev), out, logs)).To(Succeed())
		Expect(out.String()).To(BeEmpty())
	}

	// subscribers returns the subscriber bindings status shows.
	subscribers := func(ctx context.Context) []string {
		out := &syncBuffer{}
		Expect(cli.RunWith(ctx, edges, []string{"status"}, nil, out, logs)).To(Succeed())
		fmt.Fprint(outputs, out.String())
		var got []string
		for line := range strings.SplitSeq(out.String(), "\n") {
			if o, ok := strings.CutPrefix(line, "  subscriber "); ok {
				got = append(got, o)
			}
		}
		return got
	}

	inferred := func(iid int) string { return fmt.Sprintf("localhost/%s!%d (own, inferred at creation)", path, iid) }

	// scanned returns the threads the hook finds in ev on the configured
	// GitLab host.
	scanned := func(ev string) []forge.ThreadRef {
		reg, err := forge.NewRegistry(gitlab.New())
		Expect(err).NotTo(HaveOccurred())
		return cli.ScanToolEvent([]byte(ev), reg, []forge.Host{{Name: "localhost", Provider: "gitlab", Web: web}}).Threads
	}

	// openMR has notify open a merge request from branch into main.
	openMR := func(ctx context.Context, branch string) int {
		GinkgoHelper()
		var mr struct {
			IID int `json:"iid"`
		}
		notify.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/merge_requests", project), map[string]any{
			"source_branch": branch, "target_branch": "main", "title": "binding at creation",
		}, &mr)
		return mr.IID
	}

	// git runs git in dir as alice, over HTTPS to the instance with its CA,
	// with no configuration of the user's or the system's, and returns what
	// it printed on standard output and standard error.
	git := func(ctx context.Context, dir string, args ...string) (string, string) {
		GinkgoHelper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"HOME=" + home, "PATH=" + os.Getenv("PATH"), "LANG=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=alice", "GIT_AUTHOR_EMAIL=alice@example.invalid",
			"GIT_COMMITTER_NAME=alice", "GIT_COMMITTER_EMAIL=alice@example.invalid",
			"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=http.sslCAInfo", "GIT_CONFIG_VALUE_0=" + env["CLAUDE_NOTIFY_GITLAB_CA"],
			"GIT_CONFIG_KEY_1=http.extraHeader",
			"GIT_CONFIG_VALUE_1=Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("alice:"+alice.token)),
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		Expect(cmd.Run()).To(Succeed(), "git %v:\n%s", args, stderr.String())
		Expect(stdout.String() + stderr.String()).NotTo(ContainSubstring(alice.token))
		return stdout.String(), stderr.String()
	}

	// commit commits a new file on the checked-out branch of dir.
	commit := func(ctx context.Context, dir, name string) {
		GinkgoHelper()
		Expect(os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o600)).To(Succeed())
		git(ctx, dir, "add", name)
		git(ctx, dir, "commit", "-q", "-m", name)
	}

	It("binds the merge request notify opened, named by glab mr create's output or by a push to its branch, "+
		"and nothing a new branch's push invites", func(ctx SpecContext) {
		remote := web + "/" + path + ".git"
		dir := filepath.Join(home, "app")
		Expect(os.Mkdir(dir, 0o700)).To(Succeed())
		git(ctx, dir, "init", "-q")
		git(ctx, dir, "fetch", "-q", remote, "main")

		By("glab mr create's output binds the merge request notify opened")
		glabBranch := fmt.Sprintf("notify-glab-%d", time.Now().UnixNano())
		git(ctx, dir, "checkout", "-q", "-b", glabBranch, "FETCH_HEAD")
		commit(ctx, dir, glabBranch+".txt")
		git(ctx, dir, "push", "-q", remote, "HEAD:refs/heads/"+glabBranch)
		glabMR := openMR(ctx, glabBranch)
		created := event("glab mr create --fill --yes", fmt.Sprintf("%s/%s/-/merge_requests/%d\n", web, path, glabMR),
			"\nCreating merge request for "+glabBranch+" into main in "+path+"\n")
		hook(ctx, created)
		Eventually(subscribers).WithContext(ctx).WithTimeout(bound).WithPolling(poll).Should(ConsistOf(inferred(glabMR)))

		By("a push of a new branch invites a merge request, which the hook does not nominate")
		pushBranch := fmt.Sprintf("notify-push-%d", time.Now().UnixNano())
		git(ctx, dir, "checkout", "-q", "-b", pushBranch, "FETCH_HEAD")
		commit(ctx, dir, pushBranch+".txt")
		out, invited := git(ctx, dir, "push", remote, "HEAD:refs/heads/"+pushBranch)
		fmt.Fprintf(GinkgoWriter, "git push of a new branch, standard output:\n%q\nstandard error:\n%q\n", out, invited)
		Expect(out).To(BeEmpty())
		Expect(invited).To(HavePrefix(pushCreateRemote(web, path, pushBranch)))
		Expect(invited).To(HaveSuffix(" * [new branch]      HEAD -> " + pushBranch + "\n"))
		Expect(scanned(event("git push", "", invited))).To(BeEmpty())
		hook(ctx, event("git push", "", invited))

		By("notify opens a merge request from it; the next push names it, and the hook's nomination binds it")
		pushMR := openMR(ctx, pushBranch)
		commit(ctx, dir, pushBranch+"-2.txt")
		out, viewed := git(ctx, dir, "push", remote, "HEAD:refs/heads/"+pushBranch)
		fmt.Fprintf(GinkgoWriter, "git push to a merge request's branch, standard output:\n%q\nstandard error:\n%q\n", out, viewed)
		Expect(out).To(BeEmpty())
		Expect(viewed).To(HavePrefix(pushViewRemote(web, path, pushBranch, pushMR)))
		Expect(viewed).To(MatchRegexp(`\n   [0-9a-f]+\.\.[0-9a-f]+  HEAD -> ` + pushBranch + `\n$`))
		Expect(scanned(event("git push", "", viewed))).To(Equal([]forge.ThreadRef{
			{Host: "localhost", Repo: path, Space: gitlab.Space, Number: pushMR},
		}))
		hook(ctx, event("git push", "", viewed))
		Eventually(subscribers).WithContext(ctx).WithTimeout(bound).WithPolling(poll).
			Should(ConsistOf(inferred(glabMR), inferred(pushMR)))

		By("a push to the first merge request's branch names it again; once judged, it stays bound as it was")
		git(ctx, dir, "checkout", "-q", glabBranch)
		commit(ctx, dir, glabBranch+"-2.txt")
		_, again := git(ctx, dir, "push", remote, "HEAD:refs/heads/"+glabBranch)
		Expect(again).To(HavePrefix(pushViewRemote(web, path, glabBranch, glabMR)))
		hook(ctx, event("git push", "", again))
		// Nominations are judged in the order named, so the first merge
		// request's is judged once a third, named after it, is bound.
		lastBranch := fmt.Sprintf("notify-last-%d", time.Now().UnixNano())
		git(ctx, dir, "checkout", "-q", "-b", lastBranch, "FETCH_HEAD")
		commit(ctx, dir, lastBranch+".txt")
		git(ctx, dir, "push", "-q", remote, "HEAD:refs/heads/"+lastBranch)
		lastMR := openMR(ctx, lastBranch)
		hook(ctx, event("glab mr create --fill --yes", fmt.Sprintf("%s/%s/-/merge_requests/%d\n", web, path, lastMR), ""))
		Eventually(subscribers).WithContext(ctx).WithTimeout(bound).WithPolling(poll).
			Should(ConsistOf(inferred(glabMR), inferred(pushMR), inferred(lastMR)))

		By("the log at info and above, and every output, hold no token")
		Expect(logs.String()).To(ContainSubstring(`"level":"INFO","msg":"session subscribed automatically","session":"` + sid + `"`))
		Expect(logs.String()).NotTo(ContainSubstring(`"level":"DEBUG"`))
		for k, file := range env {
			if !strings.HasPrefix(k, "CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_") {
				continue
			}
			token, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())
			Expect(logs.String()).NotTo(ContainSubstring(strings.TrimSpace(string(token))), k)
			Expect(outputs.String()).NotTo(ContainSubstring(strings.TrimSpace(string(token))), k)
		}
	})
})
