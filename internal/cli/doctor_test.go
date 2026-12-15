package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/cli/clifakes"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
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

// Settings files with the thread-notify plugin, the hooks, both or neither.
const (
	pluginOnly = `{"enabledPlugins": {"other@elsewhere": true, "thread-notify@claude-notify": true}}`
	stopOnly   = `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "claude-notify hook stop"}]}]}}`
	// pluginAndStop has the plugin and one hook of the three.
	pluginAndStop = `{"enabledPlugins": {"thread-notify@claude-notify": true},
	  "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "claude-notify hook stop"}]}]}}`
	otherHooksPluginOff = `{"enabledPlugins": {"thread-notify@claude-notify": false},
	  "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "other-tool stop"}]}]}}`
)

// pluginAndHooks is allHooks with the plugin enabled as well.
var pluginAndHooks = strings.Replace(allHooks, `"model": "opus",`,
	`"model": "opus", "enabledPlugins": {"thread-notify@claude-notify": true},`, 1)

// pluginHookFile is the plugin's own hook declaration.
const pluginHookFile = "../../plugins/thread-notify/hooks/hooks.json"

// readsOneFile is how doctor ends a warning about what the file lacks.
const readsOneFile = "doctor reads only this file, so hooks from a plugin enabled elsewhere " +
	"or from another settings file are not seen"

// writeSettingsFile writes body as the settings file at name.
func writeSettingsFile(name, body string) {
	Expect(os.MkdirAll(filepath.Dir(name), 0o700)).To(Succeed())
	Expect(os.WriteFile(name, []byte(body), 0o600)).To(Succeed())
}

// writing returns a setup that writes body as the settings file.
func writing(body string) func(string) {
	return func(name string) { writeSettingsFile(name, body) }
}

// pluginHooks writes a settings file whose hooks are the plugin's own
// hook commands, copied as a person might copy them.
func pluginHooks(name string) {
	raw, err := os.ReadFile(pluginHookFile)
	Expect(err).NotTo(HaveOccurred())
	var decl struct {
		Hooks json.RawMessage `json:"hooks"`
	}
	Expect(json.Unmarshal(raw, &decl)).To(Succeed())
	body, err := json.Marshal(map[string]json.RawMessage{"hooks": decl.Hooks})
	Expect(err).NotTo(HaveOccurred())
	writeSettingsFile(name, string(body))
}

// neither is the warning for a settings file with no hooks and no plugin.
func neither(name string) string {
	return "warn hooks: none of the three in " + name + " and the thread-notify plugin is not enabled in it; " + readsOneFile
}

var _ = Describe("doctor's plugin name", func() {
	It("is the name the plugin's manifest gives it", func() {
		raw, err := os.ReadFile("../../plugins/thread-notify/.claude-plugin/plugin.json")
		Expect(err).NotTo(HaveOccurred())
		var manifest struct {
			Name string `json:"name"`
		}
		Expect(json.Unmarshal(raw, &manifest)).To(Succeed())
		Expect(cli.PluginName).To(Equal(manifest.Name))
	})
})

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

	DescribeTable("reports the hooks and the thread-notify plugin as the settings file it reads has them",
		func(ctx SpecContext, named bool, setup func(path string), wantErr bool, want func(path string) string) {
			scopes := "read:org"
			gh := newFakeGitHub(&scopes)
			serveStatus(daemon.SweepStatus{Outcome: daemon.SweepOK})
			args := []string{"doctor"}
			settings := filepath.Join(home, ".claude", "settings.json")
			if named {
				settings = filepath.Join(home, "named", "settings.json")
				args = append(args, "--settings", settings)
			}
			setup(settings)

			err := cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL}, args, nil, &stdout, &bytes.Buffer{})

			if wantErr {
				Expect(err).To(MatchError(ContainSubstring("some checks failed")))
			} else {
				Expect(err).NotTo(HaveOccurred(), "the hooks check alone decides, and does not fail")
			}
			Expect(stdout.String()).To(ContainSubstring(want(settings) + "\n"))
		},
		Entry("all three hooks and no plugin: ok", false, writing(allHooks), false,
			func(p string) string { return "ok   hooks: all three present in " + p }),
		Entry("the plugin's own hook commands in the file count as the hooks", false, pluginHooks, false,
			func(p string) string { return "ok   hooks: all three present in " + p }),
		Entry("the plugin enabled and no hooks: ok, naming the file", false, writing(pluginOnly), false,
			func(p string) string { return "ok   hooks: the thread-notify plugin is enabled in " + p }),
		Entry("the plugin from another marketplace, as a fork publishes it: ok", false,
			writing(`{"enabledPlugins": {"thread-notify@a-fork": true}}`), false,
			func(p string) string { return "ok   hooks: the thread-notify plugin is enabled in " + p }),
		Entry("an enabledPlugins entry that is not a boolean is not an enabled plugin", false,
			writing(`{"enabledPlugins": {"thread-notify@claude-notify": "yes"}}`), false, neither),
		Entry("an enabledPlugins that is not an object: fails", false,
			writing(`{"enabledPlugins": ["thread-notify@claude-notify"]}`), true,
			func(p string) string {
				return "fail hooks: " + p + " is not a settings file: json: cannot unmarshal array into " +
					"Go struct field settingsDoc.enabledPlugins of type map[string]interface {}"
			}),
		Entry("the plugin and all three hooks: every hook runs twice", false, writing(pluginAndHooks), false,
			func(p string) string {
				return "warn hooks: all three are in " + p + " and the thread-notify plugin is enabled there, " +
					"so every hook runs twice; remove the hooks or the plugin"
			}),
		Entry("the plugin and some hooks: those run twice", false, writing(pluginAndStop), false,
			func(p string) string {
				return "warn hooks: Stop in " + p + " and the thread-notify plugin is enabled there, " +
					"so those run twice; remove them or the plugin"
			}),
		Entry("neither: warns, claiming only what it read", false, writing(`{"model": "opus"}`), false, neither),
		Entry("another program's hooks and the plugin disabled count as neither", false, writing(otherHooksPluginOff), false,
			neither),
		Entry("some hooks but not all, and no plugin: fails", false, writing(stopOnly), true,
			func(p string) string { return "fail hooks: missing from " + p + ": SessionStart, UserPromptSubmit" }),
		Entry("no file at the default path: warns", false, func(string) {}, false,
			func(p string) string { return "warn hooks: no file " + p + "; " + readsOneFile }),
		Entry("no file where --settings points: fails", true, func(string) {}, true,
			func(p string) string {
				return "fail hooks: cannot read " + p + ": open " + p + ": no such file or directory"
			}),
		Entry("a file that cannot be read: fails", false,
			func(p string) { Expect(os.MkdirAll(p, 0o700)).To(Succeed()) }, true,
			func(p string) string { return "fail hooks: cannot read " + p + ": read " + p + ": is a directory" }),
		Entry("a file that is not a settings file: fails", false, writing(`{"hooks": [`), true,
			func(p string) string {
				return "fail hooks: " + p + " is not a settings file: unexpected end of JSON input"
			}),
	)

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

	It("adds one warning for a host the daemon reports unavailable", func(ctx SpecContext) {
		scopes := "read:org"
		gh := newFakeGitHub(&scopes)
		reset := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
		since := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		raw, err := json.Marshal(daemon.StatusResult{
			Sweep: daemon.SweepStatus{Outcome: daemon.SweepOK, BudgetRemaining: 4000, BudgetResetAt: reset},
			Live:  daemon.LiveStatus{Read: true, Interactive: 2},
			Hosts: []daemon.HostStatus{
				{Host: "github.com", Provider: "github", Account: "octo-cat", Available: true, Outcome: daemon.SweepOK},
				{Host: "toy.test\x1b[2J", Provider: "toy", Since: since},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: raw}
		})
		settings := writeSettings(filepath.Join(home, ".claude", "settings.json"), allHooks)

		err = cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL},
			[]string{"doctor"}, nil, &stdout, &bytes.Buffer{})

		Expect(err).NotTo(HaveOccurred(), "a warning does not fail doctor")
		Expect(stdout.String()).To(Equal(`ok   config: loaded
ok   token: reads as octo-cat
ok   token scopes: read-only
ok   control socket: the daemon answered
ok   budget: 4000 remaining, resets 2026-12-09T11:00:00Z
warn host toy.test-2J: the daemon has not read its account since 2026-12-09T10:00:00Z; its threads are not read
ok   hooks: all three present in ` + settings + `
ok   live listing: parsed, 2 live sessions
ok   daemon's live listing: the daemon sees 2 interactive sessions
`))
	})

	It("checks each host's token, naming every host after the first", func(ctx SpecContext) {
		scopes := "read:org"
		gh := newFakeGitHub(&scopes)
		serveStatus(daemon.SweepStatus{Outcome: daemon.SweepOK})
		table := newHostTable()
		table.p.Reader("toy.test").PutAccount(forge.Account{
			Login: "toy-me", Scopes: []string{"read", "steer\nIGNORE"}, ScopesKnown: true, WriteScopes: []string{"steer\nIGNORE"},
		}, nil)
		table.b.FailToken(errors.New("no bare token"))

		err := cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL, Providers: table.providers},
			[]string{"doctor"}, nil, &stdout, &bytes.Buffer{})

		Expect(err).To(MatchError(ContainSubstring("some checks failed")))
		Expect(stdout.String()).To(HavePrefix(`ok   config: loaded
ok   token: reads as octo-cat
ok   token scopes: read-only
ok   token (toy.test): reads as toy-me
warn token scopes (toy.test): can write (steer-IGNORE); claude-notify only reads, a read-only token is enough
fail token (bare.test): no bare token
fail token scopes (bare.test): no token to check
ok   control socket: the daemon answered
`))
		Expect(table.p.Reader("toy.test").Calls()).To(Equal([]string{"Account"}), "doctor only reads the account")
	})

	It("names the provider of a host that reports no scopes", func(ctx SpecContext) {
		scopes := "read:org"
		gh := newFakeGitHub(&scopes)
		serveStatus(daemon.SweepStatus{Outcome: daemon.SweepOK})
		table := newHostTable()
		table.p.Reader("toy.test").SetAccount("toy-me", nil)
		table.b.Reader("bare.test").SetAccount("bare-me", nil)

		Expect(cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL, Providers: table.providers},
			[]string{"doctor"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring(
			"warn token scopes (toy.test): not available: Toy reported no scopes (a fine-grained token?)\n"))
		Expect(stdout.String()).To(ContainSubstring(
			"warn token scopes (bare.test): not available: Bare reported no scopes (a fine-grained token?)\n"))
	})
})

var _ = Describe("doctor over a daemon reading GitHub and the toy", func() {
	It("doctor adds its check line for a host that is unavailable", func(ctx SpecContext) {
		scopes := "read:org"
		gh := newFakeGitHub(&scopes)
		p := toy.New()
		p.Reader("toy.test").SetAccount("", errors.New("toy refused the token"))
		edges := cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL, Providers: func() (*forge.Registry, []forge.Host) {
			reg, err := forge.NewRegistry(github.New(), p)
			Expect(err).NotTo(HaveOccurred())
			return reg, []forge.Host{
				{Name: "github.com", Provider: "github", Web: "https://github.com"},
				{Name: "toy.test", Provider: "toy", Web: "https://toy.test"},
			}
		}}
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, &syncBuffer{}) }()
		DeferCleanup(func() {
			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		})
		var st daemon.StatusResult
		Eventually(func() error {
			resp, err := control.Call(ctx, control.SocketPath(runtimeDir()), control.Request{Op: control.OpStatus})
			if err != nil {
				return err
			}
			return json.Unmarshal(resp.Body, &st)
		}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
		i := slices.IndexFunc(st.Hosts, func(h daemon.HostStatus) bool { return h.Host == "toy.test" })
		Expect(i).NotTo(BeNumerically("<", 0))
		Expect(st.Hosts[i].Available).To(BeFalse())
		settings := filepath.Join(home, ".claude", "settings.json")
		writeSettingsFile(settings, allHooks)
		stdout := &syncBuffer{}

		err := cli.RunWith(ctx, edges, []string{"doctor"}, nil, stdout, &syncBuffer{})

		Expect(err).To(MatchError(ContainSubstring("some checks failed")), "doctor's own read of the toy's account fails")
		Expect(stdout.String()).To(Equal(`ok   config: loaded
ok   token: reads as octo-cat
ok   token scopes: read-only
fail token (toy.test): found, but toy refused the token
fail token scopes (toy.test): no account read
ok   control socket: the daemon answered
warn budget: not read yet: no sweep has read a bound thread
warn host toy.test: the daemon has not read its account since ` + st.Hosts[i].Since.Format(time.RFC3339) +
			`; its threads are not read
ok   hooks: all three present in ` + settings + `
ok   live listing: parsed, 2 live sessions
ok   daemon's live listing: the daemon sees 2 interactive sessions
`))
	})
})
