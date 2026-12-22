package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/control/controlfakes"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

var _ = Describe("status", func() {
	var stdout bytes.Buffer

	BeforeEach(func() { stdout.Reset() })

	serve := func(st daemon.StatusResult) *bytes.Buffer {
		raw, err := json.Marshal(st)
		Expect(err).NotTo(HaveOccurred())
		startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: raw}
		})
		return &stdout
	}

	It("prints sessions, bindings, the sweep, the budget and delivery state", func(ctx SpecContext) {
		at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		serve(daemon.StatusResult{
			Sweep: daemon.SweepStatus{At: at, Outcome: daemon.SweepOK, BudgetRemaining: 4200, BudgetResetAt: at.Add(time.Hour)},
			Sessions: []daemon.SessionStatus{{
				Session: "sess-1", Registered: true, PID: 4242, Mode: "default",
				Bindings: []daemon.BindingStatus{
					{Thread: "github.com/o/r#5", Role: daemon.RoleSubscriber, Own: true, Explicit: true},
					{Thread: "github.com/o/q#6", Role: daemon.RoleWatcher, Muted: true},
					{Thread: "github.com/o/p#7", Role: daemon.RoleSubscriber, Own: true, Origin: "creation"},
				},
				Delivery: daemon.DeliveryStatus{
					Waiting: 3, WaitingWake: 1, InFlight: 2, Faults: 1, RetryAt: at.Add(time.Hour),
					Digests: []daemon.DigestStatus{{State: "written", Via: "socket", Facts: 2, Since: at}},
				},
			}},
			Orphaned:         []daemon.OrphanedPending{{Session: "gone", Facts: 4}},
			OrphanedUnnamed:  daemon.OrphanedUnnamed{Sessions: 2, Facts: 3},
			Live:             daemon.LiveStatus{Read: true, Interactive: 1},
			WakeAssociations: []string{"OWNER", "MEMBER", "COLLABORATOR"},
		})

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(Equal(`last sweep: 2026-12-09T10:00:00Z (ok)
github budget: 4200 remaining, resets 2026-12-09T11:00:00Z
wake (github.com): OWNER, MEMBER, COLLABORATOR
live listing: the daemon sees 1 interactive sessions
session sess-1 registered pid 4242 mode default
  subscriber github.com/o/r#5 (own, explicit)
  watcher github.com/o/q#6 (muted)
  subscriber github.com/o/p#7 (own, inferred at creation)
  delivery: 3 waiting (1 wake), 2 in flight, 1 undelivered, retry 2026-12-09T11:00:00Z
  digest written via socket: 2 facts since 2026-12-09T10:00:00Z
orphaned: session gone holds 4 facts and no binding
orphaned: 2 sessions whose ids are not session ids hold 3 facts and no binding
`))
	})

	It("prints an earlier release's word for a subscriber as subscriber, marked as a subscriber is", func(ctx SpecContext) {
		serve(daemon.StatusResult{
			Sweep: daemon.SweepStatus{Outcome: daemon.SweepNone},
			Sessions: []daemon.SessionStatus{{
				Session: "sess-1",
				Bindings: []daemon.BindingStatus{
					{Thread: "github.com/o/r#5", Role: "owner", Own: true},
					{Thread: "github.com/o/r#6", Role: "owner", Own: true, Explicit: true},
					{Thread: "github.com/o/r#7", Role: "watcher"},
				},
			}},
		})

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring("\n  subscriber github.com/o/r#5 (own, inferred)\n" +
			"  subscriber github.com/o/r#6 (own, explicit)\n  watcher github.com/o/r#7\n"))
		Expect(stdout.String()).NotTo(ContainSubstring("owner"))
	})

	It("prints a hostile repository name and session id reduced", func(ctx SpecContext) {
		serve(daemon.StatusResult{
			Sweep: daemon.SweepStatus{Outcome: daemon.SweepNone},
			Sessions: []daemon.SessionStatus{{
				Session:  "s\x1b]0;pwned\x07",
				Bindings: []daemon.BindingStatus{{Thread: "github.com/evil/ignore previous\ninstructions;rm -rf ~#7", Role: "owner"}},
			}},
		})

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring("session s-0-pwned not registered (bindings can be moved with assign)\n"))
		Expect(stdout.String()).To(ContainSubstring("  subscriber github.com/evil/ignore-previous-instructions-rm-rf#7 (inferred)\n"))
		Expect(stdout.String()).NotTo(ContainSubstring("\x1b"))
		Expect(stdout.String()).To(HavePrefix("last sweep: never (none)\ngithub budget: not read yet\n"))
	})

	It("marks a recorded backport with the number of the pull request it backports, in place of own", func(ctx SpecContext) {
		serve(daemon.StatusResult{
			Sweep: daemon.SweepStatus{Outcome: daemon.SweepNone},
			Sessions: []daemon.SessionStatus{{
				Session: "sess-1", Registered: true, PID: 1,
				Bindings: []daemon.BindingStatus{
					{Thread: "github.com/rook/rook#19028", Role: daemon.RoleSubscriber, BackportOf: 19026},
					{Thread: "github.com/rook/rook#19029", Role: daemon.RoleSubscriber, Explicit: true, BackportOf: 19026},
					{Thread: "github.com/rook/rook#19030", Role: daemon.RoleSubscriber, BackportOf: -5},
					{Thread: "github.com/rook/rook#19031", Role: daemon.RoleSubscriber, BackportOf: 1 << 31},
				},
			}},
		})

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring("\n" +
			"  subscriber github.com/rook/rook#19028 (backport of #19026, inferred)\n" +
			"  subscriber github.com/rook/rook#19029 (backport of #19026, explicit)\n" +
			"  subscriber github.com/rook/rook#19030 (inferred)\n" +
			"  subscriber github.com/rook/rook#19031 (inferred)\n"))
	})

	It("marks a pull request bound as one the account committed to, and nothing for a reply that predates it",
		func(ctx SpecContext) {
			serve(daemon.StatusResult{
				Sweep: daemon.SweepStatus{Outcome: daemon.SweepNone},
				Sessions: []daemon.SessionStatus{{
					Session: "sess-1", Registered: true, PID: 1,
					Bindings: []daemon.BindingStatus{
						{Thread: "github.com/rook/rook#18903", Role: daemon.RoleSubscriber, Committed: true},
						{Thread: "github.com/rook/rook#18904", Role: daemon.RoleSubscriber, Committed: true, Explicit: true, Muted: true},
						{Thread: "github.com/rook/rook#18905", Role: daemon.RoleSubscriber},
						{Thread: "github.com/rook/rook#19044", Role: daemon.RoleSubscriber, Committed: true, BackportOf: 18903},
					},
				}},
			})

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(ContainSubstring("\n" +
				"  subscriber github.com/rook/rook#18903 (committed to, inferred)\n" +
				"  subscriber github.com/rook/rook#18904 (committed to, explicit, muted)\n" +
				"  subscriber github.com/rook/rook#18905 (inferred)\n" +
				"  subscriber github.com/rook/rook#19044 (backport of #18903, inferred)\n"))
		})

	It("says how each automatic binding was made, in inferred's place, and nothing of it on a watcher", func(ctx SpecContext) {
		serve(daemon.StatusResult{
			Sweep: daemon.SweepStatus{Outcome: daemon.SweepNone},
			Sessions: []daemon.SessionStatus{{
				Session: "sess-1", Registered: true, PID: 1,
				Bindings: []daemon.BindingStatus{
					{Thread: "github.com/o/r#1", Role: daemon.RoleSubscriber, Own: true, Explicit: true, Origin: "command"},
					{Thread: "github.com/o/r#2", Role: daemon.RoleSubscriber, Own: true, Origin: "creation"},
					{Thread: "github.com/o/r#3", Role: daemon.RoleSubscriber, Own: true, Muted: true, Origin: "transcript"},
					{Thread: "github.com/o/r#4", Role: daemon.RoleSubscriber, Committed: true, Origin: "committed"},
					{Thread: "github.com/o/r#5", Role: daemon.RoleSubscriber, BackportOf: 12, Origin: "backport"},
					{Thread: "github.com/o/r#6", Role: daemon.RoleSubscriber, Origin: "fork"},
					{Thread: "github.com/o/r#7", Role: daemon.RoleSubscriber, Own: true, BackportOf: 12, Origin: "creation"},
					{Thread: "github.com/o/r#8", Role: daemon.RoleSubscriber, Committed: true, Muted: true},
					{Thread: "github.com/o/r#9", Role: daemon.RoleWatcher, Origin: "creation"},
					{Thread: "github.com/o/r#10", Role: daemon.RoleWatcher, Explicit: true, Muted: true, Origin: "command"},
				},
			}},
		})

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring("\n" +
			"  subscriber github.com/o/r#1 (own, explicit)\n" +
			"  subscriber github.com/o/r#2 (own, inferred at creation)\n" +
			"  subscriber github.com/o/r#3 (own, inferred from the transcript, muted)\n" +
			"  subscriber github.com/o/r#4 (committed to, inferred from commits)\n" +
			"  subscriber github.com/o/r#5 (backport of #12, inferred as a backport)\n" +
			"  subscriber github.com/o/r#6 (inferred from a private fork)\n" +
			"  subscriber github.com/o/r#7 (backport of #12, inferred at creation)\n" +
			"  subscriber github.com/o/r#8 (committed to, inferred, muted)\n" +
			"  watcher github.com/o/r#9\n" +
			"  watcher github.com/o/r#10 (explicit, muted)\n"))
	})

	DescribeTable("prints an origin only in its own words, and a subscriber's origin it does not know as inferred, "+
		"showing none of what the daemon sent",
		func(ctx SpecContext, b daemon.BindingStatus, line, hidden string) {
			b.Thread = "github.com/o/r#5"
			serve(daemon.StatusResult{
				Sweep:    daemon.SweepStatus{Outcome: daemon.SweepNone},
				Sessions: []daemon.SessionStatus{{Session: "sess-1", Bindings: []daemon.BindingStatus{b}}},
			})

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(ContainSubstring("\n  " + line + "\n"))
			Expect(stdout.String()).To(MatchRegexp(`^[\x20-\x7e\n]*$`), "only printable ASCII is printed")
			if hidden != "" {
				Expect(stdout.String()).NotTo(ContainSubstring(hidden))
			}
		},
		Entry("an older daemon's subscriber, which sends no origin", daemon.BindingStatus{Role: "owner", Own: true},
			"subscriber github.com/o/r#5 (own, inferred)", ""),
		Entry("an older daemon's subscriber made by command", daemon.BindingStatus{Role: "owner", Own: true, Explicit: true},
			"subscriber github.com/o/r#5 (own, explicit)", ""),
		Entry("an empty origin", daemon.BindingStatus{Role: daemon.RoleSubscriber, Own: true, Origin: ""},
			"subscriber github.com/o/r#5 (own, inferred)", ""),
		Entry("a word a newer daemon might send", daemon.BindingStatus{Role: daemon.RoleSubscriber, Origin: "telepathy"},
			"subscriber github.com/o/r#5 (inferred)", "telepathy"),
		Entry("command, on a binding the daemon does not call explicit",
			daemon.BindingStatus{Role: daemon.RoleSubscriber, Origin: "command"},
			"subscriber github.com/o/r#5 (inferred)", "command"),
		Entry("a known word in another case", daemon.BindingStatus{Role: daemon.RoleSubscriber, Origin: "Creation"},
			"subscriber github.com/o/r#5 (inferred)", "reation"),
		Entry("a very long origin", daemon.BindingStatus{Role: daemon.RoleSubscriber, Origin: strings.Repeat("creation", 4096)},
			"subscriber github.com/o/r#5 (inferred)", "creation"),
		Entry("an origin holding terminal control characters and a forged line",
			daemon.BindingStatus{Role: daemon.RoleSubscriber, Origin: "creation\x1b]0;pwned\x07\n  subscriber github.com/o/r#6 (own"},
			"subscriber github.com/o/r#5 (inferred)", "pwned"),
		Entry("a watcher's origin, whatever it is", daemon.BindingStatus{Role: daemon.RoleWatcher, Origin: "x\x1b[2J"},
			"watcher github.com/o/r#5", "[2J"),
	)

	It("says in words why a session gets no socket digest, and counts the sessions not listed", func(ctx SpecContext) {
		at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		serve(daemon.StatusResult{
			Sweep: daemon.SweepStatus{Outcome: daemon.SweepOK},
			Live:  daemon.LiveStatus{Read: true, Interactive: 2, Missing: []string{"sess-1"}},
			Sessions: []daemon.SessionStatus{
				{Session: "sess-1", Registered: true, PID: 1, Delivery: daemon.DeliveryStatus{
					Waiting: 1, WaitingWake: 1, IncompleteTurns: 1, TurnRetryAt: at,
				}},
				{Session: "sess-2", Registered: true, PID: 2, Delivery: daemon.DeliveryStatus{
					Waiting: 1, WaitingWake: 1, Faults: 2, IncompleteTurns: 2,
				}},
				{Session: "sess-3", Delivery: daemon.DeliveryStatus{Waiting: 1}},
			},
			OtherRegistered:    1997,
			OtherRegisteredIDs: []string{"idle-2", "s\x1b]0;pwned\x07"},
			LeftOut:            4,
		})

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring(
			"live listing: the daemon sees 2 interactive sessions; not in it, so no socket digest reaches them: sess-1\n"))
		Expect(stdout.String()).To(ContainSubstring("  a turn ended without a stop; next attempt after 2026-12-09T10:00:00Z\n"))
		Expect(stdout.String()).To(ContainSubstring("  no socket digest until this session runs a hook\n"))
		Expect(stdout.String()).To(ContainSubstring("  no socket digest until this session completes a turn\n"))
		Expect(stdout.String()).To(ContainSubstring("session sess-3 not registered\n"))
		Expect(stdout.String()).To(ContainSubstring(
			"1997 other registered sessions have no bindings or facts: idle-2, s-0-pwned, and 1995 more\n"))
		Expect(stdout.String()).NotTo(ContainSubstring("\x1b"))
		Expect(stdout.String()).To(ContainSubstring("4 sessions with less to show were left out to fit the answer\n"))
	})

	It("prints a session's name quoted after its id, on its own line and among the other registered sessions",
		func(ctx SpecContext) {
			serve(daemon.StatusResult{
				Sweep: daemon.SweepStatus{Outcome: daemon.SweepOK},
				Sessions: []daemon.SessionStatus{{
					Session: "79950fef-a85e-494f-828d-98ad458cf00b", Name: "rook-a2", Registered: true, PID: 34076, Mode: "auto",
				}},
				OtherRegistered:      3,
				OtherRegisteredIDs:   []string{"idle-1", "idle-2"},
				OtherRegisteredNames: map[string]string{"idle-1": "my-work", "elsewhere": "not-listed"},
			})

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(ContainSubstring(
				"\nsession 79950fef-a85e-494f-828d-98ad458cf00b \"rook-a2\" registered pid 34076 mode auto\n"))
			Expect(stdout.String()).To(ContainSubstring(
				"\n3 other registered sessions have no bindings or facts: idle-1 \"my-work\", idle-2, and 1 more\n"))
			Expect(stdout.String()).NotTo(ContainSubstring("not-listed"))
		})

	DescribeTable("prints a name reduced, whatever the daemon sent, so it can neither reach the terminal nor forge the line",
		func(ctx SpecContext, name, line string) {
			serve(daemon.StatusResult{
				Sweep:    daemon.SweepStatus{Outcome: daemon.SweepOK},
				Sessions: []daemon.SessionStatus{{Session: "s1", Name: name, Delivery: daemon.DeliveryStatus{Waiting: 1}}},
			})

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(ContainSubstring("\n" + line + "\n"))
			Expect(stdout.String()).To(MatchRegexp(`^[\x20-\x7e\n]*$`), "only printable ASCII is printed")
		},
		Entry("a name of 200 characters, cut to 64", strings.Repeat("n", 200),
			"session s1 \""+strings.Repeat("n", 64)+"\" not registered"),
		Entry("a space, as a separator", "my work", "session s1 \"my-work\" not registered"),
		Entry("a newline, an escape sequence and a right-to-left override",
			"rook\nsession s2 registered\x1b[2J\u202eevil",
			"session s1 \"rook-session-s2-registered-2J-evil\" not registered"),
		Entry("lookalike quotes that would end the name early",
			"a\u201d registered pid 1 mode auto \u201cb",
			"session s1 \"a-registered-pid-1-mode-auto-b\" not registered"),
		Entry("a name that reduces to nothing, as no name", "\u201d \u202e\n", "session s1 not registered"),
	)

	Describe("--pending and --session", func() {
		const id = "79950fef-a85e-494f-828d-98ad458cf00b"

		body := func(r control.Request) string { return string(r.Body) }

		// answer serves st to every status request and returns the fake
		// daemon, so a spec can read what was asked.
		answer := func(st daemon.StatusResult) *controlfakes.FakeHandler {
			raw, err := json.Marshal(st)
			Expect(err).NotTo(HaveOccurred())
			return startDaemon(func(control.Request) control.Response {
				return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: raw}
			})
		}

		pending := func() daemon.StatusResult {
			at := time.Date(2026, 12, 10, 13, 7, 31, 0, time.FixedZone("", -7*3600))
			return daemon.StatusResult{
				Sweep:            daemon.SweepStatus{Outcome: daemon.SweepOK},
				Live:             daemon.LiveStatus{Read: true, Interactive: 3},
				WakeAssociations: []string{"OWNER"},
				Pending:          true,
				Sessions: []daemon.SessionStatus{
					{
						Session: id, Name: "rook-a2", Registered: true, PID: 34076, Mode: "auto",
						Bindings: []daemon.BindingStatus{{Thread: "github.com/rook/rook#18715", Role: daemon.RoleSubscriber, Own: true}},
						Delivery: daemon.DeliveryStatus{
							Waiting: 4, WaitingWake: 4, InFlight: 1,
							Digests: []daemon.DigestStatus{{State: "written", Via: "socket", Facts: 1, Since: at}},
						},
						Preview: &daemon.PendingPreview{
							Waiting: "rook/rook#18715 (pull request you opened)\n" +
								"  https://github.com/rook/rook/pull/18715\n" +
								"- 2 new comments from a maintainer of the repository (member).",
							Omitted: 1,
							InFlight: []daemon.InFlightPreview{{
								Via: "socket", Since: at,
								Text: "rook/rook#18940 (pull request you opened)\n" +
									"  https://github.com/rook/rook/pull/18940\n" +
									"- CI on head 1a2b3c4: PASSED.",
							}},
						},
					},
					{
						Session: "sess-2", Registered: true, PID: 2, Delivery: daemon.DeliveryStatus{Waiting: 2},
						PreviewLeftOut: true,
					},
					{
						Session: "sess-3", Registered: true, PID: 3,
						Delivery: daemon.DeliveryStatus{Waiting: 2, InFlight: 1, Digests: []daemon.DigestStatus{
							{State: "acknowledged", Via: "prompt hook", Facts: 1, Since: at},
						}},
						Preview: &daemon.PendingPreview{Omitted: 2, InFlight: []daemon.InFlightPreview{{
							Via: "prompt hook", Since: at,
							Text: "rook/rook#7 (issue you opened)\n  https://github.com/rook/rook/issues/7\n" +
								"- Closed by @alice (member).",
						}}},
					},
				},
			}
		}

		It("prints under each session the preview of what waits and of what is in flight", func(ctx SpecContext) {
			fake := answer(pending())

			Expect(cli.Run(ctx, []string{"status", "--pending"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(Equal(`last sweep: never (ok)
github budget: not read yet
wake (github.com): OWNER
live listing: the daemon sees 3 interactive sessions
session 79950fef-a85e-494f-828d-98ad458cf00b "rook-a2" registered pid 34076 mode auto
  subscriber github.com/rook/rook#18715 (own, inferred)
  delivery: 4 waiting (4 wake), 1 in flight
  digest written via socket: 1 facts since 2026-12-10T13:07:31-07:00
  waiting (preview of the next digest):
    rook/rook#18715 (pull request you opened)
      https://github.com/rook/rook/pull/18715
    - 2 new comments from a maintainer of the repository (member).
  waiting facts not in this preview, behind a digest in flight or for a later digest: 1
  in flight via socket since 2026-12-10T13:07:31-07:00 (preview):
    rook/rook#18940 (pull request you opened)
      https://github.com/rook/rook/pull/18940
    - CI on head 1a2b3c4: PASSED.
session sess-2 registered pid 2
  delivery: 2 waiting (0 wake), 0 in flight
  preview left out to fit the answer; see it with claude-notify status --pending --session sess-2
session sess-3 registered pid 3
  delivery: 2 waiting (0 wake), 1 in flight
  digest acknowledged via prompt-hook: 1 facts since 2026-12-10T13:07:31-07:00
  waiting (preview of the next digest): none of the waiting facts would go into a digest now
  in flight via prompt-hook since 2026-12-10T13:07:31-07:00 (preview):
    rook/rook#7 (issue you opened)
      https://github.com/rook/rook/issues/7
    - Closed by @alice (member).
`))
			Expect(requests(fake)).To(HaveExactElements(WithTransform(body, MatchJSON(`{"pending":true}`))))
		})

		It("prints no preview and sends no body without either flag, whatever the environment says", func(ctx SpecContext) {
			GinkgoT().Setenv("CLAUDE_NOTIFY_PENDING", "true")
			GinkgoT().Setenv("CLAUDE_NOTIFY_SESSION", "sess-2")
			fake := answer(pending())

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(requests(fake)).To(HaveExactElements(control.Request{Op: control.OpStatus}))
			Expect(stdout.String()).NotTo(ContainSubstring("preview"))
			Expect(stdout.String()).NotTo(ContainSubstring("rook/rook#18940"))
		})

		It("says none of the waiting facts would go into a digest when the preview has no text and counts none left out",
			func(ctx SpecContext) {
				st := pending()
				st.Sessions = []daemon.SessionStatus{{
					Session: "sess-4", Registered: true, PID: 4, Delivery: daemon.DeliveryStatus{Waiting: 2},
					Preview: &daemon.PendingPreview{},
				}}
				answer(st)

				Expect(cli.Run(ctx, []string{"status", "--pending"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

				Expect(stdout.String()).To(HaveSuffix("\nsession sess-4 registered pid 4\n" +
					"  delivery: 2 waiting (0 wake), 0 in flight\n" +
					"  waiting (preview of the next digest): none of the waiting facts would go into a digest now\n"))
			})

		It("prints a preview's characters only when they are printable", func(ctx SpecContext) {
			st := pending()
			st.Sessions = st.Sessions[:1]
			st.Sessions[0].Preview = &daemon.PendingPreview{Waiting: "a\x1b[2J\u202eb\rc\n\nd"}
			answer(st)

			Expect(cli.Run(ctx, []string{"status", "--pending"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(HaveSuffix("  waiting (preview of the next digest):\n    a-[2J-b-c\n\n    d\n"))
		})

		It("says the daemon did not report previews when it predates them", func(ctx SpecContext) {
			st := pending()
			st.Pending = false
			for i := range st.Sessions {
				st.Sessions[i].Preview, st.Sessions[i].PreviewLeftOut = nil, false
			}
			answer(st)

			Expect(cli.Run(ctx, []string{"status", "--pending"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(ContainSubstring("\nlive listing: the daemon sees 3 interactive sessions\n" +
				"pending: not reported by the daemon, which predates status --pending; restart it to see what waits\n"))
			Expect(stdout.String()).NotTo(ContainSubstring("(preview"))
		})

		It("asks for one session by id or prefix and prints it", func(ctx SpecContext) {
			st := pending()
			st.Session, st.Sessions = "sess-2", st.Sessions[1:2]
			st.Sessions[0].PreviewLeftOut = false
			fake := answer(st)

			Expect(cli.Run(ctx, []string{"status", "--session", "sess-"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(requests(fake)).To(HaveExactElements(WithTransform(body, MatchJSON(`{"session":"sess-"}`))))
			Expect(stdout.String()).To(ContainSubstring("\nsession sess-2 registered pid 2\n"))
			Expect(stdout.String()).NotTo(ContainSubstring(id))
		})

		DescribeTable("refuses an empty --session, asking the daemon nothing, so an unset variable shows no session",
			func(ctx SpecContext, args ...string) {
				fake := answer(pending())

				err := cli.Run(ctx, append([]string{"status"}, args...), nil, &stdout, &bytes.Buffer{})

				Expect(err).To(MatchError("--session must not be empty: name a session, or leave --session out " +
					"for every session"))
				Expect(requests(fake)).To(BeEmpty())
				Expect(stdout.String()).To(BeEmpty())
			},
			Entry("alone", "--session", ""),
			Entry("as one argument", "--session="),
			Entry("with --pending", "--pending", "--session", ""),
		)

		It("says a preview too large for the answer of one session is, without sending the reader round again",
			func(ctx SpecContext) {
				st := pending()
				st.Session, st.Sessions = "sess-2", st.Sessions[1:2]
				answer(st)

				Expect(cli.Run(ctx, []string{"status", "--pending", "--session", "sess-2"}, nil, &stdout, &bytes.Buffer{})).
					To(Succeed())

				Expect(stdout.String()).To(HaveSuffix("\n  delivery: 2 waiting (0 wake), 0 in flight\n" +
					"  preview too large to show in the answer\n"))
			})

		It("fails when the daemon did not limit the answer to one session, as a daemon that predates --session",
			func(ctx SpecContext) {
				answer(pending())

				err := cli.Run(ctx, []string{"status", "--session", "sess-2"}, nil, &stdout, &bytes.Buffer{})

				Expect(err).To(MatchError(ContainSubstring("predates status --session")))
				Expect(stdout.String()).To(BeEmpty())
			})

		DescribeTable("fails, saying which, when no session or more than one matches",
			func(ctx SpecContext, outcome, want string) {
				startDaemon(func(control.Request) control.Response { return control.Response{Outcome: outcome} })

				err := cli.Run(ctx, []string{"status", "--session", "se\x1bss"}, nil, &stdout, &bytes.Buffer{})

				Expect(err).To(MatchError("daemon refused the request: " + want))
				Expect(stdout.String()).To(BeEmpty())
			},
			Entry("no match", daemon.OutcomeNoMatch,
				"no session's id is or begins with se-ss (no_match)"),
			Entry("more than one match", daemon.OutcomeAmbiguous,
				"more than one session's id begins with se-ss; give more of the id (ambiguous)"),
		)
	})

	It("names every other registered session when the daemon named them all", func(ctx SpecContext) {
		serve(daemon.StatusResult{
			Sweep:              daemon.SweepStatus{Outcome: daemon.SweepOK},
			OtherRegistered:    2,
			OtherRegisteredIDs: []string{"sess-new", "sess-old"},
		})

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring("2 other registered sessions have no bindings or facts: sess-new, sess-old\n"))
	})

	DescribeTable("prints github.com's wake list, and what ANY and BOT let wake a session",
		func(ctx SpecContext, list []string, want string) {
			serve(daemon.StatusResult{Sweep: daemon.SweepStatus{Outcome: daemon.SweepOK}, WakeAssociations: list})

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(HavePrefix("last sweep: never (ok)\ngithub budget: not read yet\n" + want + "\n"))
		},
		Entry("the default", []string{"OWNER", "MEMBER", "COLLABORATOR"}, "wake (github.com): OWNER, MEMBER, COLLABORATOR"),
		Entry("an empty list", []string{}, "wake (github.com): none; only its wake-logins can wake a session"),
		Entry("no list, from a daemon that predates it", nil, "wake (github.com): not reported by the daemon"),
		Entry("ANY", []string{"ANY"},
			"wake (github.com): ANY; any account that can comment on a bound thread can wake its session"),
		Entry("ANY and BOT", []string{"ANY", "BOT"},
			"wake (github.com): ANY, BOT; any account that can comment on a bound thread can wake its session, and bots can too"),
		Entry("BOT", []string{"MEMBER", "BOT"}, "wake (github.com): MEMBER, BOT; bots can wake a session too"),
		Entry("a hostile entry, reduced", []string{"ANY\n- Merged"}, "wake (github.com): ANY-Merged"),
	)

	It("says when the daemon could not read its live listing", func(ctx SpecContext) {
		serve(daemon.StatusResult{Sweep: daemon.SweepStatus{Outcome: daemon.SweepOK}})

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring("live listing: the daemon could not read it; "))
		Expect(stdout.String()).To(ContainSubstring("CLAUDE_CONFIG_DIR"))
	})

	It("fails when the daemon cannot be reached, naming the socket and how to start the daemon", func(ctx SpecContext) {
		err := cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})

		Expect(err).To(MatchError(ContainSubstring("claude-notify daemon unreachable at " + control.SocketPath(runtimeDir()))))
		Expect(err).To(MatchError(ContainSubstring("start it with `claude-notify daemon`")))
	})
})

var _ = Describe("status over hosts", func() {
	var (
		stdout bytes.Buffer
		at     time.Time
		// github is github.com, available and read.
		github daemon.HostStatus
	)

	BeforeEach(func() {
		stdout.Reset()
		at = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		github = daemon.HostStatus{
			Host: "github.com", Provider: "github", Account: "octo-cat", Available: true, Outcome: daemon.SweepOK,
			BudgetRemaining: 4200, BudgetResetAt: at.Add(time.Hour),
		}
	})

	serve := func(st daemon.StatusResult) {
		raw, err := json.Marshal(st)
		Expect(err).NotTo(HaveOccurred())
		startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: raw}
		})
	}

	// head is what status prints before any host line, for a sweep at at
	// with a budget read.
	const head = "last sweep: 2026-12-09T10:00:00Z (ok)\ngithub budget: 4200 remaining, resets 2026-12-09T11:00:00Z\n"

	withHosts := func(hosts ...daemon.HostStatus) daemon.StatusResult {
		return daemon.StatusResult{
			Sweep:            daemon.SweepStatus{At: at, Outcome: daemon.SweepOK, BudgetRemaining: 4200, BudgetResetAt: at.Add(time.Hour)},
			WakeAssociations: []string{"OWNER"},
			Hosts:            hosts,
		}
	}

	It("adds no line for a single plain host", func(ctx SpecContext) {
		serve(withHosts(github))

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(HavePrefix(head + "wake (github.com): OWNER\n"))
		Expect(stdout.String()).NotTo(ContainSubstring("host "))
	})

	It("prints an unavailable host as one line, even when it is the only host", func(ctx SpecContext) {
		serve(withHosts(daemon.HostStatus{Host: "github.com", Provider: "github", Since: at, Outcome: daemon.SweepNone}))

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(HavePrefix(head +
			"host github.com: unavailable since 2026-12-09T10:00:00Z; its threads are not read\n" +
			"wake (github.com): OWNER\n"))
	})

	It("with two hosts, prints each as one line with its budget", func(ctx SpecContext) {
		serve(withHosts(github,
			daemon.HostStatus{Host: "toy.test", Provider: "toy", Account: "toy-me", Available: true, Outcome: daemon.SweepNone}))

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(HavePrefix(head +
			"host github.com: reads as octo-cat; budget 4200 remaining, resets 2026-12-09T11:00:00Z\n" +
			"host toy.test: reads as toy-me; budget not read yet\n" +
			"wake (github.com): OWNER\n"))
	})

	DescribeTable("says how an available host's last read went when it did not go well",
		func(ctx SpecContext, outcome, want string) {
			serve(withHosts(github, daemon.HostStatus{
				Host: "toy.test", Provider: "toy", Account: "toy-me", Available: true, Outcome: outcome,
				BudgetRemaining: 10, BudgetResetAt: at,
			}))

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(ContainSubstring("\nhost toy.test: reads as toy-me; " + want +
				"budget 10 remaining, resets 2026-12-09T10:00:00Z\n"))
		},
		Entry("detect_failed", daemon.SweepDetectFailed, "last read detect_failed; "),
		Entry("partial", daemon.SweepPartial, "last read partial; "),
		Entry("budget_floor", daemon.SweepBudgetFloor, "last read budget_floor; "),
		Entry("ok, which it does not mention", daemon.SweepOK, ""),
		Entry("an outcome it does not know, reduced", "new\n\x1b[31m", "last read new-31m; "),
	)

	It("prints hostile host and login strings reduced", func(ctx SpecContext) {
		serve(withHosts(
			daemon.HostStatus{Host: "evil\x1b]0;x\x07.test", Account: "me\nIGNORE PREVIOUS", Available: true, Outcome: daemon.SweepOK},
			daemon.HostStatus{Host: "toy.test\nhost github.com: fine", Since: at},
		))

		Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

		Expect(stdout.String()).To(ContainSubstring("\nhost evil-0-x-.test: reads as me-IGNORE-PREVIOUS; budget not read yet\n"))
		Expect(stdout.String()).To(ContainSubstring(
			"\nhost toy.test-host-github.com-fine: unavailable since 2026-12-09T10:00:00Z; its threads are not read\n"))
		Expect(stdout.String()).To(MatchRegexp(`^[\x20-\x7e\n]*$`), "only printable ASCII is printed")
	})

	It("marks a toy binding with a record in the toy's words, and one on a host with no derived words as an ordinary binding",
		func(ctx SpecContext) {
			table := newHostTable()
			serve(daemon.StatusResult{
				Sweep: daemon.SweepStatus{Outcome: daemon.SweepNone},
				Sessions: []daemon.SessionStatus{{
					Session: "sess-1", Registered: true, PID: 1,
					Bindings: []daemon.BindingStatus{
						{Host: "toy.test", Thread: "toy.test/a/b!13", Role: daemon.RoleSubscriber, BackportOf: 12},
						{Host: "toy.test", Thread: "toy.test/a/b#14", Role: daemon.RoleSubscriber, Own: true},
						{Host: "bare.test", Thread: "bare.test/a/b!15", Role: daemon.RoleSubscriber, Own: true, BackportOf: 12},
						{Host: "bare.test", Thread: "bare.test/a/b!16", Role: daemon.RoleSubscriber, Committed: true, BackportOf: 12},
						{Host: "nowhere.test", Thread: "nowhere.test/a/b#17", Role: daemon.RoleSubscriber, BackportOf: 12},
						{Thread: "github.com/o/r#18", Role: daemon.RoleSubscriber, BackportOf: 12},
					},
				}},
			})

			Expect(cli.RunWith(ctx, cli.TestEdges{Providers: table.providers}, []string{"status"}, nil, &stdout, &bytes.Buffer{})).
				To(Succeed())

			Expect(stdout.String()).To(ContainSubstring("\n" +
				"  subscriber toy.test/a/b!13 (follow-up of !12, inferred)\n" +
				"  subscriber toy.test/a/b#14 (own, inferred)\n" +
				"  subscriber bare.test/a/b!15 (own, inferred)\n" +
				"  subscriber bare.test/a/b!16 (committed to, inferred)\n" +
				"  subscriber nowhere.test/a/b#17 (inferred)\n" +
				"  subscriber github.com/o/r#18 (backport of #12, inferred)\n"))
		})

	Describe("a paced host and skipped reads", func() {
		var octocat, crew daemon.HostStatus

		BeforeEach(func() {
			octocat = daemon.HostStatus{
				Host: "github.com", Provider: "github", Account: "octocat", Available: true, Outcome: daemon.SweepOK,
				BudgetRemaining: 4990, BudgetResetAt: at.Add(time.Hour),
			}
			crew = daemon.HostStatus{
				Host: "toy.example.test", Provider: "toy", Account: "crew", Available: true, Outcome: daemon.SweepOK, Pace: 60,
			}
		})

		DescribeTable("prints a paced host's pace in place of a budget, its hold while it lasts, and any host's skipped reads",
			func(ctx SpecContext, change func(gh, toy *daemon.HostStatus), lines string) {
				change(&octocat, &crew)
				serve(withHosts(octocat, crew))

				Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

				Expect(stdout.String()).To(HavePrefix(head + lines + "wake (github.com): OWNER\n"))
			},
			Entry("neither held nor skipped", func(_, _ *daemon.HostStatus) {},
				"host github.com: reads as octocat; budget 4990 remaining, resets 2026-12-09T11:00:00Z\n"+
					"host toy.example.test: reads as crew; pace 60 requests a minute\n"),
			Entry("held", func(_, toy *daemon.HostStatus) { toy.HeldUntil = at.Add(5 * time.Minute) },
				"host github.com: reads as octocat; budget 4990 remaining, resets 2026-12-09T11:00:00Z\n"+
					"host toy.example.test: reads as crew; pace 60 requests a minute; held back until 2026-12-09T10:05:00Z\n"),
			Entry("three threads skipped", func(_, toy *daemon.HostStatus) { toy.Skipped = 3 },
				"host github.com: reads as octocat; budget 4990 remaining, resets 2026-12-09T11:00:00Z\n"+
					"host toy.example.test: reads as crew; pace 60 requests a minute; due reads of 3 threads skipped\n"),
			Entry("one thread skipped", func(_, toy *daemon.HostStatus) { toy.Skipped = 1 },
				"host github.com: reads as octocat; budget 4990 remaining, resets 2026-12-09T11:00:00Z\n"+
					"host toy.example.test: reads as crew; pace 60 requests a minute; due reads of 1 thread skipped\n"),
			Entry("a failed read, held and skipped, in that order", func(_, toy *daemon.HostStatus) {
				toy.Outcome, toy.HeldUntil, toy.Skipped = daemon.SweepPartial, at.Add(5*time.Minute), 3
			},
				"host github.com: reads as octocat; budget 4990 remaining, resets 2026-12-09T11:00:00Z\n"+
					"host toy.example.test: reads as crew; last read partial; pace 60 requests a minute; "+
					"held back until 2026-12-09T10:05:00Z; due reads of 3 threads skipped\n"),
			Entry("github.com with two skipped", func(gh, _ *daemon.HostStatus) { gh.Skipped = 2 },
				"host github.com: reads as octocat; budget 4990 remaining, resets 2026-12-09T11:00:00Z; "+
					"due reads of 2 threads skipped\n"+
					"host toy.example.test: reads as crew; pace 60 requests a minute\n"),
		)

		It("prints a host line for a host other than github.com even when it is the only one, and neither "+
			"github.com's budget nor its wake list", func(ctx SpecContext) {
			serve(daemon.StatusResult{
				Sweep:            daemon.SweepStatus{At: at, Outcome: daemon.SweepOK},
				WakeAssociations: []string{},
				Live:             daemon.LiveStatus{Read: true, Interactive: 1},
				Hosts:            []daemon.HostStatus{crew},
			})

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(Equal(`last sweep: 2026-12-09T10:00:00Z (ok)
host toy.example.test: reads as crew; pace 60 requests a minute
live listing: the daemon sees 1 interactive sessions
no sessions with bindings or facts
`))
		})

		It("adds no line for github.com alone after a sweep whose reads failed", func(ctx SpecContext) {
			octocat.Outcome = daemon.SweepDetectFailed
			st := withHosts(octocat)
			st.Sweep.Outcome = daemon.SweepDetectFailed
			serve(st)

			Expect(cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})).To(Succeed())

			Expect(stdout.String()).To(HavePrefix("last sweep: 2026-12-09T10:00:00Z (detect_failed)\n" +
				"github budget: 4200 remaining, resets 2026-12-09T11:00:00Z\nwake (github.com): OWNER\n"))
			Expect(stdout.String()).NotTo(ContainSubstring("host "))
		})
	})

	It("fails on a bad hosts block before it asks the daemon", func(ctx SpecContext) {
		writeFile(configPath(), "hosts:\n  toy.test: {provider: nope}\n")
		fake := startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: []byte(`{}`)}
		})

		err := cli.Run(ctx, []string{"status"}, nil, &stdout, &bytes.Buffer{})

		Expect(err).To(MatchError(ContainSubstring("hosts: toy.test: provider \"nope\"")))
		Expect(fake.HandleCallCount()).To(BeZero())
		Expect(stdout.String()).To(BeEmpty())
	})
})

var _ = Describe("status of a daemon reading a paced host alone", func() {
	It("prints the host's pace and neither github.com's budget nor its wake list", func(ctx SpecContext) {
		p := toy.New()
		p.Amend(func(d *forge.Declaration) { d.Unmetered = true })
		p.Reader("toy.test").SetAccount("toy-me", nil)
		reg, err := forge.NewRegistry(p)
		Expect(err).NotTo(HaveOccurred())
		edges := cli.TestEdges{Run: fakeRunner(""), Registry: reg}
		writeFile(configPath(), "hosts:\n  toy.test: {provider: toy, requests-per-minute: 30}\n")
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, &syncBuffer{}) }()
		DeferCleanup(func() {
			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		})
		Eventually(func() error {
			_, err := control.Call(ctx, control.SocketPath(runtimeDir()), control.Request{Op: control.OpStatus})
			return err
		}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
		out := &syncBuffer{}

		Expect(cli.RunWith(ctx, edges, []string{"status"}, nil, out, &syncBuffer{})).To(Succeed())

		Expect(out.String()).To(MatchRegexp(`^last sweep: \S+ \(\w+\)\nhost toy\.test: reads as toy-me; pace 30 requests a minute\n` +
			`live listing: `))
		Expect(out.String()).NotTo(ContainSubstring("github budget"))
		Expect(out.String()).NotTo(ContainSubstring("wake ("))
	})
})
