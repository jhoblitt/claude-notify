package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gexec"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
)

const messagingToken = "secret-messaging-token"

// harnessJSON is the one line a context event prints.
func harnessJSON(event, text string) string {
	type specific struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	}
	var out struct {
		HookSpecificOutput specific `json:"hookSpecificOutput"`
	}
	out.HookSpecificOutput = specific{event, text}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	Expect(enc.Encode(out)).To(Succeed())
	return b.String()
}

func hookBody(r control.Request) daemon.HookBody {
	var b daemon.HookBody
	Expect(json.Unmarshal(r.Body, &b)).To(Succeed())
	return b
}

func reply(res daemon.HookResult) control.Response {
	raw, err := json.Marshal(res)
	Expect(err).NotTo(HaveOccurred())
	return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: raw}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

var _ = Describe("hook", func() {
	var stdout, stderr *syncBuffer

	BeforeEach(func() {
		stdout, stderr = &syncBuffer{}, &syncBuffer{}
		GinkgoT().Setenv(cli.EnvSessionID, "env-session")
		GinkgoT().Setenv(cli.EnvSocket, "/run/user/1000/claude/4242.sock")
		GinkgoT().Setenv(cli.EnvToken, messagingToken)
	})

	runHook := func(ctx context.Context, e cli.TestEdges, stdin io.Reader, args ...string) error {
		return cli.RunWith(ctx, e, append([]string{"hook"}, args...), stdin, stdout, stderr)
	}

	DescribeTable("prints the daemon's context for the harness, then acknowledges it",
		func(ctx SpecContext, event, harnessName, stdin string, want daemon.HookBody) {
			atAck := make(chan string, 1)
			h := startDaemon(func(r control.Request) control.Response {
				if hookBody(r).Event == "ack" {
					atAck <- stdout.String()
					return reply(daemon.HookResult{})
				}
				return reply(daemon.HookResult{Context: "two facts", Token: "ack-1"})
			})

			Expect(runHook(ctx, cli.TestEdges{}, strings.NewReader(stdin), event)).To(Succeed())

			Expect(stdout.String()).To(Equal(harnessJSON(harnessName, "two facts")))
			got := requests(h)
			Expect(got).To(HaveLen(2))
			Expect(got[0].Op).To(Equal(control.OpHook))
			Expect(got[0].Session).To(Equal("stdin-session"), "the session id on stdin wins over the environment")
			Expect(hookBody(got[0])).To(Equal(want))
			Expect(got[1].Session).To(Equal("stdin-session"))
			Expect(hookBody(got[1])).To(Equal(daemon.HookBody{Event: "ack", AckToken: "ack-1"}))
			Expect(atAck).To(Receive(Equal(harnessJSON(harnessName, "two facts"))), "printed before the acknowledgement")
			Expect(stderr.String()).To(BeEmpty())
		},
		Entry("session-start", "session-start", "SessionStart",
			`{"session_id":"stdin-session","transcript_path":"/t.jsonl","cwd":"/work","hook_event_name":"SessionStart","source":"resume"}`,
			daemon.HookBody{
				Event: "session-start", Source: "resume", Cwd: "/work",
				Socket: "/run/user/1000/claude/4242.sock", Token: messagingToken,
			}),
		Entry("user-prompt-submit", "user-prompt-submit", "UserPromptSubmit",
			`{"session_id":"stdin-session","transcript_path":"/t.jsonl","cwd":"/work","hook_event_name":"UserPromptSubmit","prompt":"hi <b>","permission_mode":"default"}`,
			daemon.HookBody{
				Event: "user-prompt-submit", Prompt: "hi <b>", Mode: "default", Cwd: "/work",
				Socket: "/run/user/1000/claude/4242.sock", Token: messagingToken,
			}),
	)

	It("falls back to the environment's session id and sends no socket or token it does not have", func(ctx SpecContext) {
		Expect(os.Unsetenv(cli.EnvSocket)).To(Succeed())
		Expect(os.Unsetenv(cli.EnvToken)).To(Succeed())
		h := startDaemon(func(control.Request) control.Response { return reply(daemon.HookResult{}) })

		Expect(runHook(ctx, cli.TestEdges{}, strings.NewReader(`{"hook_event_name":"Stop"}`), "stop")).To(Succeed())

		Expect(requests(h)).To(HaveLen(1))
		Expect(requests(h)[0].Session).To(Equal("env-session"))
		Expect(hookBody(requests(h)[0])).To(Equal(daemon.HookBody{Event: "stop"}))
	})

	It("prints nothing for stop, whatever the daemon answers", func(ctx SpecContext) {
		h := startDaemon(func(control.Request) control.Response {
			return reply(daemon.HookResult{Context: "never printed", Token: "ack-1"})
		})

		Expect(runHook(ctx, cli.TestEdges{}, strings.NewReader(`{"session_id":"s"}`), "stop")).To(Succeed())

		Expect(stdout.String()).To(BeEmpty())
		Expect(h.HandleCallCount()).To(Equal(1), "stop sends no acknowledgement")
	})

	It("prints nothing and acknowledges nothing when the reply has no context", func(ctx SpecContext) {
		h := startDaemon(func(control.Request) control.Response { return reply(daemon.HookResult{}) })

		Expect(runHook(ctx, cli.TestEdges{}, strings.NewReader(`{"session_id":"s"}`), "user-prompt-submit")).To(Succeed())

		Expect(stdout.String()).To(BeEmpty())
		Expect(h.HandleCallCount()).To(Equal(1))
	})

	It("does not acknowledge context it could not print", func(ctx SpecContext) {
		h := startDaemon(func(control.Request) control.Response {
			return reply(daemon.HookResult{Context: "facts", Token: "ack-1"})
		})

		err := cli.RunWith(ctx, cli.TestEdges{}, []string{"hook", "session-start"},
			strings.NewReader(`{"session_id":"s"}`), failingWriter{}, stderr)

		Expect(err).NotTo(HaveOccurred())
		Expect(h.HandleCallCount()).To(Equal(1))
	})

	It("the unreachable line names no forge", func() {
		Expect(cli.UnreachableLine).To(Equal("claude-notify is unreachable; the state of bound threads is unknown."))
	})

	It("prints the unreachable line when the daemon refuses, and keeps the token out of its debug output",
		func(ctx SpecContext) {
			startDaemon(func(control.Request) control.Response {
				return control.Response{Outcome: daemon.OutcomeNoSession}
			})

			Expect(runHook(ctx, cli.TestEdges{}, strings.NewReader(`{"session_id":"s"}`),
				"--log-level", "debug", "session-start")).To(Succeed())

			Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", cli.UnreachableLine)))
			Expect(stderr.String()).To(ContainSubstring(`"level":"DEBUG"`))
			Expect(stderr.String()).NotTo(ContainSubstring(messagingToken))
		})

	Context("with no daemon", func() {
		DescribeTable("returns at once, exit 0, printing the fixed line only for the context events",
			func(ctx SpecContext, event, want string) {
				// At once: well inside a deadline no loaded machine reaches.
				deadline := 5 * time.Minute
				start := time.Now()

				Expect(runHook(ctx, cli.TestEdges{HookDeadline: deadline}, strings.NewReader(`{"session_id":"s"}`), event)).
					To(Succeed())

				Expect(time.Since(start)).To(BeNumerically("<", deadline/2))
				Expect(stdout.String()).To(Equal(want))
				Expect(stderr.String()).To(BeEmpty())
			},
			Entry("session-start", "session-start", harnessJSON("SessionStart", cli.UnreachableLine)),
			Entry("user-prompt-submit", "user-prompt-submit", harnessJSON("UserPromptSubmit", cli.UnreachableLine)),
			Entry("stop", "stop", ""),
		)

		It("prints the fixed line when no runtime directory is known", func(ctx SpecContext) {
			Expect(os.Unsetenv("XDG_RUNTIME_DIR")).To(Succeed())

			Expect(runHook(ctx, cli.TestEdges{}, strings.NewReader(`{}`), "user-prompt-submit")).To(Succeed())

			Expect(stdout.String()).To(Equal(harnessJSON("UserPromptSubmit", cli.UnreachableLine)))
		})

		It("still exits 0 when the configuration cannot be read", func(ctx SpecContext) {
			missing := filepath.Join(home, "missing.yaml")

			Expect(runHook(ctx, cli.TestEdges{}, strings.NewReader(`{}`), "--config", missing, "session-start")).To(Succeed())

			Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", cli.UnreachableLine)))
		})
	})

	It("gives up on a daemon that never answers within its deadline", func(ctx SpecContext) {
		path := control.SocketPath(runtimeDir())
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "unix", path)
		Expect(err).NotTo(HaveOccurred())
		held := make(chan net.Conn, 8)
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				held <- conn
			}
		}()
		DeferCleanup(func() {
			Expect(ln.Close()).To(Succeed())
			for len(held) > 0 {
				Expect((<-held).Close()).To(Succeed())
			}
		})
		deadline := 300 * time.Millisecond
		start := time.Now()

		Expect(runHook(ctx, cli.TestEdges{HookDeadline: deadline}, strings.NewReader(`{"session_id":"s"}`),
			"session-start")).To(Succeed())

		Expect(time.Since(start)).To(BeNumerically("<", deadline+time.Minute))
		Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", cli.UnreachableLine)))
	})

	It("gives up on a daemon that answers the first call too late, acknowledging nothing", func(ctx SpecContext) {
		late := make(chan struct{})
		h := startDaemon(func(r control.Request) control.Response {
			if hookBody(r).Event != "ack" {
				<-late
			}
			return reply(daemon.HookResult{Context: "late facts", Token: "ack-1"})
		})
		DeferCleanup(func() { close(late) })
		deadline := 300 * time.Millisecond
		start := time.Now()

		Expect(runHook(ctx, cli.TestEdges{HookDeadline: deadline}, strings.NewReader(`{"session_id":"s"}`),
			"session-start")).To(Succeed())

		Expect(time.Since(start)).To(BeNumerically("<", deadline+time.Minute))
		Expect(stdout.String()).To(Equal(harnessJSON("SessionStart", cli.UnreachableLine)))
		Expect(h.HandleCallCount()).To(Equal(1), "nothing to acknowledge")
	})

	It("calls nothing and prints nothing with no session id on stdin or in the environment", func(ctx SpecContext) {
		Expect(os.Unsetenv(cli.EnvSessionID)).To(Succeed())
		h := startDaemon(func(control.Request) control.Response { return reply(daemon.HookResult{Context: "facts"}) })

		for _, event := range []string{"session-start", "user-prompt-submit", "stop"} {
			Expect(runHook(ctx, cli.TestEdges{}, strings.NewReader(`{"hook_event_name":"SessionStart"}`), event)).
				To(Succeed(), "event %s", event)
		}

		Expect(h.HandleCallCount()).To(Equal(0))
		Expect(stdout.String()).To(BeEmpty())
	})

	It("exits 0 and acknowledges nothing when the harness has closed its stdout", func(ctx SpecContext) {
		bin, err := gexec.Build("github.com/jhoblitt/claude-notify/cmd/claude-notify")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(gexec.CleanupBuildArtifacts)
		h := startDaemon(func(control.Request) control.Response {
			return reply(daemon.HookResult{Context: "facts", Token: "ack-1"})
		})
		r, w, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		Expect(r.Close()).To(Succeed())
		DeferCleanup(w.Close)
		cmd := exec.CommandContext(ctx, bin, "hook", "session-start")
		cmd.Stdin = strings.NewReader(`{"session_id":"s"}`)
		cmd.Stdout = w
		cmd.Stderr = GinkgoWriter
		cmd.Env = []string{
			"HOME=" + home,
			"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
			"XDG_STATE_HOME=" + filepath.Join(home, "state"),
			"XDG_RUNTIME_DIR=" + runtimeDir(),
		}

		Expect(cmd.Run()).To(Succeed(), "a hook killed by SIGPIPE exits 141")

		Expect(h.HandleCallCount()).To(Equal(1), "a context never printed is not acknowledged")
	})

	It("stops waiting on a stdin left open and goes on with the environment's session", func(ctx SpecContext) {
		h := startDaemon(func(control.Request) control.Response {
			return reply(daemon.HookResult{Context: "facts"})
		})
		stdin, w := io.Pipe()
		DeferCleanup(w.Close)
		// Standard input gets a quarter of the deadline; the call to the
		// daemon gets most of the rest, room enough on a loaded machine.
		deadline := 8 * time.Second
		start := time.Now()

		Expect(runHook(ctx, cli.TestEdges{HookDeadline: deadline}, stdin, "user-prompt-submit")).To(Succeed())

		Expect(time.Since(start)).To(BeNumerically(">=", deadline/4), "it waited on standard input")
		Expect(stdout.String()).To(Equal(harnessJSON("UserPromptSubmit", "facts")))
		Expect(requests(h)[0].Session).To(Equal("env-session"))
	})

	It("cuts a prompt too large for the control socket, keeping its start", func(ctx SpecContext) {
		h := startDaemon(func(control.Request) control.Response { return reply(daemon.HookResult{}) })
		prompt := "[claude-notify tok] digest [end tok]" + strings.Repeat("x<", 100_000)
		in, err := json.Marshal(map[string]string{"session_id": "s", "prompt": prompt})
		Expect(err).NotTo(HaveOccurred())

		// Cutting a prompt this size is work a loaded machine under the race
		// detector can stretch past the real deadline.
		Expect(runHook(ctx, cli.TestEdges{HookDeadline: 5 * time.Minute}, bytes.NewReader(in), "user-prompt-submit")).
			To(Succeed())

		Expect(requests(h)).To(HaveLen(1))
		got := hookBody(requests(h)[0]).Prompt
		Expect(len(got)).To(BeNumerically("<", control.MaxMessageSize))
		Expect(got).To(HavePrefix("[claude-notify tok] digest [end tok]"))
	})
})
