package main

import (
	"bytes"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("gitlab-instance", func() {
	var (
		dir    string
		podman *fakePodman
		gitlab *fakeGitLab
		server *httptest.Server
		out    *bytes.Buffer
		in     *Instance
	)

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		podman = newFakePodman()
		gitlab, server = newFakeGitLab(podman)
		DeferCleanup(server.Close)
		out = &bytes.Buffer{}
		in = &Instance{
			Dir:         dir,
			Runner:      podman,
			Out:         out,
			Client:      server.Client(),
			Base:        server.URL,
			Poll:        time.Millisecond,
			ReadyWithin: time.Second,
		}
	})

	const (
		pod     = "claude-notify-gitlab"
		srv     = "claude-notify-gitlab-server"
		runner  = "claude-notify-gitlab-runner"
		eeImage = "docker.io/gitlab/gitlab-ee:16.11.10-ee.0"
		rnImage = "docker.io/gitlab/gitlab-runner:v16.11.4"
	)

	Describe("up", func() {
		It("builds the instance from nothing with podman commands in order", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			want := []string{"pull " + eeImage, "pull " + rnImage, "network create " + pod}
			for _, v := range volumeNames {
				want = append(want, "volume create "+v)
			}
			want = append(want,
				"pod create "+pod,
				"create "+srv, "cp "+srv,
				"create "+runner, "cp "+runner,
				"pod start "+pod,
				"exec "+srv+" gitlab-rails",
				"exec "+srv+" gitlab-rails",
				"exec "+runner+" gitlab-runner",
			)
			Expect(podman.takeOps()).To(Equal(want))
		})

		It("puts both containers in one pod that publishes only 127.0.0.1:8943", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			var podCreates, containerCreates [][]string
			for _, c := range podman.cmds {
				Expect(c.Args).NotTo(ContainElement(Or(Equal("-p"), Equal("-P"), Equal("--publish-all"), HavePrefix("--publish="), HavePrefix("--network=host"))), "podman %q", c.Args)
				if c.Args[0] == "pod" && c.Args[1] == "create" {
					podCreates = append(podCreates, c.Args)
				}
				if c.Args[0] == "create" {
					containerCreates = append(containerCreates, c.Args)
				}
				if c.Args[0] != "pod" || c.Args[1] != "create" {
					Expect(c.Args).NotTo(ContainElement("--publish"), "podman %q", c.Args)
				}
			}
			Expect(podCreates).To(HaveLen(1))
			Expect(flagValue(podCreates[0], "--publish")).To(Equal("127.0.0.1:8943:8943"))
			publishes := 0
			for _, a := range podCreates[0] {
				if a == "--publish" {
					publishes++
				}
			}
			Expect(publishes).To(Equal(1), "pod create %q", podCreates[0])
			Expect(containerCreates).To(HaveLen(2))
			for _, c := range containerCreates {
				Expect(flagValue(c, "--pod")).To(Equal(pod), "podman %q", c)
			}
		})

		It("labels what it creates with the directory it was brought up from", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			Expect(podman.pods[pod]).To(HaveKeyWithValue(ownerLabel, dir))
			Expect(podman.networks[pod]).To(HaveKeyWithValue(ownerLabel, dir))
			for _, v := range volumeNames {
				Expect(podman.volumes[v]).To(HaveKeyWithValue(ownerLabel, dir), "volume %s", v)
			}
		})

		It("writes an env file holding exactly the instance's keys", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			env := readEnv(filepath.Join(dir, ".gitlab-live", "env"))
			live := filepath.Join(dir, ".gitlab-live")
			Expect(env).To(Equal(map[string]string{
				"CLAUDE_NOTIFY_GITLAB_WEB":               "https://localhost:8943",
				"CLAUDE_NOTIFY_GITLAB_API":               "https://localhost:8943/api",
				"CLAUDE_NOTIFY_GITLAB_CA":                filepath.Join(live, "ca.pem"),
				"CLAUDE_NOTIFY_GITLAB_ACCOUNT":           "notify",
				"CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_ROOT":   filepath.Join(live, "tokens", "root"),
				"CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_NOTIFY": filepath.Join(live, "tokens", "notify"),
				"CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_ALICE":  filepath.Join(live, "tokens", "alice"),
				"CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_BOB":    filepath.Join(live, "tokens", "bob"),
				"CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_CAROL":  filepath.Join(live, "tokens", "carol"),
				"CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_DAVE":   filepath.Join(live, "tokens", "dave"),
				"CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_BOT":    filepath.Join(live, "tokens", "bot"),
			}))
			for _, user := range []string{"notify", "alice", "bob", "carol", "dave"} {
				Expect(os.ReadFile(filepath.Join(live, "tokens", user))).To(BeEquivalentTo(fakeUserToken(user)), "user %s", user)
			}
			Expect(os.ReadFile(filepath.Join(live, "tokens", "bot"))).To(BeEquivalentTo(fakeBotToken))
			Expect(os.ReadFile(filepath.Join(live, "tokens", "root"))).To(BeEquivalentTo(podman.rootToken))
		})

		It("asks for read_api for notify, api for the others, and sudo for root", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			Expect(gitlab.scopes).To(Equal(map[string][]string{
				"notify": {"read_api"}, "alice": {"api"}, "bob": {"api"}, "carol": {"api"}, "dave": {"api"}, "bot": {"api"},
			}))
			var script string
			for _, c := range podman.cmds {
				if slices.Contains(c.Args, "gitlab-rails") && len(c.Stdin) > 0 {
					script = strings.Join(c.Args, " ")
				}
			}
			Expect(script).To(ContainSubstring("scopes: [:api, :sudo]"))
		})

		It("makes the groups and projects public, so that a user with no membership can comment", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			Expect(gitlab.visibility).To(Equal(map[string]string{
				"grp": "public", "grp/sub": "public", "grp/sub/app": "public", "notify/own": "public",
			}))
		})

		It("switches off what phones home", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			Expect(gitlab.settings).To(Equal(map[string]any{
				"version_check_enabled": false, "usage_ping_enabled": false, "gravatar_enabled": false,
				"snowplow_enabled": false, "update_runner_versions_enabled": false, "signup_enabled": false,
			}))
			for _, c := range podman.cmds {
				if c.Args[0] == "network" && c.Args[1] == "create" {
					Expect(c.Args).To(ContainElements("--disable-dns", "--opt", "no_default_route=1"))
				}
			}
		})

		It("prints no token", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			Expect(out.String()).NotTo(BeEmpty())
			for _, token := range []string{
				podman.rootToken, fakeRunnerToken, fakeBotToken, fakeUserToken("notify"), fakeUserToken("alice"),
				fakeUserToken("bob"), fakeUserToken("carol"), fakeUserToken("dave"),
			} {
				Expect(out.String()).NotTo(ContainSubstring(token))
			}
			Expect(out.String()).NotTo(ContainSubstring("glpat-"))
			Expect(out.String()).NotTo(ContainSubstring("glrt-"))
		})

		It("is idempotent", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())
			podman.takeOps()
			first, err := os.ReadFile(filepath.Join(dir, ".gitlab-live", "env"))
			Expect(err).NotTo(HaveOccurred())

			Expect(in.Up(ctx)).To(Succeed())

			Expect(podman.takeOps()).To(Equal([]string{"pod start " + pod}))
			Expect(os.ReadFile(filepath.Join(dir, ".gitlab-live", "env"))).To(Equal(first))
		})

		It("gives up when the instance is not ready in time", func(ctx SpecContext) {
			gitlab.ready = false
			in.ReadyWithin = 20 * time.Millisecond

			Expect(in.Up(ctx)).To(MatchError(ContainSubstring("not ready")))
		})
	})

	Describe("seed", func() {
		It("gives both projects a pipeline of a passing, a failing, an allowed-to-fail, a manual and an on_failure job", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			for _, project := range []string{"grp/sub/app", "notify/own"} {
				ci := gitlab.files[gitlab.projects[project]][".gitlab-ci.yml"]
				Expect(ci).To(ContainSubstring(`$CI_PIPELINE_SOURCE == "merge_request_event"`), "project %s", project)
				Expect(ci).To(ContainSubstring("allow_failure: true"), "project %s", project)
				Expect(ci).To(ContainSubstring("when: manual"), "project %s", project)
				Expect(ci).To(ContainSubstring("when: on_failure"), "project %s", project)
				Expect(ci).To(ContainSubstring("exit 1"), "project %s", project)
			}
		})

		It("commits nothing when the projects already hold the seed", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())
			before := maps.Clone(gitlab.commits)

			Expect(in.Seed(ctx)).To(Succeed())

			Expect(gitlab.commits).To(Equal(before))
		})

		It("deletes a branch the list still names after its deletion", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())
			app := gitlab.projects["grp/sub/app"]
			gitlab.mu.Lock()
			gitlab.branches[app] = []string{"live-1", "live-2"}
			gitlab.mu.Unlock()

			Expect(in.Seed(ctx)).To(Succeed())

			gitlab.mu.Lock()
			defer gitlab.mu.Unlock()
			Expect(gitlab.branches[app]).To(BeEmpty())
		})
	})

	Describe("down", func() {
		It("removes only what up made, and .gitlab-live", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())
			created := map[string]bool{}
			for _, op := range podman.takeOps() {
				verb, name, _ := strings.Cut(op, " create ")
				if name != "" {
					created[verb+" "+name] = true
				}
			}

			Expect(in.Down(ctx, DownOptions{})).To(Succeed())

			removed := map[string]bool{}
			for _, op := range podman.takeOps() {
				verb, name, ok := strings.Cut(op, " rm ")
				Expect(ok).To(BeTrue(), "down did %q", op)
				removed[verb+" "+name] = true
			}
			Expect(removed).To(Equal(created))
			Expect(podman.left()).To(ConsistOf("image "+eeImage, "image "+rnImage))
			Expect(filepath.Join(dir, ".gitlab-live")).NotTo(BeAnExistingFile())
			for _, c := range podman.cmds {
				Expect(c.Args).NotTo(ContainElement(Or(Equal("-a"), Equal("--all"), Equal("prune"))), "podman %q", c.Args)
			}
		})

		It("given --images also removes the two images", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(Succeed())

			Expect(in.Down(ctx, DownOptions{Images: true})).To(Succeed())

			Expect(podman.left()).To(BeEmpty())
		})

		It("does nothing when there is nothing", func(ctx SpecContext) {
			Expect(in.Down(ctx, DownOptions{})).To(Succeed())

			Expect(podman.takeOps()).To(BeEmpty())
		})
	})

	Describe("an instance brought up from another directory", func() {
		const other = "/somewhere/else"
		const refusal = "the instance belongs to /somewhere/else; run this from there, or remove it with down --force"

		BeforeEach(func() {
			podman.networks[pod] = map[string]string{ownerLabel: other}
			podman.pods[pod] = map[string]string{ownerLabel: other}
			podman.containers[srv] = pod
		})

		It("is refused by up", func(ctx SpecContext) {
			Expect(in.Up(ctx)).To(MatchError(refusal))
			Expect(podman.takeOps()).To(BeEmpty())
		})

		It("is refused by seed", func(ctx SpecContext) {
			Expect(in.Seed(ctx)).To(MatchError(refusal))
			Expect(podman.takeOps()).To(BeEmpty())
		})

		It("is refused by down", func(ctx SpecContext) {
			Expect(in.Down(ctx, DownOptions{})).To(MatchError(refusal))
			Expect(podman.takeOps()).To(BeEmpty())
		})

		It("is removed by down --force", func(ctx SpecContext) {
			Expect(in.Down(ctx, DownOptions{Force: true})).To(Succeed())

			Expect(podman.takeOps()).To(Equal([]string{"pod rm " + pod, "network rm " + pod}))
			Expect(podman.left()).To(BeEmpty())
		})
	})

	Describe("the command line", func() {
		It("names its commands when given none", func(ctx SpecContext) {
			var stderr bytes.Buffer
			Expect(run(ctx, nil, out, &stderr)).To(Equal(2))
			Expect(stderr.String()).To(ContainSubstring("usage: gitlab-instance up | seed | down [--images] [--force]"))
		})
	})
})

var volumeNames = []string{
	"claude-notify-gitlab-config", "claude-notify-gitlab-logs", "claude-notify-gitlab-data",
	"claude-notify-gitlab-runner-config", "claude-notify-gitlab-runner-home",
}

func readEnv(path string) map[string]string {
	data, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred())
	env := map[string]string{}
	for line := range strings.Lines(string(data)) {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		Expect(ok).To(BeTrue(), "line %q", line)
		env[k] = v
	}
	return env
}
