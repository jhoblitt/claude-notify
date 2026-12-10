package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/cli/clifakes"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
)

const allHooks = `{
  "model": "opus",
  "hooks": {
    "SessionStart": [{"hooks": [{"type": "command", "command": "claude-notify hook session-start"}]}],
    "UserPromptSubmit": [{"matcher": "", "hooks": [
      {"type": "command", "command": "other-tool"},
      {"type": "command", "command": "/home/u/go/bin/claude-notify hook user-prompt-submit"}
    ]}],
    "Stop": [{"hooks": [{"type": "command", "command": "exec claude-notify hook stop 2>/dev/null"}]}]
  }
}`

const listing = `[{"kind": "interactive", "pid": 12, "sessionId": "a", "status": "idle"}, {"kind": "interactive", "pid": 13, "sessionId": "b", "status": "busy"}]`

var _ = Describe("doctor", func() {
	var stdout bytes.Buffer

	BeforeEach(func() { stdout.Reset() })

	writeSettings := func(name, body string) string {
		Expect(os.MkdirAll(filepath.Dir(name), 0o700)).To(Succeed())
		Expect(os.WriteFile(name, []byte(body), 0o600)).To(Succeed())
		return name
	}

	serveStatus := func(sw daemon.SweepStatus) {
		raw, err := json.Marshal(daemon.StatusResult{Sweep: sw, Live: daemon.LiveStatus{Read: true, Interactive: 2}})
		Expect(err).NotTo(HaveOccurred())
		startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: raw}
		})
	}

	It("reports every check ok and succeeds when all is well", func(ctx SpecContext) {
		scopes := "read:org, read:user"
		gh := newFakeGitHub(&scopes)
		reset := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
		serveStatus(daemon.SweepStatus{Outcome: daemon.SweepOK, BudgetRemaining: 4000, BudgetResetAt: reset})
		settings := writeSettings(filepath.Join(home, ".claude", "settings.json"), allHooks)

		run := fakeRunner(listing)

		err := cli.RunWith(ctx, cli.TestEdges{Run: run, GitHubAPI: gh.URL},
			[]string{"doctor"}, nil, &stdout, &bytes.Buffer{})

		Expect(err).NotTo(HaveOccurred())
		Expect(stdout.String()).To(Equal(`ok   config: loaded
ok   token: reads as octo-cat
ok   token scopes: read-only
ok   control socket: the daemon answered
ok   budget: 4000 remaining, resets 2026-12-09T11:00:00Z
ok   hooks: all three present in ` + settings + `
ok   live listing: parsed, 2 live sessions
ok   daemon's live listing: the daemon sees 2 interactive sessions
`))
		Expect(gh.received()).To(Equal([]string{"GET /user"}), "doctor only reads")
		gets := 0
		for i := range run.OutputCallCount() {
			if _, name, _ := run.OutputArgsForCall(i); name == "gh" {
				gets++
			}
		}
		Expect(gets).To(Equal(1), "the token is got once")
	})

	It("fails, naming each failed check, and warns about a token that can write", func(ctx SpecContext) {
		scopes := "repo, workflow, read:org"
		gh := newFakeGitHub(&scopes)
		settings := writeSettings(filepath.Join(home, "claude-config", "settings.json"),
			`{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "claude-notify hook session-start"}]}],
			  "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "claude-notify hook stop"}]}]}}`)
		GinkgoT().Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(settings))
		before, err := os.ReadFile(settings)
		Expect(err).NotTo(HaveOccurred())

		err = cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(`{"not": "a listing"}`), GitHubAPI: gh.URL},
			[]string{"doctor"}, nil, &stdout, &bytes.Buffer{})

		Expect(err).To(MatchError(ContainSubstring("some checks failed")))
		out := stdout.String()
		Expect(out).To(ContainSubstring("warn token scopes: can write (repo, workflow); claude-notify only reads"))
		Expect(out).To(MatchRegexp(`(?m)^fail control socket: claude-notify daemon unreachable`))
		Expect(out).To(ContainSubstring("warn budget: not available: the daemon was not reached\n"))
		Expect(out).To(ContainSubstring("fail hooks: missing from " + settings + ": UserPromptSubmit, Stop\n"))
		Expect(out).To(MatchRegexp(`(?m)^fail live listing: `))
		after, err := os.ReadFile(settings)
		Expect(err).NotTo(HaveOccurred())
		Expect(after).To(Equal(before), "doctor never edits the settings file")
	})

	It("reports scopes as not available for a token GitHub reports none for, and a budget not read yet", func(ctx SpecContext) {
		gh := newFakeGitHub(nil)
		serveStatus(daemon.SweepStatus{Outcome: daemon.SweepOK})
		settings := writeSettings(filepath.Join(home, "elsewhere.json"), allHooks)

		err := cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL},
			[]string{"doctor", "--settings", settings}, nil, &stdout, &bytes.Buffer{})

		Expect(err).NotTo(HaveOccurred(), "warnings do not fail doctor")
		Expect(stdout.String()).To(ContainSubstring("warn token scopes: not available: GitHub reported no scopes"))
		Expect(stdout.String()).To(ContainSubstring("warn budget: not read yet"))
		Expect(stdout.String()).To(ContainSubstring("ok   hooks: all three present in " + settings))
	})

	DescribeTable("fails the token checks when GitHub does not name the account, without repeating its text",
		func(ctx SpecContext, prepare func(*fakeGitHub), want string) {
			gh := newFakeGitHub(nil)
			prepare(gh)

			err := cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL},
				[]string{"doctor"}, nil, &stdout, &bytes.Buffer{})

			Expect(err).To(HaveOccurred())
			Expect(stdout.String()).To(ContainSubstring("fail token: found, but reading the GitHub account: " + want + "\n"))
			Expect(stdout.String()).To(ContainSubstring("fail token scopes: no account read\n"))
			Expect(stdout.String()).NotTo(ContainSubstring("IGNORE"))
		},
		Entry("a refused token", func(gh *fakeGitHub) { gh.fail(http.StatusUnauthorized) },
			"requesting /user: status 401 Unauthorized"),
		Entry("a response with no login", func(gh *fakeGitHub) { gh.setLogin("") }, "malformed response: not a GitHub login"),
		Entry("a login that is not a GitHub login", func(gh *fakeGitHub) { gh.setLogin("octo\x1bcat") },
			"malformed response: not a GitHub login"),
	)

	DescribeTable("compares the daemon's live listing with its own",
		func(ctx SpecContext, live daemon.LiveStatus, wantErr bool, want string) {
			gh := newFakeGitHub(nil)
			raw, err := json.Marshal(daemon.StatusResult{Sweep: daemon.SweepStatus{Outcome: daemon.SweepOK}, Live: live})
			Expect(err).NotTo(HaveOccurred())
			startDaemon(func(control.Request) control.Response {
				return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: raw}
			})
			writeSettings(filepath.Join(home, ".claude", "settings.json"), allHooks)

			err = cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL},
				[]string{"doctor"}, nil, &stdout, &bytes.Buffer{})

			if wantErr {
				Expect(err).To(MatchError(ContainSubstring("some checks failed")))
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(stdout.String()).To(ContainSubstring(want + "\n"))
		},
		Entry("a daemon that sees no sessions while doctor sees some fails, naming the environment",
			daemon.LiveStatus{Read: true}, true,
			"fail daemon's live listing: the daemon sees no live sessions while this shell sees 2; "+
				"run the daemon with the CLAUDE_CONFIG_DIR your sessions use and with claude on its PATH"),
		Entry("a daemon that cannot read its listing fails the same way",
			daemon.LiveStatus{}, true,
			"fail daemon's live listing: the daemon could not read its live listing while this shell sees 2; "+
				"run the daemon with the CLAUDE_CONFIG_DIR your sessions use and with claude on its PATH"),
		Entry("a registered, bound session missing from the daemon's listing warns",
			daemon.LiveStatus{Read: true, Interactive: 1, Missing: []string{"sess-\x1b9"}}, false,
			"warn daemon's live listing: 1 registered sessions with bindings are not in it, "+
				"so no socket digest reaches them: sess-9"),
	)

	It("fails the token checks when there is no token", func(ctx SpecContext) {
		gh := newFakeGitHub(nil)
		serveStatus(daemon.SweepStatus{Outcome: daemon.SweepOK})
		writeSettings(filepath.Join(home, ".claude", "settings.json"), allHooks)
		run := &clifakes.FakeCommandRunner{}
		run.OutputReturns(nil, errors.New("gh: not logged in"))

		err := cli.RunWith(ctx, cli.TestEdges{Run: run, GitHubAPI: gh.URL}, []string{"doctor"}, nil, &stdout, &bytes.Buffer{})

		Expect(err).To(HaveOccurred())
		Expect(stdout.String()).To(MatchRegexp(`(?m)^fail token: `))
		Expect(stdout.String()).To(ContainSubstring("fail token scopes: no token to check\n"))
		Expect(gh.received()).To(BeEmpty())
	})
})
