package cli_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/control/controlfakes"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

var _ = Describe("configuration", func() {
	writeConfig := func(name, body string) string {
		Expect(os.MkdirAll(filepath.Dir(name), 0o700)).To(Succeed())
		Expect(os.WriteFile(name, []byte(body), 0o600)).To(Succeed())
		return name
	}
	defaultFile := func() string { return filepath.Join(home, "config", "claude-notify", "config.yaml") }

	It("starts from the design's values, with state under $XDG_STATE_HOME", func(ctx SpecContext) {
		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(cli.HostTable(got)).To(Equal([]forge.Host{gitHubHost}), "the default file's one host")
		got.Hosts = nil
		Expect(got).To(Equal(cli.Config{
			Daemon:   daemon.Defaults(),
			Policy:   policy.Config{Budgets: policy.DefaultBudgets()},
			Delivery: deliver.DefaultOptions(),
			StateDir: filepath.Join(home, "state", "claude-notify"),
			Infer:    true,
		}))
	})

	It("puts state under ~/.local/state when $XDG_STATE_HOME is unset", func(ctx SpecContext) {
		Expect(os.Unsetenv("XDG_STATE_HOME")).To(Succeed())

		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.StateDir).To(Equal(filepath.Join(home, ".local", "state", "claude-notify")))
	})

	It("reads the default config file", func(ctx SpecContext) {
		writeConfig(defaultFile(), `
interval: 3m
hosts:
  github.com:
    provider: github
    trusted: [jhoblitt, rook/rook]
    wake-logins: [alice]
    bot-logins: [renovate-bot]
budgets:
  thread-per-hour: 2
  exempt-window: 1h
delivery:
  max-chars: 4000
  retry-gap: 30m
state-dir: /srv/claude-notify
`)

		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.Interval).To(Equal(3 * time.Minute))
		gitHub := cli.ConfiguredPolicyHosts(cli.TestEdges{}, got)[0]
		Expect(gitHub.TrustedPaths).To(Equal([]string{"jhoblitt", "rook/rook"}))
		Expect(gitHub.WakeLogins).To(Equal([]string{"alice"}))
		Expect(gitHub.BotLogins).To(Equal([]string{"renovate-bot"}))
		Expect(got.Policy.Budgets).To(Equal(policy.Budgets{
			ThreadPerHour: 2, SessionPerHour: 12, SessionPerDay: 60, ExemptWindow: time.Hour,
		}))
		Expect(got.Delivery.MaxChars).To(Equal(4000))
		Expect(got.Delivery.RetryGap).To(Equal(30 * time.Minute))
		Expect(got.StateDir).To(Equal("/srv/claude-notify"))
	})

	It("reads the file --config names in place of the default", func(ctx SpecContext) {
		writeConfig(defaultFile(), "interval: 3m\n")
		other := writeConfig(filepath.Join(home, "other.yaml"), "interval: 4m\n")

		got, err := cli.LoadConfig(ctx, "--config", other)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.Interval).To(Equal(4 * time.Minute))
	})

	It("fails when the file --config names is missing", func(ctx SpecContext) {
		_, err := cli.LoadConfig(ctx, "--config", filepath.Join(home, "missing.yaml"))

		Expect(err).To(MatchError(ContainSubstring("reading config")))
	})

	It("lets the environment override the file, and a flag the environment", func(ctx SpecContext) {
		writeConfig(defaultFile(), "interval: 3m\nbudgets:\n  session-per-day: 10\nstate-dir: /from/file\n")
		GinkgoT().Setenv("CLAUDE_NOTIFY_INTERVAL", "5m")
		GinkgoT().Setenv("CLAUDE_NOTIFY_BUDGETS_SESSION_PER_DAY", "20")
		GinkgoT().Setenv("CLAUDE_NOTIFY_STATE_DIR", "/from/env")

		got, err := cli.LoadConfig(ctx, "--state-dir", "/from/flag")

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.Interval).To(Equal(5 * time.Minute))
		Expect(got.Policy.Budgets.SessionPerDay).To(Equal(20))
		Expect(got.StateDir).To(Equal("/from/flag"))
	})

	DescribeTable("rejects a value the daemon cannot run with",
		func(ctx SpecContext, env, value string, want error, wantText string) {
			GinkgoT().Setenv(env, value)

			_, err := cli.LoadConfig(ctx)

			Expect(err).To(HaveOccurred())
			if want != nil {
				Expect(err).To(MatchError(want))
			}
			Expect(err).To(MatchError(ContainSubstring(wantText)))
		},
		Entry("a negative budget", "CLAUDE_NOTIFY_BUDGETS_SESSION_PER_DAY", "-1", policy.ErrInvalidBudget, "session per day is negative"),
		Entry("a budget that is not a number", "CLAUDE_NOTIFY_BUDGETS_THREAD_PER_HOUR", "four", nil, `budgets.thread-per-hour "four" is not a whole number`),
		Entry("a duration with no unit", "CLAUDE_NOTIFY_INTERVAL", "60", nil, `interval "60" is not a duration`),
		Entry("a zero interval", "CLAUDE_NOTIFY_INTERVAL", "0s", daemon.ErrInvalidConfig, "interval 0s is not positive"),
		Entry("a negative delivery deadline", "CLAUDE_NOTIFY_DELIVERY_ACK_DEADLINE", "-1s", nil, "delivery.ack-deadline -1s is not positive"),
		Entry("an end-confirm wait a hook can outlast", "CLAUDE_NOTIFY_DELIVERY_END_CONFIRM", "2s", nil, "must exceed the hook deadline"),
		Entry("a zero delivery deadline", "CLAUDE_NOTIFY_DELIVERY_RETRY_GAP", "0s", nil, "delivery.retry-gap 0s is not positive"),
		Entry("a zero digest length", "CLAUDE_NOTIFY_DELIVERY_MAX_CHARS", "0", nil, "delivery.max-chars 0 is not in 1..9000"),
		Entry("a digest longer than the harness keeps", "CLAUDE_NOTIFY_DELIVERY_MAX_CHARS", "9001", nil, "delivery.max-chars 9001 is not in 1..9000"),
		Entry("a zero budget", "CLAUDE_NOTIFY_BUDGETS_THREAD_PER_HOUR", "0", nil, "budgets.thread-per-hour must be more than zero"),
		Entry("a sweep timeout shorter than the interval", "CLAUDE_NOTIFY_SWEEP_TIMEOUT", "30s", daemon.ErrInvalidConfig, "shorter than the interval"),
		Entry("a zero resolve timeout", "CLAUDE_NOTIFY_RESOLVE_TIMEOUT", "0s", daemon.ErrInvalidConfig, "resolve timeout 0s is not positive"),
		Entry("a resolve timeout the control connection would cut", "CLAUDE_NOTIFY_RESOLVE_TIMEOUT", "10s",
			nil, "resolve-timeout 10s is more than 9s"),
		Entry("an infer setting that is not true or false", "CLAUDE_NOTIFY_INFER", "maybe", nil, `infer "maybe" is not true or false`),
		Entry("a zero infer period", "CLAUDE_NOTIFY_INFER_EVERY", "0s", daemon.ErrInvalidConfig, "infer period 0s is not positive"),
		Entry("a zero inferred-binding cap", "CLAUDE_NOTIFY_MAX_INFERRED_PER_SESSION", "0",
			daemon.ErrInvalidConfig, "inferred bindings per session 0 is not positive"),
	)

	It("caps automatic binding at 1000 bindings a session when the configuration does not set it", func(ctx SpecContext) {
		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.MaxInferredPerSession).To(Equal(1000))
	})

	It("reads automatic binding's switch, period and cap", func(ctx SpecContext) {
		writeConfig(defaultFile(), "infer: false\ninfer-every: 5m\nmax-inferred-per-session: 3\n")

		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Infer).To(BeFalse())
		Expect(got.Daemon.InferEvery).To(Equal(5 * time.Minute))
		Expect(got.Daemon.MaxInferredPerSession).To(Equal(3))
		Expect(got.Daemon.MaxInferReads).To(Equal(daemon.Defaults().MaxInferReads))
	})

	It("leaves the sweep timeout unset, for the daemon to take twice the interval, and reads the resolve timeout",
		func(ctx SpecContext) {
			GinkgoT().Setenv("CLAUDE_NOTIFY_RESOLVE_TIMEOUT", "9s")

			got, err := cli.LoadConfig(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(got.Daemon.SweepTimeout).To(BeZero())
			Expect(got.Daemon.ResolveTimeout).To(Equal(9*time.Second), "the longest the control connection allows")
		})

	It("passes a sweep timeout that is set", func(ctx SpecContext) {
		writeConfig(defaultFile(), "sweep-timeout: 3m\n")

		got, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got.Daemon.SweepTimeout).To(Equal(3 * time.Minute))
	})

	DescribeTable("fails on a key in the file that no setting reads, naming it",
		func(ctx SpecContext, body, key string) {
			writeConfig(defaultFile(), body)

			_, err := cli.LoadConfig(ctx)

			Expect(err).To(MatchError(ContainSubstring("unknown key %q", key)))
		},
		Entry("a misspelled top-level key", "intervall: 3m\n", "intervall"),
		Entry("a misspelled nested key", "budgets:\n  thread-per-hr: 2\n", "budgets.thread-per-hr"),
		Entry("a flag of another command", "session: abc\n", "session"),
		Entry("a key of a known section set to a scalar", "budgets: 5\n", "budgets"),
	)

	DescribeTable("accepts a known section with every child commented out",
		func(ctx SpecContext, body string) {
			writeConfig(defaultFile(), body)

			got, err := cli.LoadConfig(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(got.Delivery).To(Equal(deliver.DefaultOptions()))
		},
		Entry("null", "delivery:\n  # max-chars: 4000\nbudgets:\n"),
		Entry("an empty map", "delivery: {}\nbudgets: {}\n"),
	)

	It("is read by status, a binding command and the hook from the file --config names, each dialing its socket",
		func(ctx SpecContext) {
			// serveAt answers every request on the socket under dir with an
			// empty success, until the spec ends.
			serveAt := func(dir string) *controlfakes.FakeHandler {
				l, err := control.Listen(ctx, control.SocketPath(dir))
				Expect(err).NotTo(HaveOccurred())
				h := &controlfakes.FakeHandler{}
				h.HandleReturns(control.Response{OK: true, Body: json.RawMessage("{}")})
				serveCtx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- l.Serve(serveCtx, h) }()
				DeferCleanup(func() {
					cancel()
					Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
				})
				return h
			}
			ops := func(h *controlfakes.FakeHandler) []string {
				out := make([]string, h.HandleCallCount())
				for i := range out {
					_, r := h.HandleArgsForCall(i)
					out[i] = r.Op
				}
				return out
			}
			first, second := serveAt(filepath.Join(home, "run-first")), serveAt(filepath.Join(home, "run-second"))
			writeConfig(defaultFile(), "runtime-dir: "+filepath.Join(home, "run-first")+"\nstate-dir: "+
				filepath.Join(home, "state-first")+"\n")
			other := writeConfig(filepath.Join(home, "second.yaml"), "runtime-dir: "+filepath.Join(home, "run-second")+
				"\nstate-dir: "+filepath.Join(home, "state-second")+"\n"+gitHubOnly)
			e := cli.TestEdges{Run: fakeRunner("")}

			Expect(cli.RunWith(ctx, e, []string{"status", "--config", other}, nil, &syncBuffer{}, &syncBuffer{})).
				To(Succeed())
			Expect(cli.RunWith(ctx, e, []string{"subscribe", "octo/repo#1", "--session", "s1", "--config", other},
				nil, &syncBuffer{}, &syncBuffer{})).To(Succeed())
			Expect(cli.RunWith(ctx, e, []string{"hook", deliver.EventSessionStart, "--config", other},
				strings.NewReader(`{"session_id":"s1"}`), &syncBuffer{}, &syncBuffer{})).To(Succeed())

			Expect(ops(second)).To(Equal([]string{control.OpStatus, control.OpBind, control.OpHook}))
			Expect(ops(first)).To(BeEmpty())
		})

	It("accepts every key it documents in one file", func(ctx SpecContext) {
		writeConfig(defaultFile(), `
log-level: warn
log-format: text
runtime-dir: /run/x
state-dir: /srv/x
interval: 2m
sweep-timeout: 4m
resolve-timeout: 8s
tick-interval: 5s
grace: 2m
fewer-checks-wait: 15m
fast-ci-window: 5m
running-bound: 2h
slow-ci: 15m
content-window: 50
budget-floor: 2000
infer: true
infer-every: 2m
max-inferred-per-session: 20
hosts:
  github.com:
    provider: github
    trusted: [jhoblitt, rook/rook]
    wake-logins: [alice]
    wake: [OWNER, MEMBER, COLLABORATOR]
    bot-logins: ["renovate[bot]"]
budgets: {thread-per-hour: 4, session-per-hour: 12, session-per-day: 60, exempt-window: 6h}
delivery: {idle-deadline: 10s, retry-gap: 1h, end-confirm: 10s, start-grace: 2m, ack-deadline: 5s,
  status-interval: 5s, send-timeout: 5s, list-timeout: 10s, max-chars: 8000}
`)

		_, err := cli.LoadConfig(ctx)

		Expect(err).NotTo(HaveOccurred())
	})
})
