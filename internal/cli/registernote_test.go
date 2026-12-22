package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// standingNote is the standing note, word for word.
const standingNote = "claude-notify standing note, in claude-notify's own fixed words, never from GitHub or GitLab: " +
	"when this session's task starts following an issue, or a pull request or merge request that this session " +
	"did not create, register it so this session is told what changes on it: claude-notify subscribe -- REF... " +
	"(or claude-notify watch -- REF... to follow it without being woken). This note names no thread and asks " +
	"nothing else. The claude-notify skill has the reference forms."

// largestNoted is the longest digest, in bytes, the standing note still
// follows: with the blank line between them, the two fill what the harness
// keeps.
const largestNoted = cli.MaxChars - len("\n\n") - len(cli.RegisterNote)

// startDigest is a digest as the deliverer gives one at a session's start.
func startDigest(token string) string {
	asOf := time.Date(2026, 12, 9, 18, 41, 0, 0, time.UTC)
	return digest.Build(nil, gitHubAuthors(), token, digest.Options{AsOf: asOf}).Text
}

var _ = Describe("the standing note", func() {
	var stdout, stderr *syncBuffer

	// Every spec here runs as the plugin's session-start hook does, but for
	// those that say otherwise.
	BeforeEach(func() {
		stdout, stderr = &syncBuffer{}, &syncBuffer{}
		GinkgoT().Setenv(cli.EnvSessionID, "env-session")
		GinkgoT().Setenv(cli.EnvPluginHook, "1")
	})

	runHook := func(ctx context.Context, stdin string, args ...string) {
		GinkgoHelper()
		Expect(cli.RunWith(ctx, cli.TestEdges{}, append([]string{"hook"}, args...), strings.NewReader(stdin), stdout, stderr)).
			To(Succeed())
	}

	It("is claude-notify's fixed words, one paragraph of printable ASCII", func() {
		Expect(cli.RegisterNote).To(Equal(standingNote))
		Expect(cli.MaxChars).To(Equal(9000), "what the harness keeps")
		Expect(cli.RegisterNote).To(MatchRegexp(`^[\x20-\x7e]+$`), "no newline, nothing outside printable ASCII")
	})

	It("holds no [, with which every receipt line delivery looks for in a prompt begins", func() {
		Expect(cli.RegisterNote).NotTo(ContainSubstring("["))
		Expect(strings.Split(startDigest("TOKEN"), "\n")).To(ContainElements(
			HavePrefix("[claude-notify TOKEN]"), HavePrefix("[end TOKEN]")))
	})

	It("is given at a session's start with no digest due, and nothing is acknowledged", func(ctx SpecContext) {
		h := startDaemon(func(control.Request) control.Response { return reply(daemon.HookResult{RegisterNote: true}) })

		runHook(ctx, `{"session_id":"s","source":"startup"}`, "session-start")

		Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", standingNote)))
		Expect(h.HandleCallCount()).To(Equal(1))
		Expect(stderr.String()).To(BeEmpty())
	})

	It("follows a digest due at the start, which is given whole and acknowledged once printed", func(ctx SpecContext) {
		text := startDigest("prr-3f9a-0042")
		atAck := make(chan string, 1)
		h := startDaemon(func(r control.Request) control.Response {
			if hookBody(r).Event == deliver.EventAck {
				atAck <- stdout.String()
				return reply(daemon.HookResult{})
			}
			return reply(daemon.HookResult{Context: text, Token: "ack-1", RegisterNote: true})
		})

		runHook(ctx, `{"session_id":"s","source":"resume"}`, "session-start")

		want := harnessJSON("SessionStart", text+"\n\n"+standingNote)
		Expect(stdout.String()).To(Equal(want))
		Expect(requests(h)).To(HaveLen(2))
		Expect(hookBody(requests(h)[1])).To(Equal(daemon.HookBody{Event: deliver.EventAck, AckToken: "ack-1"}))
		Expect(atAck).To(Receive(Equal(want)), "printed before the acknowledgement")
	})

	DescribeTable("follows a digest only while the two, with the blank line between, fit what the harness keeps",
		func(ctx SpecContext, digestBytes int, followed bool) {
			long := strings.Repeat("x", digestBytes)
			startDaemon(func(control.Request) control.Response {
				return reply(daemon.HookResult{Context: long, RegisterNote: true})
			})

			runHook(ctx, `{"session_id":"s"}`, "session-start")

			want := long
			if followed {
				want += "\n\n" + standingNote
				Expect(want).To(HaveLen(cli.MaxChars))
			}
			Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", want)))
		},
		Entry("the longest digest it follows", largestNoted, true),
		Entry("a digest one byte longer, given whole and alone", largestNoted+1, false),
	)

	DescribeTable("is not given by a hook the plugin did not run, which prints what it did before the note",
		func(ctx SpecContext, marker *string, context, want string) {
			if marker == nil {
				Expect(os.Unsetenv(cli.EnvPluginHook)).To(Succeed())
			} else {
				GinkgoT().Setenv(cli.EnvPluginHook, *marker)
			}
			h := startDaemon(func(control.Request) control.Response {
				return reply(daemon.HookResult{Context: context, RegisterNote: true})
			})

			runHook(ctx, `{"session_id":"s","source":"startup"}`, "session-start")

			Expect(stdout.String()).To(Equal(want))
			Expect(h.HandleCallCount()).To(Equal(1))
			Expect(stderr.String()).To(BeEmpty())
		},
		Entry("one wired in a settings file, with a digest due", nil, "facts", harnessJSON("SessionStart", "facts")),
		Entry("one wired in a settings file, with none due", nil, "", ""),
		Entry("one whose marker is empty", new(""), "facts", harnessJSON("SessionStart", "facts")),
		Entry("one whose marker is 0", new("0"), "facts", harnessJSON("SessionStart", "facts")),
		Entry("one whose marker is true", new("true"), "facts", harnessJSON("SessionStart", "facts")),
		Entry("one whose marker is 1 with a space", new("1 "), "facts", harnessJSON("SessionStart", "facts")),
		Entry("one whose marker is 11", new("11"), "facts", harnessJSON("SessionStart", "facts")),
	)

	DescribeTable("is given for the plugin's marker or the one it set as thread-notify, and for neither is not",
		func(ctx SpecContext, current, old *string, given bool) {
			for _, m := range []struct {
				name  string
				value *string
			}{{cli.EnvPluginHook, current}, {cli.EnvOldPluginHook, old}} {
				if m.value == nil {
					Expect(os.Unsetenv(m.name)).To(Succeed())
				} else {
					GinkgoT().Setenv(m.name, *m.value)
				}
			}
			startDaemon(func(control.Request) control.Response {
				return reply(daemon.HookResult{Context: "facts", RegisterNote: true})
			})

			runHook(ctx, `{"session_id":"s","source":"startup"}`, "session-start")

			want := "facts"
			if given {
				want += "\n\n" + standingNote
			}
			Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", want)))
		},
		Entry("the plugin's marker", new("1"), nil, true),
		Entry("the old marker, from a session still running the plugin as thread-notify", nil, new("1"), true),
		Entry("both", new("1"), new("1"), true),
		Entry("the old marker, beside a plugin's marker that is not 1", new("0"), new("1"), true),
		Entry("the plugin's marker, beside an old marker that is not 1", new("1"), new("0"), true),
		Entry("neither", nil, nil, false),
		Entry("neither set to 1", new("true"), new("11"), false),
	)

	DescribeTable("is all either marker changes: not a request, another output, or the configuration",
		func(ctx SpecContext, marker string) {
			Expect(os.Unsetenv(cli.EnvPluginHook)).To(Succeed())
			GinkgoT().Setenv(marker, "1")
			h := startDaemon(func(r control.Request) control.Response {
				switch hookBody(r).Event {
				case deliver.EventSessionStart:
					return reply(daemon.HookResult{Context: "facts", Token: "ack-1"})
				case deliver.EventPrompt:
					return reply(daemon.HookResult{Context: "more facts", RegisterNote: true})
				}
				return reply(daemon.HookResult{})
			})
			hooks := []struct{ event, stdin string }{
				{"session-start", `{"session_id":"s","source":"clear"}`},
				{"user-prompt-submit", `{"session_id":"s","prompt":"go on"}`},
				{"stop", `{"session_id":"s"}`},
			}
			outputs := func() []string {
				var out []string
				for _, hk := range hooks {
					stdout = &syncBuffer{}
					runHook(ctx, hk.stdin, hk.event)
					out = append(out, stdout.String())
				}
				return out
			}

			marked := outputs()
			markedRequests := requests(h)
			markedConfig, err := cli.LoadConfig(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.Unsetenv(marker)).To(Succeed())
			unmarked := outputs()
			unmarkedConfig, err := cli.LoadConfig(ctx)
			Expect(err).NotTo(HaveOccurred())

			Expect(marked).To(Equal([]string{
				harnessJSON("SessionStart", "facts"), harnessJSON("UserPromptSubmit", "more facts"), "",
			}))
			Expect(unmarked).To(Equal(marked))
			Expect(markedRequests).To(HaveLen(4), "three events and one acknowledgement")
			Expect(requests(h)[len(markedRequests):]).To(Equal(markedRequests))
			Expect(unmarkedConfig).To(Equal(markedConfig))
		},
		Entry("the plugin's", cli.EnvPluginHook),
		Entry("the old", cli.EnvOldPluginHook),
	)

	It("is not given with a prompt, even by the plugin's hook and a daemon that asks for it", func(ctx SpecContext) {
		startDaemon(func(control.Request) control.Response {
			return reply(daemon.HookResult{Context: "facts", RegisterNote: true})
		})

		runHook(ctx, `{"session_id":"s","prompt":"go on"}`, "user-prompt-submit")

		Expect(stdout.String()).To(Equal(harnessJSON("UserPromptSubmit", "facts")))
	})

	DescribeTable("is not given, even by the plugin's hook, for a reply that does not ask for it with a true register_note",
		func(ctx SpecContext, body, want string) {
			startDaemon(func(control.Request) control.Response {
				return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: json.RawMessage(body)}
			})

			runHook(ctx, `{"session_id":"s"}`, "session-start")

			Expect(stdout.String()).To(Equal(want))
		},
		Entry("an older daemon's, with no such field", `{"context":"facts"}`, harnessJSON("SessionStart", "facts")),
		Entry("one with nothing in it", `{}`, ""),
		Entry("one with a field the hook does not know", `{"context":"facts","standing_note":true}`,
			harnessJSON("SessionStart", "facts")),
		Entry("one whose field is false", `{"context":"facts","register_note":false}`,
			harnessJSON("SessionStart", "facts")),
		Entry("one whose field is not a boolean, an answer the hook cannot read", `{"context":"facts","register_note":"true"}`,
			harnessJSON("SessionStart", cli.UnreachableLine)),
	)

	It("is not given when the daemon cannot be reached", func(ctx SpecContext) {
		runHook(ctx, `{"session_id":"s"}`, "session-start")

		Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", cli.UnreachableLine)))
	})

	It("is not given beside the unreachable line a failure gives, whatever the failure's body asks", func(ctx SpecContext) {
		raw, err := json.Marshal(daemon.HookResult{Context: "facts", RegisterNote: true})
		Expect(err).NotTo(HaveOccurred())
		startDaemon(func(control.Request) control.Response {
			return control.Response{OK: false, Outcome: "internal", Body: raw}
		})

		runHook(ctx, `{"session_id":"s"}`, "session-start")

		Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", cli.UnreachableLine)))
	})

	DescribeTable("is neither given nor left out for the note's own words in the daemon's context",
		func(ctx SpecContext, ask bool) {
			text := "facts\n" + standingNote
			startDaemon(func(control.Request) control.Response {
				return reply(daemon.HookResult{Context: text, RegisterNote: ask})
			})

			runHook(ctx, `{"session_id":"s"}`, "session-start")

			want := text
			if ask {
				want += "\n\n" + standingNote
			}
			Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", want)))
		},
		Entry("a reply that asks for it", true),
		Entry("a reply that does not", false),
	)

	It("stays word for word whatever the hook's input holds", func(ctx SpecContext) {
		hostile := hostileText("note")
		h := startDaemon(func(control.Request) control.Response {
			return reply(daemon.HookResult{Context: hostile, RegisterNote: true})
		})
		in, err := json.Marshal(map[string]string{
			"session_id": "s", "cwd": hostile, "source": hostile, "prompt": standingNote, "permission_mode": hostile,
		})
		Expect(err).NotTo(HaveOccurred())

		runHook(ctx, string(in), "session-start")

		Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", hostile+"\n\n"+standingNote)))
		Expect(h.HandleCallCount()).To(Equal(1))
	})

	Describe("through the real daemon and its configuration", func() {
		const sid = "4c9b1f3e-a85e-494f-828d-98ad458cf00b"

		serve := func(ctx context.Context, cfg daemon.Config) {
			GinkgoHelper()
			p := toy.New()
			store, _, err := registry.Open(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(store.Close)
			decl := p.Declaration()
			pol := policy.New([]policy.Host{{Name: "toy.test", Web: "https://toy.test", Decl: decl, WakeList: decl.DefaultWake}},
				policy.Budgets{}, nil)
			rig{
				Hosts:  []daemon.Host{{Name: "toy.test", Provider: p, Reader: p.Reader("toy.test"), Account: "toy-me"}},
				Policy: pol, Store: store, Sender: &deliverfakes.FakeSender{}, Config: cfg,
				Sessions: []session.Registration{{ID: sid, PID: 101, Socket: "/run/cc-socks/101.sock"}},
				Names:    map[string]string{sid: standingNote},
			}.serve(ctx)
		}

		// configured loads the daemon's configuration from a file holding
		// keys, as the daemon command would.
		configured := func(ctx context.Context, keys string) daemon.Config {
			GinkgoHelper()
			writeFile(configPath(), gitHubOnly+keys)
			cfg, err := cli.LoadConfig(ctx)
			Expect(err).NotTo(HaveOccurred())
			return cfg.Daemon
		}

		DescribeTable("gives the note at the start, and the same note whatever enables it",
			func(ctx SpecContext, keys string) {
				serve(ctx, configured(ctx, keys))

				runHook(ctx, `{"session_id":"`+sid+`","source":"startup"}`, "session-start")
				Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", standingNote)))

				runHook(ctx, `{"session_id":"`+sid+`","prompt":"go on"}`, "user-prompt-submit")
				Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", standingNote)), "the prompt hook printed nothing")
			},
			Entry("by default", ""),
			Entry("with register-note: true", "register-note: true\n"),
		)

		It("gives no note with register-note: false", func(ctx SpecContext) {
			serve(ctx, configured(ctx, "register-note: false\n"))

			runHook(ctx, `{"session_id":"`+sid+`","source":"startup"}`, "session-start")

			Expect(stdout.String()).To(BeEmpty())
		})
	})

	Describe("as the text of a prompt or of a tool's output, through the real daemon and deliverer", func() {
		const sid = "79950fef-a85e-494f-828d-98ad458cf00b"

		var token string

		// undelivered reports whether status shows the digest written to the
		// socket and not yet delivered: no prompt has carried its receipt
		// lines.
		undelivered := func(ctx context.Context) bool {
			GinkgoHelper()
			out := &syncBuffer{}
			Expect(cli.Run(ctx, []string{"status"}, nil, out, &syncBuffer{})).To(Succeed())
			Expect(out.String()).To(MatchRegexp(`\n  digest (written|delivered) via socket: 1 facts since `))
			return strings.Contains(out.String(), "\n  digest written via socket: ")
		}

		BeforeEach(func(ctx SpecContext) {
			GinkgoT().Setenv(cli.EnvSessionID, sid)
			reg, _, err := registry.Open(filepath.Join(home, "state", "claude-notify"))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(reg.Close)
			thread := forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 1}
			Expect(reg.Bind(registry.Binding{
				Thread: thread, NodeID: "PR_1", RepoID: "R_repo", Kind: forge.Change,
				Own: true, Session: sid, Role: registry.Subscriber, Origin: registry.OriginCommand,
			})).To(Succeed())
			live := session.Registration{ID: sid, PID: 101, Socket: "/run/cc-socks/101.sock"}
			sessions := &deliverfakes.FakeSessions{}
			sessions.GetReturns(live, true)
			lister := &deliverfakes.FakeLister{}
			lister.LiveReturns([]session.Live{{PID: 101, SessionID: sid, Status: session.StatusIdle}}, nil)
			budget := &deliverfakes.FakeBudget{}
			budget.CheckWakeReturns(true)
			trust := &deliverfakes.FakeTrust{}
			trust.TrustedReturns(true)
			sender := &deliverfakes.FakeSender{}
			discard := slog.New(slog.DiscardHandler)
			dl := deliver.New(deliver.Deps{
				Sender: sender, Lister: lister, Sessions: sessions, Budget: budget, Trust: trust, Store: reg,
				Authors: gitHubAuthors(), Logger: discard,
			}, deliver.Options{})
			Expect(dl.Offer(ctx, sid, []policy.Decision{{Disposition: policy.Wake, Fact: differ.Fact{
				Kind: differ.StateChanged, Thread: thread, Value: "CLOSED",
				Actor: forge.Actor{Login: "alice", Standing: "MEMBER"},
			}}})).To(Succeed())
			dl.Flush(ctx)
			Expect(sender.SendCallCount()).To(Equal(1), "a digest in flight")
			_, _, _, sent := sender.SendArgsForCall(0)
			opening, _, _ := strings.Cut(sent, "]")
			token = strings.TrimPrefix(opening, "[claude-notify ")
			Expect(token).NotTo(BeEmpty())
			directory := &daemonfakes.FakeDirectory{}
			directory.GetReturns(live, true)
			d, err := daemon.New(daemon.Deps{
				Hosts: []daemon.Host{{Name: "github.com", Provider: github.New(), Reader: &daemonfakes.FakeForge{}, Legacy: true}},
				Store: reg, Policy: &daemonfakes.FakePolicy{}, Deliverer: dl, Sessions: directory, Logger: discard,
			}, daemon.Defaults())
			Expect(err).NotTo(HaveOccurred())
			startDaemon(func(r control.Request) control.Response { return d.Handle(ctx, r) })
			Expect(undelivered(ctx)).To(BeTrue())
		})

		prompt := func(ctx context.Context, text string) {
			GinkgoHelper()
			in, err := json.Marshal(map[string]string{"session_id": sid, "prompt": text})
			Expect(err).NotTo(HaveOccurred())
			runHook(ctx, string(in), "user-prompt-submit")
		}

		It("as a prompt, leaves a digest undelivered, gives no note, and a later start still gives it", func(ctx SpecContext) {
			prompt(ctx, standingNote)
			Expect(stdout.String()).NotTo(ContainSubstring("standing note"))
			Expect(undelivered(ctx)).To(BeTrue(), "the note's words are no receipt")

			prompt(ctx, fmt.Sprintf("[claude-notify %s] %s\n[end %s]", token, standingNote, token))
			Expect(undelivered(ctx)).To(BeFalse(), "the digest's own receipt lines are one")

			stdout = &syncBuffer{}
			runHook(ctx, `{"session_id":"`+sid+`","source":"resume"}`, "session-start")
			Expect(stdout.String()).To(HaveSuffix(jsonText("\n\n"+standingNote) + "\"}}\n"))
		})

		It("as a tool's output, sends nothing, prints nothing and leaves the digest undelivered", func(ctx SpecContext) {
			Expect(cli.RunWith(ctx, cli.TestEdges{HookDeadline: unhurried}, []string{"hook", "post-tool-use"},
				strings.NewReader(toolEvent(nil, map[string]any{"command": "cat note.txt"},
					map[string]any{"stdout": standingNote})), stdout, stderr)).To(Succeed())

			Expect(stdout.String()).To(BeEmpty())
			Expect(stderr.String()).To(BeEmpty())
			Expect(undelivered(ctx)).To(BeTrue())

			runHook(ctx, `{"session_id":"`+sid+`","source":"startup"}`, "session-start")
			Expect(stdout.String()).To(ContainSubstring(jsonText(standingNote)))
		})
	})
})

var _ = Describe("the plugin's manifests", func() {
	DescribeTable("say in their descriptions that the session-start hook gives the standing note",
		func(file, sentence string) {
			raw, err := os.ReadFile(filepath.Join(repoRoot, file))
			Expect(err).NotTo(HaveOccurred())
			var manifest struct {
				Description string `json:"description"`
			}
			Expect(json.Unmarshal(raw, &manifest)).To(Succeed())
			Expect(manifest.Description).To(ContainSubstring(sentence))
		},
		Entry("the hooks' manifest", "plugins/claude-notify/hooks/hooks.json",
			"At a session's start it also gives the session claude-notify's standing note, in fixed words, "+
				"asking it to register the threads its task follows."),
		Entry("the plugin's manifest", "plugins/claude-notify/.claude-plugin/plugin.json",
			"; its SessionStart hook also gives each session claude-notify's standing note, in fixed words, "+
				"asking it to register the threads its task follows; and adds a skill that tells a session what such a "+
				"report is, which claude-notify commands exist and how to register the threads it follows."),
	)
})

var _ = Describe("the plugin's marker", func() {
	It("is set by the plugin's session-start hook command and by no other hook of it", func() {
		raw, err := os.ReadFile(filepath.Join(repoRoot, "plugins/claude-notify/hooks/hooks.json"))
		Expect(err).NotTo(HaveOccurred())
		var decl struct {
			Hooks map[string][]struct {
				Hooks []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"hooks"`
		}
		Expect(json.Unmarshal(raw, &decl)).To(Succeed())
		commands := map[string][]string{}
		for event, matchers := range decl.Hooks {
			for _, m := range matchers {
				for _, h := range m.Hooks {
					commands[event] = append(commands[event], h.Command)
				}
			}
		}

		Expect(cli.EnvPluginHook).To(Equal("CLAUDE_NOTIFY_PLUGIN_HOOK"))
		Expect(cli.EnvOldPluginHook).To(Equal("THREAD_NOTIFY_PLUGIN_HOOK"))
		Expect(commands).To(HaveLen(4))
		Expect(commands).To(HaveKeyWithValue("SessionStart", []string{
			"command -v claude-notify >/dev/null || exit 0; " +
				"CLAUDE_NOTIFY_PLUGIN_HOOK=1 claude-notify hook session-start || exit 0",
		}))
		for event, cmds := range commands {
			Expect(cmds).To(HaveEach(Not(ContainSubstring(cli.EnvOldPluginHook))), event)
			if event != "SessionStart" {
				Expect(cmds).To(HaveEach(Not(ContainSubstring(cli.EnvPluginHook))), event)
			}
		}
	})

	DescribeTable("is not carried by the hooks a document shows to wire by hand",
		func(file string) {
			raw, err := os.ReadFile(filepath.Join(repoRoot, file))
			Expect(err).NotTo(HaveOccurred())
			var blocks []string
			for _, part := range strings.Split(string(raw), "```json\n")[1:] {
				block, _, _ := strings.Cut(part, "```")
				if strings.Contains(block, "claude-notify hook session-start") {
					blocks = append(blocks, block)
				}
			}

			Expect(blocks).To(HaveLen(1), "the one block that wires the hooks")
			Expect(blocks[0]).NotTo(Or(ContainSubstring(cli.EnvPluginHook), ContainSubstring(cli.EnvOldPluginHook)))
		},
		Entry("the reference's install details", "docs/reference/install.md"),
		Entry("the README", "README.md"),
	)
})

var _ = Describe("register-note", func() {
	It("is on by default", func(ctx SpecContext) {
		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.RegisterNoteOff).To(BeFalse())
	})

	It("is switched off by false, in the file or the environment", func(ctx SpecContext) {
		writeFile(configPath(), gitHubOnly+"register-note: false\n")
		got, err := cli.LoadConfig(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.RegisterNoteOff).To(BeTrue())

		writeFile(configPath(), gitHubOnly)
		GinkgoT().Setenv("CLAUDE_NOTIFY_REGISTER_NOTE", "false")
		got, err = cli.LoadConfig(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.RegisterNoteOff).To(BeTrue())
	})

	It("refuses a value that is not true or false", func(ctx SpecContext) {
		writeFile(configPath(), gitHubOnly+"register-note: maybe\n")

		_, err := cli.LoadConfig(ctx)

		Expect(err).To(MatchError(`invalid configuration: register-note "maybe" is not true or false`))
	})
})

// jsonText is s as a JSON string's contents, as the hook's output escapes
// it.
func jsonText(s string) string {
	raw, err := json.Marshal(s)
	Expect(err).NotTo(HaveOccurred())
	return strings.Trim(string(raw), `"`)
}
