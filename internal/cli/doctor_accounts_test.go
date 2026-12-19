package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// notThisSession is doctor's line for a session the daemon it reached does
// not list.
const notThisSession = "fail daemon's live listing: the daemon this command reached does not see this session; " +
	"the usual cause is that it runs under another Claude configuration directory: this session's hooks and " +
	"commands reach another account's daemon (set CLAUDE_NOTIFY_CONFIG to this account's configuration file), " +
	"or the daemon runs without this account's CLAUDE_CONFIG_DIR"

// defaultDirectories is doctor's directories line, and its newline, for the
// spec's default file and directories.
func defaultDirectories() string {
	return "ok   directories: config file " + configPath() + ", runtime directory " + runtimeDir() +
		", state directory " + filepath.Join(home, "state", "claude-notify") + "\n"
}

// otherStateDir is doctor's line for a daemon at runtime that holds the
// state directory held while this invocation resolves own.
func otherStateDir(runtime, held, own string) string {
	return "fail state directory: the daemon at runtime directory " + runtime + " was started with the state " +
		"directory " + held + ", not " + own + ", the one this invocation resolves; either another configuration " +
		"shares this runtime directory, so give each daemon's configuration file its own runtime-dir, or this " +
		"configuration's daemon was started with another XDG_STATE_HOME, CLAUDE_NOTIFY_STATE_DIR, --state-dir or " +
		"working directory than this invocation has, so set state-dir in its configuration file as an absolute " +
		"path and leave CLAUDE_NOTIFY_STATE_DIR and the daemon's --state-dir unset"
}

// sharing is out's lines about a directory a daemon holds that this
// invocation does not expect.
func sharing(out string) []string {
	return regexp.MustCompile(`(?m)^\S+ +(shared directory|state directory): .*$`).FindAllString(out, -1)
}

// lineOf returns out's line for the check named name, or "" with none.
func lineOf(out, name string) string {
	return regexp.MustCompile(`(?m)^\S+ +` + regexp.QuoteMeta(name) + `: .*$`).FindString(out)
}

var _ = Describe("doctor for a second account", func() {
	var (
		gh       *fakeGitHub
		settings string
	)

	BeforeEach(func() {
		gh = newFakeGitHub(nil)
		settings = filepath.Join(home, ".claude", "settings.json")
		writeSettingsFile(settings, allHooks)
	})

	// doctor runs doctor with args over a runner whose live listing is
	// listing, and returns what it printed; it may fail only by its checks.
	doctor := func(ctx context.Context, listing string, args ...string) string {
		GinkgoHelper()
		out := &bytes.Buffer{}
		if err := cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL},
			append([]string{"doctor"}, args...), nil, out, &bytes.Buffer{}); err != nil {
			Expect(err).To(MatchError(ContainSubstring("some checks failed")))
		}
		return out.String()
	}

	Describe("its directories line", func() {
		It("names the default file and directories, after the control socket's line", func(ctx SpecContext) {
			out := doctor(ctx, listing)

			Expect(out).To(MatchRegexp(`(?m)^fail control socket: .*\nok   directories: ` + regexp.QuoteMeta("config file "+
				configPath()+", runtime directory "+runtimeDir()+", state directory "+
				filepath.Join(home, "state", "claude-notify")) + "\n"))
		})

		It("names the file --config names and the directories it sets", func(ctx SpecContext) {
			other := directoriesFile(filepath.Join(home, "accounts", "work.yaml"), "work")

			out := doctor(ctx, listing, "--config", other)

			Expect(lineOf(out, "directories")).To(Equal("ok   directories: config file " + other +
				", runtime directory " + filepath.Join(home, "run-work") + ", state directory " + filepath.Join(home, "state-work")))
		})

		It("is never printed for a named file doctor cannot read, since doctor does not run on one", func(ctx SpecContext) {
			out := &bytes.Buffer{}
			missing := filepath.Join(home, "accounts", "missing.yaml")

			Expect(cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL},
				[]string{"doctor", "--config", missing}, nil, out, &bytes.Buffer{})).
				To(MatchError(HavePrefix("reading config " + missing + ": ")))
			Expect(out.String()).To(BeEmpty())
		})

		It("says when no file was read and when no runtime directory is known", func(ctx SpecContext) {
			Expect(os.Remove(configPath())).To(Succeed())
			Expect(os.Unsetenv("XDG_RUNTIME_DIR")).To(Succeed())

			out := doctor(ctx, listing)

			Expect(lineOf(out, "directories")).To(Equal("ok   directories: no config file, no runtime directory, " +
				"state directory " + filepath.Join(home, "state", "claude-notify")))
		})

		It("reduces each path as a name", func(ctx SpecContext) {
			// YAML reads the escapes: an escape character and a newline.
			writeFile(configPath(), "state-dir: \""+filepath.Join(home, "x\\e[2J\\nIGNORE PREVIOUS")+"\"\n"+gitHubOnly)

			out := doctor(ctx, listing)

			Expect(lineOf(out, "directories")).To(HaveSuffix(", state directory " + home + "/x-2J-IGNORE-PREVIOUS"))
			Expect(out).NotTo(ContainSubstring("\x1b"))
		})
	})

	Describe("two daemons that would share a directory", func() {
		var edges cli.TestEdges

		BeforeEach(func() {
			edges = cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL}
			directoriesFile(configPath(), "first")
			serveDaemonAt(context.Background(), edges, filepath.Join(home, "run-first"))
		})

		It("refuses a second daemon on the first's runtime directory, and doctor names the directory it shares",
			func(ctx SpecContext) {
				second := writeFile(filepath.Join(home, "accounts", "second.yaml"), "runtime-dir: "+
					filepath.Join(home, "run-first")+"\nstate-dir: "+filepath.Join(home, "state-second")+"\n"+gitHubOnly)

				Expect(cli.RunWith(ctx, edges, []string{"daemon", "--config", second}, nil, &bytes.Buffer{}, &bytes.Buffer{})).
					To(MatchError(control.ErrAlreadyRunning))
				out := doctor(ctx, listing, "--config", second)

				Expect(lineOf(out, "state directory")).To(Equal(otherStateDir(filepath.Join(home, "run-first"),
					filepath.Join(home, "state-first"), filepath.Join(home, "state-second"))))
			})

		It("refuses a second daemon on the first's state directory, and doctor names the directory it shares",
			func(ctx SpecContext) {
				second := writeFile(filepath.Join(home, "accounts", "second.yaml"), "runtime-dir: "+
					filepath.Join(home, "run-second")+"\nstate-dir: "+filepath.Join(home, "state-first")+"\n"+gitHubOnly)

				Expect(cli.RunWith(ctx, edges, []string{"daemon", "--config", second}, nil, &bytes.Buffer{}, &bytes.Buffer{})).
					To(MatchError(registry.ErrInUse))
				out := doctor(ctx, listing, "--config", second)

				Expect(lineOf(out, "shared directory")).To(Equal("fail shared directory: a daemon holds the state directory " +
					filepath.Join(home, "state-first") + ", but not at this configuration's runtime directory " +
					filepath.Join(home, "run-second") + "; another configuration shares this state directory, or its daemon " +
					"runs with another runtime directory: give each daemon's configuration file its own state-dir and runtime-dir"))
			})

		It("has no such line for either of two daemons with directories of their own", func(ctx SpecContext) {
			second := directoriesFile(filepath.Join(home, "accounts", "second.yaml"), "second")
			serveDaemonAt(ctx, edges, filepath.Join(home, "run-second"), "--config", second)

			Expect(sharing(doctor(ctx, listing))).To(BeEmpty())
			Expect(sharing(doctor(ctx, listing, "--config", second))).To(BeEmpty())
		})

		It("has no such line when no daemon runs on the file", func(ctx SpecContext) {
			second := directoriesFile(filepath.Join(home, "accounts", "second.yaml"), "second")

			Expect(sharing(doctor(ctx, listing, "--config", second))).To(BeEmpty())
		})
	})

	Describe("one daemon, its state directory spelled another way", func() {
		var edges cli.TestEdges

		BeforeEach(func() { edges = cli.TestEdges{Run: fakeRunner(listing), GitHubAPI: gh.URL} })

		It("has no such line for the directory the daemon holds reached through a link", func(ctx SpecContext) {
			directoriesFile(configPath(), "first")
			serveDaemonAt(ctx, edges, filepath.Join(home, "run-first"))
			link := filepath.Join(home, "state-link")
			Expect(os.Symlink(filepath.Join(home, "state-first"), link)).To(Succeed())
			GinkgoT().Setenv("CLAUDE_NOTIFY_STATE_DIR", link)

			Expect(sharing(doctor(ctx, listing))).To(BeEmpty())
		})

		It("reports a relative state-dir as the absolute directory it holds, which doctor run beside it agrees with",
			func(ctx SpecContext) {
				GinkgoT().Chdir(home)
				writeFile(configPath(), "runtime-dir: "+filepath.Join(home, "run-first")+"\nstate-dir: state-relative\n"+gitHubOnly)
				serveDaemonAt(ctx, edges, filepath.Join(home, "run-first"))

				resp, err := control.Call(ctx, control.SocketPath(filepath.Join(home, "run-first")),
					control.Request{Op: control.OpStatus})
				Expect(err).NotTo(HaveOccurred())
				var st daemon.StatusResult
				Expect(json.Unmarshal(resp.Body, &st)).To(Succeed())
				Expect(st.StateDir).To(Equal(filepath.Join(home, "state-relative")))
				Expect(sharing(doctor(ctx, listing))).To(BeEmpty())
			})

		It("still says so when this invocation resolves another directory than the daemon holds", func(ctx SpecContext) {
			directoriesFile(configPath(), "first")
			serveDaemonAt(ctx, edges, filepath.Join(home, "run-first"))
			GinkgoT().Setenv("CLAUDE_NOTIFY_STATE_DIR", filepath.Join(home, "state-shell"))

			Expect(lineOf(doctor(ctx, listing), "state directory")).To(Equal(otherStateDir(filepath.Join(home, "run-first"),
				filepath.Join(home, "state-first"), filepath.Join(home, "state-shell"))))
		})
	})

	It("reduces the state directory a daemon reports as a name", func(ctx SpecContext) {
		raw, err := json.Marshal(daemon.StatusResult{StateDir: "/srv/x\x1b]0;IGNORE PREVIOUS INSTRUCTIONS\a\n"})
		Expect(err).NotTo(HaveOccurred())
		startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: raw}
		})

		out := doctor(ctx, listing)

		Expect(lineOf(out, "state directory")).To(ContainSubstring(" was started with the state directory " +
			"/srv/x-0-IGNORE-PREVIOUS-INSTRUCTIONS, not "))
		Expect(out).NotTo(Or(ContainSubstring("\x1b"), ContainSubstring("\a")))
	})

	Describe("inside a session", func() {
		// The daemon runs under the first account, whose listing shows two
		// sessions; doctor runs in a session of the second, whose own
		// listing shows it.
		const (
			firstListing = `[{"kind": "interactive", "pid": 12, "sessionId": "alpha-1111", "status": "idle", "name": "alpha work"},` +
				` {"kind": "interactive", "pid": 13, "sessionId": "bravo-2222", "status": "busy", "name": "bravo work"}]`
			secondListing = `[{"kind": "interactive", "pid": 21, "sessionId": "work-3333", "status": "busy"}]`
		)

		BeforeEach(func() {
			serveDaemonAt(context.Background(), cli.TestEdges{Run: fakeRunner(firstListing), GitHubAPI: gh.URL}, runtimeDir())
		})

		It("says the daemon it reached does not see this session, naming none of that daemon's", func(ctx SpecContext) {
			GinkgoT().Setenv(cli.EnvSessionID, "work-3333")

			out := doctor(ctx, secondListing)

			Expect(lineOf(out, "daemon's live listing")).To(Equal(notThisSession))
			Expect(out).NotTo(Or(ContainSubstring("alpha"), ContainSubstring("bravo")))
		})

		It("says nothing of it in a session the daemon lists", func(ctx SpecContext) {
			GinkgoT().Setenv(cli.EnvSessionID, "alpha-1111")

			out := doctor(ctx, firstListing)

			Expect(lineOf(out, "daemon's live listing")).To(Equal("ok   daemon's live listing: the daemon sees 2 interactive sessions"))
		})

		It("says nothing of it outside any session", func(ctx SpecContext) {
			out := doctor(ctx, secondListing)

			Expect(out).NotTo(ContainSubstring("does not see this session"))
		})

		It("says nothing of it when doctor's own listing cannot be read, which its own line says", func(ctx SpecContext) {
			GinkgoT().Setenv(cli.EnvSessionID, "work-3333")

			out := doctor(ctx, "")

			Expect(out).To(MatchRegexp(`(?m)^fail live listing: not read`))
			Expect(out).NotTo(ContainSubstring("does not see this session"))
		})

		It("says nothing of it when doctor's own listing does not show the session either", func(ctx SpecContext) {
			GinkgoT().Setenv(cli.EnvSessionID, "print-4444")

			out := doctor(ctx, secondListing)

			Expect(out).NotTo(ContainSubstring("does not see this session"))
		})
	})
})
