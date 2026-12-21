package cli_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/control/controlfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// How a spec names the configuration file a command reads.
const (
	byFlag     = "--config"
	byVariable = "CLAUDE_NOTIFY_CONFIG"
	byBoth     = "--config, with CLAUDE_NOTIFY_CONFIG naming a third file"
)

// reachingCommand is a command or hook, its arguments without --config, its
// standard input, and the request it sends a daemon.
type reachingCommand struct {
	args  []string
	stdin string
	op    string
}

// reachingCommands is every command and hook that reaches a daemon, but the
// daemon itself.
var reachingCommands = map[string]reachingCommand{
	"status":      {args: []string{"status"}, op: control.OpStatus},
	"subscribe":   {args: []string{"subscribe", "octo/repo#1", "--session", "s1"}, op: control.OpBind},
	"watch":       {args: []string{"watch", "octo/repo#1", "--session", "s1"}, op: control.OpWatch},
	"unsubscribe": {args: []string{"unsubscribe", "octo/repo#1", "--session", "s1"}, op: control.OpUnbind},
	"mute":        {args: []string{"mute", "octo/repo#1", "--session", "s1"}, op: control.OpMute},
	"unmute":      {args: []string{"unmute", "octo/repo#1", "--session", "s1"}, op: control.OpUnmute},
	"assign":      {args: []string{"assign", "octo/repo#1", "s2"}, op: control.OpAssign},
	"assign --from": {
		args: []string{"assign", "octo/repo#1", "s2", "--from", "s1"}, op: control.OpAssignFrom,
	},
	"monitor": {args: []string{"monitor", "--replay", "0"}, op: control.OpMonitor},
	"doctor":  {args: []string{"doctor"}, op: control.OpStatus},
	"the session-start hook": {
		args: []string{"hook", deliver.EventSessionStart}, stdin: `{"session_id":"s1"}`, op: control.OpHook,
	},
	"the user-prompt-submit hook": {
		args: []string{"hook", deliver.EventPrompt}, stdin: `{"session_id":"s1","prompt":"go on"}`, op: control.OpHook,
	},
	"the stop hook": {args: []string{"hook", deliver.EventStop}, stdin: `{"session_id":"s1"}`, op: control.OpHook},
	"the post-tool-use hook": {
		args:  []string{"hook", "post-tool-use"},
		stdin: `{"session_id":"s1","tool_response":{"stdout":"https://github.com/octo/repo/pull/7"}}`,
		op:    control.OpNominate,
	},
}

// reachingEntries is a table entry for every command in reachingCommands
// and every way of naming the file.
func reachingEntries() []TableEntry {
	var out []TableEntry
	for _, name := range slices.Sorted(maps.Keys(reachingCommands)) {
		c := reachingCommands[name]
		for _, way := range []string{byFlag, byVariable, byBoth} {
			out = append(out, Entry(name+", named by "+way, c, way))
		}
	}
	return out
}

// opening is a fake handler that also takes the requests that stream,
// answering each as it answers any other, with nothing to follow.
type opening struct{ *controlfakes.FakeHandler }

func (o opening) Open(ctx context.Context, r control.Request) (control.Response, control.Feed) {
	return o.Handle(ctx, r), nil
}

// opsServer answers every request on the socket under dir, a monitor's
// included, with an empty success until the spec ends, and returns the
// handler that records them.
func opsServer(dir string) *controlfakes.FakeHandler {
	GinkgoHelper()
	l, err := control.Listen(context.Background(), control.SocketPath(dir))
	Expect(err).NotTo(HaveOccurred())
	h := &controlfakes.FakeHandler{}
	h.HandleReturns(control.Response{OK: true, Body: json.RawMessage("{}")})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx, opening{h}) }()
	DeferCleanup(func() {
		cancel()
		Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
	})
	return h
}

// opsOf is every op h was asked, in order.
func opsOf(h *controlfakes.FakeHandler) []string {
	out := make([]string, h.HandleCallCount())
	for i := range out {
		_, r := h.HandleArgsForCall(i)
		out[i] = r.Op
	}
	return out
}

// directoriesFile writes a configuration file at name whose runtime and state
// directories are run-NAME and state-NAME under the spec's home, reading
// github.com.
func directoriesFile(name, label string) string {
	return writeFile(name, "runtime-dir: "+filepath.Join(home, "run-"+label)+"\nstate-dir: "+
		filepath.Join(home, "state-"+label)+"\n"+gitHubOnly)
}

var _ = Describe("which daemon a command reaches", func() {
	DescribeTable("every command and hook reaches the socket of the file it is given, not the default one",
		func(ctx SpecContext, c reachingCommand, way string) {
			first := opsServer(filepath.Join(home, "run-first"))
			second := opsServer(filepath.Join(home, "run-second"))
			decoy := opsServer(filepath.Join(home, "run-decoy"))
			directoriesFile(configPath(), "first")
			other := directoriesFile(filepath.Join(home, "accounts", "second.yaml"), "second")
			args := slices.Clone(c.args)
			switch way {
			case byFlag:
				args = append(args, "--config", other)
			case byVariable:
				GinkgoT().Setenv("CLAUDE_NOTIFY_CONFIG", other)
			case byBoth:
				GinkgoT().Setenv("CLAUDE_NOTIFY_CONFIG", directoriesFile(filepath.Join(home, "accounts", "decoy.yaml"), "decoy"))
				args = append(args, "--config", other)
			}
			gh := newFakeGitHub(nil)
			e := cli.TestEdges{Run: fakeRunner(""), GitHubAPI: gh.URL, MonitorRetry: polling}
			runCtx, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() {
				done <- cli.RunWith(runCtx, e, args, strings.NewReader(c.stdin), io.Discard, io.Discard)
			}()

			// A monitor follows until it is stopped; every other command ends
			// by itself, whatever it made of the empty answer.
			Eventually(func() []string { return opsOf(second) }).WithTimeout(timeout).WithPolling(polling).
				Should(ContainElement(c.op))
			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive())

			Expect(opsOf(second)).To(HaveEach(c.op))
			Expect(opsOf(first)).To(BeEmpty(), "the default file's daemon")
			Expect(opsOf(decoy)).To(BeEmpty(), "the daemon of the file the variable names, which the flag overrides")
		},
		reachingEntries(),
	)

	DescribeTable("a daemon serves the socket and holds the state directory of the file it is given, "+
		"beside the default file's daemon",
		func(ctx SpecContext, way string) {
			directoriesFile(configPath(), "first")
			other := directoriesFile(filepath.Join(home, "accounts", "second.yaml"), "second")
			gh := newFakeGitHub(nil)
			e := cli.TestEdges{Run: fakeRunner(""), GitHubAPI: gh.URL}
			serveDaemonAt(ctx, e, filepath.Join(home, "run-first"))
			args := []string{"daemon"}
			switch way {
			case byFlag:
				args = append(args, "--config", other)
			case byVariable:
				GinkgoT().Setenv("CLAUDE_NOTIFY_CONFIG", other)
			case byBoth:
				GinkgoT().Setenv("CLAUDE_NOTIFY_CONFIG", directoriesFile(filepath.Join(home, "accounts", "decoy.yaml"), "decoy"))
				args = append(args, "--config", other)
			}

			serveDaemonAt(ctx, e, filepath.Join(home, "run-second"), args[1:]...)

			for _, label := range []string{"first", "second"} {
				Expect(registry.Open(filepath.Join(home, "state-"+label))).Error().To(MatchError(registry.ErrInUse),
					"the %s daemon holds its own state directory", label)
			}
			Expect(control.SocketPath(filepath.Join(home, "run-decoy"))).NotTo(BeAnExistingFile())
			Expect(filepath.Join(home, "state-decoy")).NotTo(BeADirectory())
			Expect(control.SocketPath(runtimeDir())).NotTo(BeAnExistingFile(), "no daemon took $XDG_RUNTIME_DIR")
		},
		Entry("named by --config", byFlag),
		Entry("named by CLAUDE_NOTIFY_CONFIG", byVariable),
		Entry("named by --config, with CLAUDE_NOTIFY_CONFIG naming a third file", byBoth),
	)

	DescribeTable("a hook given a file it cannot read reaches no daemon, the default one included",
		func(ctx SpecContext, hook string, named func() []string, want string) {
			fallback := opsServer(runtimeDir())
			c := reachingCommands[hook]
			stdout := &syncBuffer{}

			Expect(cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner("")}, append(slices.Clone(c.args), named()...),
				strings.NewReader(c.stdin), stdout, io.Discard)).To(Succeed())

			Expect(opsOf(fallback)).To(BeEmpty(), "the socket under $XDG_RUNTIME_DIR")
			Expect(stdout.String()).To(Equal(want))
		},
		hookEntries(func() []string {
			GinkgoT().Setenv("CLAUDE_NOTIFY_CONFIG", "accounts/second.yaml")
			return nil
		}, ", a relative CLAUDE_NOTIFY_CONFIG the hook's directory does not hold"),
		hookEntries(func() []string { return []string{"--config", filepath.Join(home, "no-such.yaml")} },
			", a --config that does not exist"),
	)
})

// hookEntries is an entry for each hook, its file named by named, and what
// it prints when it cannot reach its daemon.
func hookEntries(named func() []string, how string) []TableEntry {
	return []TableEntry{
		Entry("the session-start hook"+how, "the session-start hook", named,
			harnessJSON("SessionStart", cli.UnreachableLine)),
		Entry("the user-prompt-submit hook"+how, "the user-prompt-submit hook", named,
			harnessJSON("UserPromptSubmit", cli.UnreachableLine)),
		Entry("the stop hook"+how, "the stop hook", named, ""),
		Entry("the post-tool-use hook"+how, "the post-tool-use hook", named, ""),
	}
}

// serveDaemonAt runs `claude-notify daemon args...` over e until the spec
// ends, and waits until it answers status on the socket under dir.
func serveDaemonAt(ctx context.Context, e cli.TestEdges, dir string, args ...string) {
	GinkgoHelper()
	runCtx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- cli.RunWith(runCtx, e, append([]string{"daemon"}, args...), nil, io.Discard, io.Discard)
	}()
	DeferCleanup(func() {
		stop()
		Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
	})
	Eventually(func() error {
		_, err := control.Call(ctx, control.SocketPath(dir), control.Request{Op: control.OpStatus})
		return err
	}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
}
