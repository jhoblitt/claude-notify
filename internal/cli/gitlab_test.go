package cli_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/cli/clifakes"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

// badRef is the bad-reference error with github.com configured and no
// GitLab host.
const badRef = "not a thread reference: use https://github.com/OWNER/REPO/pull/N, " +
	"https://github.com/OWNER/REPO/issues/N or OWNER/REPO#N, or for a security advisory " +
	"https://github.com/OWNER/REPO/security/advisories/GHSA-ID or OWNER/REPO#GHSA-ID"

// badRefGitLab is the bad-reference error with github.com and a GitLab host
// configured.
const badRefGitLab = badRef + "; for a GitLab host, https://HOST/PATH/-/merge_requests/N or " +
	"https://HOST/PATH/-/issues/N, HOST/PATH!N or HOST/PATH#N, or PATH!N when one GitLab host is configured"

// badRefGitLabOnly is the bad-reference error with a GitLab host configured
// and no entry for github.com.
const badRefGitLabOnly = "not a thread reference: for a GitLab host, use https://HOST/PATH/-/merge_requests/N or " +
	"https://HOST/PATH/-/issues/N, HOST/PATH!N or HOST/PATH#N, or PATH!N when one GitLab host is configured"

// Configurations of github.com and one GitLab host: the GitLab host alone,
// both on, and github.com switched off.
const (
	gitLabOnly        = "hosts:\n  gitlab.example.test: {provider: gitlab}\n"
	gitHubAndGitLab   = "hosts:\n  github.com: {provider: github}\n  gitlab.example.test: {provider: gitlab}\n"
	gitHubOffGitLabOn = "hosts:\n  github.com: {provider: github, enabled: false}\n  gitlab.example.test: {provider: gitlab}\n"
)

// issueOn is issue n of path on host, as a binding command sends it.
func issueOn(host, path string, n int) daemon.ThreadBody {
	return daemon.ThreadBody{Host: host, Repo: path, Space: gitlab.IssueSpace, Number: n}
}

// gitLabThread is merge request 3 of grp/app on gitlab.example.test, as a
// binding command sends it.
var gitLabThread = daemon.ThreadBody{Host: "gitlab.example.test", Repo: "grp/app", Space: gitlab.Space, Number: 3}

// glabRunner answers the glab call GitLab's default token source makes with
// token, and fails anything else.
func glabRunner(token string) *clifakes.FakeCommandRunner {
	run := &clifakes.FakeCommandRunner{}
	run.OutputStub = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == "env" && slices.Contains(args, "glab") {
			return []byte(token + "\n"), nil
		}
		return nil, errors.New("no such program here")
	}
	return run
}

// glabCalls counts the glab runs run was asked for.
func glabCalls(run *clifakes.FakeCommandRunner) int {
	n := 0
	for i := range run.OutputCallCount() {
		if _, name, args := run.OutputArgsForCall(i); name == "env" && slices.Contains(args, "glab") {
			n++
		}
	}
	return n
}

var _ = Describe("GitLab in the real registry", func() {
	var (
		run   *clifakes.FakeCommandRunner
		edges cli.TestEdges
	)

	BeforeEach(func() {
		run = glabRunner("glpat-from-glab")
		edges = cli.TestEdges{Run: run}
	})

	It("loads a configuration naming a GitLab host, and no other", func(ctx SpecContext) {
		writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab}\n")

		cfg, err := cli.LoadConfigWith(ctx, edges)

		Expect(err).NotTo(HaveOccurred())
		Expect(cli.HostTable(cfg)).To(Equal([]forge.Host{
			{Name: "gitlab.example.test", Provider: "gitlab", Web: "https://gitlab.example.test"},
		}))
	})

	It("runs glab once for three reads within an interval, with no token source configured", func(ctx SpecContext) {
		var (
			mu    sync.Mutex
			auths []string
		)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			mu.Unlock()
			if r.URL.Path != "/api/v4/user" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			Expect(json.NewEncoder(w).Encode(map[string]any{"username": "notify"})).To(Succeed())
		}))
		DeferCleanup(srv.Close)
		ca := writeFile(filepath.Join(home, "ca.pem"),
			string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
		writeFile(configPath(), "interval: 1m\nhosts:\n  gitlab.example.test: {provider: gitlab, web: '"+srv.URL+
			"', ca-file: "+ca+"}\n")
		cfg, err := cli.LoadConfigWith(ctx, edges)
		Expect(err).NotTo(HaveOccurred())
		c, err := cli.Connect(edges, cfg, "gitlab.example.test", time.Now)
		Expect(err).NotTo(HaveOccurred())
		client, err := c.Open()
		Expect(err).NotTo(HaveOccurred())

		for range 3 {
			Expect(client.Account(ctx)).To(HaveField("Login", "notify"))
		}

		Expect(glabCalls(run)).To(Equal(1))
		_, name, args := run.OutputArgsForCall(0)
		Expect(name).To(Equal("env"))
		Expect(args[0]).To(Equal("-i"))
		Expect(args[len(args)-6:]).To(Equal([]string{
			"glab", "config", "get", "token", "--host", strings.TrimPrefix(srv.URL, "https://"),
		}))
		mu.Lock()
		defer mu.Unlock()
		Expect(auths).To(HaveLen(6), "a user and a scopes read for each account read")
		Expect(auths).To(HaveEach("Bearer glpat-from-glab"))
		Expect(c.Source()).To(Equal("GitLab's default source"))
	})

	Describe("a binding command's reference", func() {
		// subscribeSent runs `subscribe ref` against a daemon that accepts
		// everything, and returns the thread its request named, what it
		// printed, and how many requests it sent.
		subscribeSent := func(ctx context.Context, ref string) (daemon.ThreadBody, string, int, error) {
			h := startDaemon(func(control.Request) control.Response {
				return control.Response{OK: true, Body: json.RawMessage("{}")}
			})
			out := &syncBuffer{}
			err := cli.RunWith(ctx, edges, []string{"subscribe", ref, "--session", "s1"}, nil, out, &syncBuffer{})
			var body daemon.ThreadBody
			rs := requests(h)
			if len(rs) == 1 {
				Expect(json.Unmarshal(rs[0].Body, &body)).To(Succeed())
			}
			return body, out.String(), len(rs), err
		}

		// subscribe runs `subscribe ref` against a daemon that accepts
		// everything, and returns the thread its request named.
		subscribe := func(ctx context.Context, ref string) (daemon.ThreadBody, error) {
			body, _, _, err := subscribeSent(ctx, ref)
			return body, err
		}

		It("sends a GitLab host's short form as its host, path, space and number", func(ctx SpecContext) {
			writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab}\n")

			body, err := subscribe(ctx, "gitlab.example.test/grp/app!3")

			Expect(err).NotTo(HaveOccurred())
			Expect(body).To(Equal(gitLabThread))
		})

		It("reads a path's short form on the one GitLab host", func(ctx SpecContext) {
			writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab}\n")

			body, err := subscribe(ctx, "grp/app!3")

			Expect(err).NotTo(HaveOccurred())
			Expect(body).To(Equal(gitLabThread))
		})

		It("names GitLab's forms when a path's short form names no one GitLab host", func(ctx SpecContext) {
			writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab}\n  gl.example.test: {provider: gitlab}\n")

			_, err := subscribe(ctx, "grp/app!3")

			Expect(err).To(MatchError(badRefGitLabOnly))
		})

		It("names GitLab's forms alone for a reference no host reads, with no entry for github.com", func(ctx SpecContext) {
			writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab}\n")

			_, err := subscribe(ctx, "nowhere.test/grp/app#3")

			Expect(err).To(MatchError(badRefGitLabOnly))
		})

		It("names github.com's and GitLab's forms with an entry for each, github.com's switched off", func(ctx SpecContext) {
			writeFile(configPath(), "hosts:\n  github.com: {provider: github, enabled: false}\n"+
				"  gitlab.example.test: {provider: gitlab}\n")

			_, err := subscribe(ctx, "nowhere.test/grp/app#3")

			Expect(err).To(MatchError(badRefGitLab))
		})

		It("keeps today's text with no GitLab host", func(ctx SpecContext) {
			_, err := subscribe(ctx, "grp/app!3")

			Expect(err).To(MatchError(badRef))
		})

		DescribeTable("reads a short form whose first segment is the one GitLab host's name on that host, "+
			"and any other as a path on it",
			func(ctx SpecContext, host string, want daemon.ThreadBody) {
				writeFile(configPath(), "hosts:\n  "+host+": {provider: gitlab}\n")

				body, err := subscribe(ctx, "gitlab.com/grp/app!7")

				Expect(err).NotTo(HaveOccurred())
				Expect(body).To(Equal(want))
			},
			Entry("the host is gitlab.com", "gitlab.com",
				daemon.ThreadBody{Host: "gitlab.com", Repo: "grp/app", Space: gitlab.Space, Number: 7}),
			Entry("the host is another", "gitlab.example.test",
				daemon.ThreadBody{Host: "gitlab.example.test", Repo: "gitlab.com/grp/app", Space: gitlab.Space, Number: 7}),
		)

		DescribeTable("sends an issue's reference as its host, path, the issue space and number, and prints it with #",
			func(ctx SpecContext, file, ref string, want daemon.ThreadBody, printed string) {
				writeFile(configPath(), file)

				body, out, _, err := subscribeSent(ctx, ref)

				Expect(err).NotTo(HaveOccurred())
				Expect(body).To(Equal(want))
				Expect(out).To(Equal(printed))
			},
			Entry("HOST/PATH#N", gitLabOnly, "gitlab.example.test/grp/sub/app#9", issueOn("gitlab.example.test", "grp/sub/app", 9),
				"subscribed gitlab.example.test/grp/sub/app#9 for session s1\n"),
			Entry("the issue's URL", gitLabOnly, "https://gitlab.example.test/grp/sub/app/-/issues/9",
				issueOn("gitlab.example.test", "grp/sub/app", 9), "subscribed gitlab.example.test/grp/sub/app#9 for session s1\n"),
			Entry("HOST/PATH#N with github.com on", gitHubAndGitLab, "gitlab.example.test/grp/sub/app#9",
				issueOn("gitlab.example.test", "grp/sub/app", 9), "subscribed gitlab.example.test/grp/sub/app#9 for session s1\n"),
			Entry("HOST/PATH#N with two GitLab hosts, on the one it names",
				"hosts:\n  gitlab.example.test: {provider: gitlab}\n  gl.example.test: {provider: gitlab}\n",
				"gl.example.test/grp/app#9", issueOn("gl.example.test", "grp/app", 9), "subscribed gl.example.test/grp/app#9 for session s1\n"),
			Entry("PATH#N with github.com on, as github.com's", gitHubAndGitLab, "grp/app#9",
				daemon.ThreadBody{Host: "github.com", Repo: "grp/app", Number: 9}, "subscribed github.com/grp/app#9 for session s1\n"),
		)

		DescribeTable("sends nothing for a PATH#N no host on reads as an issue, naming the forms that work",
			func(ctx SpecContext, file, ref, want string) {
				writeFile(configPath(), file)

				_, _, sent, err := subscribeSent(ctx, ref)

				Expect(err).To(MatchError(want))
				Expect(sent).To(BeZero())
			},
			Entry("a path of three segments, github.com on", gitHubAndGitLab, "grp/sub/app#9", badRefGitLab),
			Entry("a path of three segments, github.com switched off", gitHubOffGitLabOn, "grp/sub/app#9", badRefGitLab),
			Entry("a path of two segments, no entry for github.com", gitLabOnly, "grp/app#9", badRefGitLabOnly),
			Entry("a path of three segments, no entry for github.com", gitLabOnly, "grp/sub/app#9", badRefGitLabOnly),
		)
	})

	Describe("a refusal of a reference read only on a switched-off host", func() {
		// refused runs args against a daemon that answers every request with
		// outcome, and returns what it printed and its error.
		refused := func(ctx context.Context, outcome string, args ...string) (string, error) {
			reg, err := forge.NewRegistry(github.New(), gitlab.New(), toy.New())
			Expect(err).NotTo(HaveOccurred())
			edges.Registry = reg
			startDaemon(func(control.Request) control.Response {
				return control.Response{OK: outcome == daemon.OutcomeOK, Outcome: outcome}
			})
			out := &syncBuffer{}
			err = cli.RunWith(ctx, edges, args, nil, out, &syncBuffer{})
			return out.String(), err
		}

		DescribeTable("names a GitLab issue's forms for a PATH#N when github.com is switched off and a GitLab host is on",
			func(ctx SpecContext, args ...string) {
				writeFile(configPath(), gitHubOffGitLabOn)

				_, err := refused(ctx, daemon.OutcomeWrongHost, args...)

				Expect(err).To(MatchError("daemon refused the request: the thread is on another host (wrong_host); " +
					"for an issue on a GitLab host, use HOST/PATH#N or https://HOST/PATH/-/issues/N"))
			},
			Entry("subscribe", "subscribe", "grp/app#9", "--session", "s1"),
			Entry("watch", "watch", "grp/app#9", "--session", "s1"),
			Entry("mute", "mute", "grp/app#9", "--session", "s1"),
			Entry("assign", "assign", "grp/app#9", "s2"),
		)

		DescribeTable("keeps a wrong_host refusal, hinted or not, a refusal of a thread on another host",
			func(ctx SpecContext, file string, args []string, want string) {
				writeFile(configPath(), file)

				_, err := refused(ctx, daemon.OutcomeWrongHost, args...)

				Expect(err).To(MatchError(cli.ErrRefused))
				Expect(err).To(MatchError(cli.ErrWrongHost))
				Expect(err).To(MatchError(want))
			},
			Entry("hinted by subscribe", gitHubOffGitLabOn, []string{"subscribe", "grp/app#9", "--session", "s1"},
				"daemon refused the request: the thread is on another host (wrong_host); "+
					"for an issue on a GitLab host, use HOST/PATH#N or https://HOST/PATH/-/issues/N"),
			Entry("hinted by assign", gitHubOffGitLabOn, []string{"assign", "grp/app#9", "s2"},
				"daemon refused the request: the thread is on another host (wrong_host); "+
					"for an issue on a GitLab host, use HOST/PATH#N or https://HOST/PATH/-/issues/N"),
			Entry("plain", gitHubAndGitLab, []string{"subscribe", "grp/app#9", "--session", "s1"},
				"daemon refused the request: the thread is on another host (wrong_host)"),
		)

		DescribeTable("adds no hint otherwise",
			func(ctx SpecContext, file, ref, outcome, want string) {
				writeFile(configPath(), file)

				_, err := refused(ctx, outcome, "subscribe", ref, "--session", "s1")

				Expect(err).To(MatchError(want))
			},
			Entry("no GitLab host is on", "hosts:\n  github.com: {provider: github, enabled: false}\n"+
				"  gitlab.example.test: {provider: gitlab, enabled: false}\n  toy.test: {provider: toy}\n",
				"grp/app#9", daemon.OutcomeWrongHost, "daemon refused the request: the thread is on another host (wrong_host)"),
			Entry("the switched-off host is GitLab's", "hosts:\n  github.com: {provider: github}\n"+
				"  gitlab.example.test: {provider: gitlab, enabled: false}\n  gl.example.test: {provider: gitlab}\n",
				"gitlab.example.test/grp/app#9", daemon.OutcomeWrongHost,
				"daemon refused the request: the thread is on another host (wrong_host)"),
			Entry("a switched-off host's HOST/PATH#N, which names its host", "hosts:\n"+
				"  toy.test: {provider: toy, enabled: false}\n  gitlab.example.test: {provider: gitlab}\n",
				"toy.test/grp/app#9", daemon.OutcomeWrongHost,
				"daemon refused the request: the thread is on another host (wrong_host)"),
			Entry("a github.com pull request's URL, which names its host", gitHubOffGitLabOn,
				"https://github.com/grp/app/pull/9", daemon.OutcomeWrongHost,
				"daemon refused the request: the thread is on another host (wrong_host)"),
			Entry("a github.com issue's URL, which names its host", gitHubOffGitLabOn,
				"https://github.com/grp/app/issues/9", daemon.OutcomeWrongHost,
				"daemon refused the request: the thread is on another host (wrong_host)"),
			Entry("a security advisory's OWNER/REPO#GHSA-ID, which no GitLab issue is", gitHubOffGitLabOn,
				"octo/demo#GHSA-2c3m-9v4x-q7rw", daemon.OutcomeWrongHost,
				"daemon refused the request: the thread is on another host (wrong_host)"),
			Entry("the reference reads on a host that is on", gitHubAndGitLab, "grp/app#9", daemon.OutcomeWrongHost,
				"daemon refused the request: the thread is on another host (wrong_host)"),
			Entry("another refusal", gitHubOffGitLabOn, "grp/app#9", daemon.OutcomeNotBound,
				"daemon refused the request: the session is not bound to the thread (not_bound)"),
		)

		It("still sends unsubscribe, which the daemon may answer by removing a stored binding", func(ctx SpecContext) {
			writeFile(configPath(), gitHubOffGitLabOn)

			out, err := refused(ctx, daemon.OutcomeOK, "unsubscribe", "grp/app#9", "--session", "s1")

			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("unsubscribed github.com/grp/app#9 for session s1\n"))
		})
	})

	DescribeTable("a refusal names the forge of the reference's host",
		func(ctx SpecContext, file, ref, outcome, want string) {
			p := toy.New()
			reg, err := forge.NewRegistry(github.New(), gitlab.New(), p)
			Expect(err).NotTo(HaveOccurred())
			edges.Registry = reg
			if file != "" {
				writeFile(configPath(), file)
			}
			startDaemon(func(control.Request) control.Response { return control.Response{Outcome: outcome} })

			err = cli.RunWith(ctx, edges, []string{"subscribe", ref, "--session", "s1"}, nil, &syncBuffer{}, &syncBuffer{})

			Expect(err).To(MatchError("daemon refused the request: " + want))
		},
		Entry("github.com, not found", "", "octo/repo#1", daemon.OutcomeNotFound,
			"GitHub does not show that thread (not_found)"),
		Entry("github.com, unresolved", "", "octo/repo#1", daemon.OutcomeUnresolved,
			"the thread could not be read from GitHub (unresolved)"),
		Entry("a GitLab host, not found", "hosts:\n  gitlab.example.test: {provider: gitlab}\n",
			"gitlab.example.test/grp/app!999", daemon.OutcomeNotFound, "GitLab does not show that thread (not_found)"),
		Entry("a GitLab host, unresolved", "hosts:\n  gitlab.example.test: {provider: gitlab}\n",
			"gitlab.example.test/grp/app!999", daemon.OutcomeUnresolved, "the thread could not be read from GitLab (unresolved)"),
		Entry("a switched-off GitLab host",
			"hosts:\n  github.com: {provider: github}\n  gitlab.example.test: {provider: gitlab, enabled: false}\n",
			"gitlab.example.test/grp/app!999", daemon.OutcomeNotFound, "GitLab does not show that thread (not_found)"),
		Entry("a toy host", "hosts:\n  toy.test: {provider: toy}\n",
			"toy.test/fleet/east!5", daemon.OutcomeUnresolved, "the thread could not be read from Toy (unresolved)"),
	)

	It("names no forge in a refusal of status, which names no thread", func(ctx SpecContext) {
		startDaemon(func(control.Request) control.Response { return control.Response{Outcome: daemon.OutcomeNotFound} })

		err := cli.RunWith(ctx, edges, []string{"status"}, nil, &syncBuffer{}, &syncBuffer{})

		Expect(err).To(MatchError("daemon refused the request: the host does not show that thread (not_found)"))
	})

	Describe("a GitLab host whose ca-file is missing", func() {
		var (
			gh     *fakeGitHub
			socket string
			ca     string
		)

		BeforeEach(func() {
			gh = newFakeGitHub(nil)
			edges.GitHubAPI = gh.URL
			socket = control.SocketPath(runtimeDir())
			ca = filepath.Join(home, "missing-ca.pem")
		})

		It("is unavailable beside a toy host, which the daemon reads", func(ctx SpecContext) {
			p := toy.New()
			toyReader := p.Reader("toy.test")
			toyReader.SetAccount("toy-me", nil)
			reg, err := forge.NewRegistry(github.New(), gitlab.New(), p)
			Expect(err).NotTo(HaveOccurred())
			edges.Registry = reg
			writeFile(configPath(), "hosts:\n  toy.test: {provider: toy}\n"+
				"  gitlab.example.test: {provider: gitlab, ca-file: "+ca+"}\n")
			runCtx, stop := context.WithCancel(ctx)
			logs := &syncBuffer{}
			done := make(chan error, 1)
			go func() {
				done <- cli.RunWith(runCtx, edges, []string{"daemon", "--log-level", "debug"}, nil, &syncBuffer{}, logs)
			}()
			DeferCleanup(func() {
				stop()
				Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
			})
			Eventually(func() error {
				_, err := control.Call(ctx, socket, control.Request{Op: control.OpStatus})
				return err
			}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
			out := &syncBuffer{}

			Expect(cli.RunWith(ctx, edges, []string{"status"}, nil, out, &syncBuffer{})).To(Succeed())

			Expect(logs.String()).To(ContainSubstring(`"msg":"host unavailable; its threads are not read until its account ` +
				`can be read","host":"gitlab.example.test","reason":"ca_file"`))
			Expect(logs.String()).To(ContainSubstring(`"level":"DEBUG","msg":"reading a host's account",`+
				`"host":"gitlab.example.test","error":"reading ca-file `+ca+": open "+ca+
				`: no such file or directory"`), "the debug log names the file")
			Expect(out.String()).To(MatchRegexp(`\nhost gitlab\.example\.test: unavailable since \S+; its threads are not read\n`))
			Expect(toyReader.Calls()).To(Equal([]string{"Account"}))
			Expect(gh.received()).To(BeEmpty())
			Expect(glabCalls(run)).To(BeZero())
		})

		It("fails the start of a daemon that reads it alone", func(ctx SpecContext) {
			writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab, ca-file: "+
				ca+"}\n")
			done := make(chan error, 1)
			go func() {
				done <- cli.RunWith(ctx, edges, []string{"daemon"}, nil, &syncBuffer{}, &syncBuffer{})
			}()

			var err error
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(&err))

			Expect(err).To(MatchError(fs.ErrNotExist))
			Expect(err).To(MatchError("the account of gitlab.example.test could not be read (ca_file); " +
				"--log-level debug shows the cause"))
			Expect(gh.received()).To(BeEmpty())
		})
	})
})
