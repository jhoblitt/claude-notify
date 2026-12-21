package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/deliver/deliverfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("the core over GitHub and the toy side by side, through the real daemon, deliverer, policy and registry",
	func() {
		const (
			sidA       = "aaaaaaaa-0000-4000-8000-000000000001"
			sidB       = "bbbbbbbb-0000-4000-8000-000000000002"
			toyHost    = "toy.test"
			toyAccount = "toy-me"
			ghAccount  = "octo-cat"
			harbor     = "fleet/east/harbor"
		)

		var (
			clock    *specClock
			t0       time.Time
			p        *toy.Provider
			tr       *toy.Reader
			gh       *daemonfakes.FakeForge
			ghPR     gitHubThread
			ghMore   []gitHubThread
			store    *registry.Store
			stateDir string
			logs     *syncBuffer
			sender   *deliverfakes.FakeSender
			links    map[string][]lookup.Reference
			reflog   *daemonfakes.FakeReflog
			regs     []session.Registration
			inferCap int
			pol      *policy.Policy
			d        *daemon.Daemon
			edges    cli.TestEdges
			// skipper is a captain and swab a deckhand, in the toy's standings.
			skipper, swab forge.Actor
		)

		at := func(path, space string, n int) forge.ThreadRef {
			return forge.ThreadRef{Host: toyHost, Repo: path, Space: space, Number: n}
		}
		ticket := func(n int) forge.ThreadRef { return at(harbor, "issue", n) }
		proposal := func(n int) forge.ThreadRef { return at(harbor, "change", n) }
		node := func(t forge.ThreadRef) string { return fmt.Sprintf("%s/%s/%d", t.Repo, t.Space, t.Number) }
		repoID := func(path string) string { return "R_" + path[strings.LastIndex(path, "/")+1:] }
		head := func(n int) string { return strings.Repeat(fmt.Sprintf("%x", n%16), 40) }
		// detection is t as the toy reports it: open and last updated at t0;
		// a ticket bare, a proposal with a head whose rollup is calm.
		detection := func(t forge.ThreadRef, own bool) forge.Detection {
			d := forge.Detection{
				Ref: t, NodeID: node(t), RepoID: repoID(t.Repo), Kind: forge.Issue, State: "active", UpdatedAt: t0,
				ViewerIsAuthor: own,
			}
			if t.Space == "change" {
				d.Kind, d.HeadOID, d.Rollup = forge.Change, head(t.Number), "CALM"
			}
			return d
		}
		// put has the toy report d with content c and, for a proposal, the
		// checks given on its head, or one that arrived.
		put := func(d forge.Detection, c forge.Content, checks ...forge.Check) {
			if c.Totals == nil {
				c.Totals = map[forge.ItemKind]int{}
			}
			tr.Put(d, c)
			if d.HeadOID != "" {
				if checks == nil {
					checks = []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}}
				}
				tr.PutChecks(d.NodeID, forge.HeadChecks{HeadOID: d.HeadOID, Checks: checks})
			}
		}
		// bind binds session as the explicit subscriber to t, as the toy
		// reports it.
		bind := func(t forge.ThreadRef, session string, own bool) {
			GinkgoHelper()
			det := detection(t, own)
			Expect(store.Bind(registry.Binding{
				Thread: t, NodeID: det.NodeID, RepoID: det.RepoID, Kind: det.Kind, Own: own,
				Session: session, Role: registry.Subscriber, Origin: registry.OriginCommand,
			})).To(Succeed())
		}
		bindGitHub := func() {
			GinkgoHelper()
			Expect(store.Bind(registry.Binding{
				Thread: ghPR.det.Ref, NodeID: ghPR.det.NodeID, RepoID: ghPR.det.RepoID, Kind: forge.Change, Own: true,
				Session: sidA, Role: registry.Subscriber, Origin: registry.OriginCommand,
			})).To(Succeed())
		}
		// note is an item the toy calls a note, made minutes after t0.
		note := func(id string, by forge.Actor, minutes int) forge.Item {
			return forge.Item{ID: id, Kind: forge.Comment, Actor: by, CreatedAt: t0.Add(time.Duration(minutes) * time.Minute)}
		}
		// changed is t as the toy reports it, updated minutes after t0.
		changed := func(t forge.ThreadRef, minutes int) forge.Detection {
			det := detection(t, true)
			det.UpdatedAt = t0.Add(time.Duration(minutes) * time.Minute)
			return det
		}
		bindingOf := func(t forge.ThreadRef) registry.Binding {
			GinkgoHelper()
			bs := store.Bindings()
			i := slices.IndexFunc(bs, func(b registry.Binding) bool { return b.Thread == t })
			Expect(i).NotTo(BeNumerically("<", 0), "%s is not bound", t)
			return bs[i]
		}
		bound := func() []forge.ThreadRef {
			var out []forge.ThreadRef
			for _, b := range store.Bindings() {
				out = append(out, b.Thread)
			}
			return out
		}

		BeforeEach(func() {
			clock = &specClock{now: time.Date(2026, 12, 9, 18, 41, 0, 0, time.UTC)}
			t0 = clock.Now().Add(-time.Hour)
			skipper = forge.Actor{Login: "skipper", Standing: "captain"}
			swab = forge.Actor{Login: "swab", Standing: "deckhand"}
			p = toy.New()
			tr = p.Reader(toyHost)
			ghPR = gitHubThread{
				det: forge.Detection{
					Ref:    forge.ThreadRef{Host: "github.com", Repo: "octo/harbor", Number: 3},
					NodeID: "PR_kwDOharbor3", RepoID: "R_kgDOharbor", Kind: forge.Change, State: "OPEN", UpdatedAt: t0,
					HeadOID: head(3), Rollup: "SUCCESS", ViewerIsAuthor: true,
				},
				content: forge.Content{Totals: map[forge.ItemKind]int{}},
				checks: forge.HeadChecks{HeadOID: head(3), Checks: []forge.Check{
					{Name: "build", Status: "COMPLETED", Conclusion: "SUCCESS"},
				}},
			}
			ghMore = nil
			gh = gitHubReader(ghAccount, func() []gitHubThread { return append([]gitHubThread{ghPR}, ghMore...) })
			stateDir = filepath.Join(home, "state", "claude-notify")
			var err error
			store, _, err = registry.Open(stateDir)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { Expect(store.Close()).To(Succeed()) })
			logs = &syncBuffer{}
			sender = &deliverfakes.FakeSender{}
			links = nil
			reflog = &daemonfakes.FakeReflog{}
			reflog.MadeHereReturns(false, nil)
			regs = []session.Registration{
				{ID: sidA, PID: 101, Socket: "/run/cc-socks/101.sock", Cwd: "/work/a", RegisteredAt: t0},
				{ID: sidB, PID: 102, Socket: "/run/cc-socks/102.sock", Cwd: "/work/b", RegisteredAt: t0.Add(time.Minute)},
			}
			inferCap = daemon.Defaults().MaxInferredPerSession
			edges = cli.TestEdges{Run: fakeRunner(""), HookDeadline: timeout, Providers: func() (*forge.Registry, []forge.Host) {
				reg, err := forge.NewRegistry(github.New(), p)
				Expect(err).NotTo(HaveOccurred())
				return reg, []forge.Host{
					{Name: "github.com", Provider: "github", Web: "https://github.com"},
					{Name: toyHost, Provider: "toy", Web: "https://" + toyHost},
				}
			}}
			GinkgoT().Setenv(cli.EnvSessionID, sidA)
		})

		// start serves the daemon over github.com, read through the GitHub
		// fake as ghAccount, and toy.test, read through tr as toyAccount, with
		// the policy the daemon command builds for them.
		start := func(ctx SpecContext) {
			GinkgoHelper()
			reg, table := edges.Providers()
			pol = policy.New(cli.PolicyHosts(reg, table), policy.Budgets{}, nil)
			pol.SetViewer("github.com", ghAccount)
			pol.SetViewer(toyHost, toyAccount)
			gp, ok := reg.Provider("github")
			Expect(ok).To(BeTrue())
			cfg := daemon.Defaults()
			cfg.InferEvery, cfg.MaxInferredPerSession = time.Nanosecond, inferCap
			lookups := &daemonfakes.FakeLookup{}
			lookups.LinkedCalls(func(context.Context) (map[string][]lookup.Reference, error) { return links, nil })
			d = rig{
				Hosts: []daemon.Host{
					{Name: "github.com", Provider: gp, Reader: gh, Account: ghAccount, Legacy: true},
					{Name: toyHost, Provider: p, Reader: tr, Account: toyAccount},
				},
				Policy: pol, Store: store, Sessions: regs, Sender: sender, Lookup: lookups, Reflog: reflog, Clock: clock,
				Logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})), Config: cfg,
			}.serve(ctx)
		}

		// sweep moves the clock on a minute and runs one cycle.
		sweep := func(ctx SpecContext) {
			GinkgoHelper()
			clock.advance(time.Minute)
			Expect(d.Cycle(ctx)).To(Succeed())
		}

		// hook runs the hook for event as session id with prompt, and returns
		// the context it prints, "" for none.
		hook := func(ctx SpecContext, event, id, prompt string) string {
			GinkgoHelper()
			in, err := json.Marshal(map[string]string{"session_id": id, "prompt": prompt})
			Expect(err).NotTo(HaveOccurred())
			out := &syncBuffer{}
			Expect(cli.RunWith(ctx, edges, []string{"hook", event}, bytes.NewReader(in), out, &syncBuffer{})).To(Succeed())
			if out.String() == "" {
				return ""
			}
			var printed struct {
				HookSpecificOutput struct{ AdditionalContext string }
			}
			Expect(json.Unmarshal([]byte(out.String()), &printed)).To(Succeed())
			return printed.HookSpecificOutput.AdditionalContext
		}
		// prompt is the digest the user-prompt-submit hook gives session id,
		// which the hook acknowledges; a stop then completes it.
		prompt := func(ctx SpecContext, id, text string) string {
			GinkgoHelper()
			return hook(ctx, deliver.EventPrompt, id, text)
		}
		stop := func(ctx SpecContext, id string) {
			GinkgoHelper()
			Expect(hook(ctx, deliver.EventStop, id, "")).To(BeEmpty())
		}
		status := func(ctx SpecContext) string {
			GinkgoHelper()
			out := &syncBuffer{}
			Expect(cli.RunWith(ctx, edges, []string{"status"}, nil, out, &syncBuffer{})).To(Succeed())
			return out.String()
		}
		bindingsFile := func() string { return filepath.Join(stateDir, "bindings.yaml") }

		It("Two subjects on toy.test with path fleet/east/harbor and number 5 are bound to one session as a subscriber: "+
			"an issue (space issue) and a change (space change). They have two bindings, two delivered records, "+
			"and two digest blocks.", func(ctx SpecContext) {
			put(detection(ticket(5), true), forge.Content{})
			put(detection(proposal(5), true), forge.Content{})
			start(ctx)

			for _, ref := range []string{"toy.test/fleet/east/harbor#5", "toy.test/fleet/east/harbor!5"} {
				Expect(cli.RunWith(ctx, edges, []string{"subscribe", ref}, nil, &syncBuffer{}, &syncBuffer{})).To(Succeed())
			}
			sweep(ctx)

			Expect(store.Bindings()).To(ConsistOf(
				SatisfyAll(HaveField("Thread", ticket(5)), HaveField("Session", sidA), HaveField("Role", registry.Subscriber),
					HaveField("Kind", forge.Issue)),
				SatisfyAll(HaveField("Thread", proposal(5)), HaveField("Session", sidA), HaveField("Role", registry.Subscriber),
					HaveField("Kind", forge.Change)),
			))
			issueRec, ok := store.Delivered(sidA, ticket(5))
			Expect(ok).To(BeTrue(), "the issue's delivered record")
			changeRec, ok := store.Delivered(sidA, proposal(5))
			Expect(ok).To(BeTrue(), "the change's delivered record")
			Expect(issueRec.HeadOID).To(BeEmpty())
			Expect(changeRec.HeadOID).To(Equal(head(5)))
			text := prompt(ctx, sidA, "go on")
			Expect(text).To(ContainSubstring("\n\nfleet/east/harbor#5 (ticket you opened)\n" +
				"  https://toy.test/fleet/east/harbor/-/tickets/5\n- Current level: ACTIVE.\n"))
			Expect(text).To(ContainSubstring("\n\nfleet/east/harbor!5 (proposal you opened)\n" +
				"  https://toy.test/fleet/east/harbor/-/proposals/5\n- Current level: ACTIVE."))
			Expect(strings.Count(text, "\n\nfleet/east/harbor")).To(Equal(2), "two blocks:\n%s", text)
		})

		It(`The state file holds "space":"issue" and "space":"change". The github.com binding beside them has no `+
			"space key.", func(ctx SpecContext) {
			for _, t := range []forge.ThreadRef{ticket(5), proposal(5)} {
				put(detection(t, true), forge.Content{})
				bind(t, sidA, true)
			}
			bindGitHub()
			start(ctx)

			sweep(ctx)

			state := filepath.Join(stateDir, "state.yaml")
			for file, list := range map[string]string{state: "delivered", bindingsFile(): "bindings"} {
				Expect(storedEntry(file, list, ticket(5))).To(ContainSubstring(
					`"thread":{"host":"toy.test","repo":"fleet/east/harbor","space":"issue","number":5}`), file)
				Expect(storedEntry(file, list, proposal(5))).To(ContainSubstring(
					`"thread":{"host":"toy.test","repo":"fleet/east/harbor","space":"change","number":5}`), file)
				Expect(storedEntry(file, list, ghPR.det.Ref)).To(ContainSubstring(
					`"thread":{"host":"github.com","repo":"octo/harbor","number":3}`), file)
			}
		})

		It("Across several sweeps the toy reader is never asked for Checks with the ticket's node id, and no line in "+
			"the ticket's block mentions CI, a head, a review or a review decision. The proposal's block carries its "+
			"CI, votes and decision in the toy's words (D13).", func(ctx SpecContext) {
			regs[0].Mode = deliver.ModeBypass
			// The toy reports a head and a rollup on the ticket too, and has
			// checks for it: its kind, which has no head, is all that keeps
			// them from being read.
			headed := func(det forge.Detection, rollup string) forge.Detection {
				det.HeadOID, det.Rollup = head(5), rollup
				return det
			}
			for _, t := range []forge.ThreadRef{ticket(5), proposal(5)} {
				bind(t, sidA, true)
			}
			put(headed(detection(ticket(5), true), "CALM"), forge.Content{})
			put(detection(proposal(5), true), forge.Content{})
			start(ctx)
			sweep(ctx)
			put(headed(changed(ticket(5), 1), "STORM"), forge.Content{
				Items: []forge.Item{note("n1", skipper, 1)}, Totals: map[forge.ItemKind]int{forge.Comment: 1},
			}, forge.Check{Name: "voyage", Status: "DOCKED", Conclusion: "SUNK"})
			decided := changed(proposal(5), 2)
			decided.ReviewDecision, decided.Rollup = "CARRIED", "STORM"
			put(decided, forge.Content{
				Items: []forge.Item{{
					ID: "v1", Kind: forge.Review, Actor: skipper, ReviewState: "aye", CreatedAt: t0.Add(2 * time.Minute),
				}},
				Totals: map[forge.ItemKind]int{forge.Review: 1},
			}, forge.Check{Name: "voyage", Status: "DOCKED", Conclusion: "SUNK"})

			for range 3 {
				sweep(ctx)
			}

			var checks []string
			for _, c := range tr.Calls() {
				if strings.HasPrefix(c, "Checks:") {
					checks = append(checks, c)
				}
			}
			Expect(checks).NotTo(BeEmpty())
			Expect(checks).To(HaveEach(ContainSubstring(node(proposal(5)))))
			Expect(checks).NotTo(ContainElement(ContainSubstring(node(ticket(5)))))
			text := prompt(ctx, sidA, "go on")
			Expect(blockOf(text, "fleet/east/harbor#5 ")).To(Equal("fleet/east/harbor#5 (ticket you opened)\n" +
				"  https://toy.test/fleet/east/harbor/-/tickets/5\n" +
				"- Current level: ACTIVE.\n" +
				"- 1 new note from a crew member (captain)."))
			Expect(blockOf(text, "fleet/east/harbor#5 ")).NotTo(MatchRegexp(`CI|[Hh]ead|[Rr]eview|[Vv]ote|[Dd]ecision`))
			Expect(blockOf(text, "fleet/east/harbor!5 ")).To(Equal("fleet/east/harbor!5 (proposal you opened)\n" +
				"  https://toy.test/fleet/east/harbor/-/proposals/5\n" +
				"- Current level: ACTIVE. Review decision: CARRIED. CI on head 5555555: FAILED. 1 check failing so far.\n" +
				"- Review decision is now CARRIED.\n" +
				"- Vote by a crew member (captain): AYE.\n" +
				"- CI on head 5555555: FAILED. 1 check failing so far."))
		})

		It("A note by a captain on the issue wakes the session. A note by a deckhand is held. Both are described in "+
			"the toy's words. A state change to done on the change by a captain reads Finished by ....",
			func(ctx SpecContext) {
				for _, t := range []forge.ThreadRef{ticket(5), proposal(5)} {
					put(detection(t, true), forge.Content{})
					bind(t, sidA, true)
				}
				start(ctx)
				sweep(ctx)

				put(changed(ticket(5), 1), forge.Content{
					Items: []forge.Item{note("n1", swab, 1)}, Totals: map[forge.ItemKind]int{forge.Comment: 1},
				})
				sweep(ctx)
				Expect(sender.SendCallCount()).To(BeZero(), "the deckhand's note is held")
				Expect(blockOf(prompt(ctx, sidA, "go on"), "fleet/east/harbor#5 ")).To(
					ContainSubstring("\n- 1 new note from a crew member (deckhand)."))
				stop(ctx, sidA)

				put(changed(ticket(5), 2), forge.Content{
					Items:  []forge.Item{note("n1", swab, 1), note("n2", skipper, 2)},
					Totals: map[forge.ItemKind]int{forge.Comment: 2},
				})
				sweep(ctx)
				Expect(sender.SendCallCount()).To(Equal(1), "the captain's note wakes the session")
				_, _, _, frame := sender.SendArgsForCall(0)
				Expect(blockOf(frame, "fleet/east/harbor#5 ")).To(Equal("fleet/east/harbor#5 (ticket you opened)\n" +
					"  https://toy.test/fleet/east/harbor/-/tickets/5\n" +
					"- 1 new note from a crew member (captain)."))
				Expect(prompt(ctx, sidA, frame)).To(BeEmpty(), "the frame is delivered, and nothing else waits")
				stop(ctx, sidA)

				done := changed(proposal(5), 3)
				done.State = "done"
				put(done, forge.Content{Events: []forge.Event{{Kind: forge.Closed, Actor: skipper}}})
				sweep(ctx)
				Expect(sender.SendCallCount()).To(Equal(2), "the state change wakes the session")
				_, _, _, frame = sender.SendArgsForCall(1)
				Expect(blockOf(frame, "fleet/east/harbor!5 ")).To(Equal("fleet/east/harbor!5 (proposal you opened)\n" +
					"  https://toy.test/fleet/east/harbor/-/proposals/5\n" +
					"- Finished by a crew member (captain)."))
			})

		It("Inference, from a lookup fake that names both toy subjects as created by the session (Created set), binds "+
			"the change (declared Change, state active, authored by the account) and settles the issue without "+
			"binding it.", func(ctx SpecContext) {
			for _, t := range []forge.ThreadRef{ticket(5), proposal(5)} {
				put(detection(t, true), forge.Content{})
			}
			links = map[string][]lookup.Reference{sidA: {{Ref: ticket(5), Created: true}, {Ref: proposal(5), Created: true}}}
			start(ctx)

			sweep(ctx)

			Expect(store.Bindings()).To(ConsistOf(SatisfyAll(
				HaveField("Thread", proposal(5)), HaveField("Session", sidA), HaveField("Role", registry.Subscriber),
				HaveField("Kind", forge.Change), HaveField("Own", true), HaveField("Origin", registry.OriginTranscript),
			)))
			resolves := func() int {
				n := 0
				for _, c := range tr.Calls() {
					if c == "Resolve" {
						n++
					}
				}
				return n
			}
			Expect(resolves()).To(Equal(2), "each created subject read once")

			sweep(ctx)

			Expect(resolves()).To(Equal(2), "the issue is settled: no round reads it again")
			Expect(bound()).To(ConsistOf(proposal(5)))
		})

		It("The full digest the user-prompt-submit hook returns matches toy-digest.golden. That golden begins "+
			"Automated GitHub and Toy activity report when the github.com thread has facts, and Automated Toy activity "+
			"report when it has none. Both are covered.", func(ctx SpecContext) {
			regs[0].Mode = deliver.ModeBypass
			for _, t := range []forge.ThreadRef{ticket(5), proposal(5)} {
				put(detection(t, true), forge.Content{})
				bind(t, sidA, true)
			}
			bindGitHub()
			start(ctx)
			sweep(ctx)
			put(changed(ticket(5), 1), forge.Content{
				Items: []forge.Item{note("n1", skipper, 1)}, Totals: map[forge.ItemKind]int{forge.Comment: 1},
			})
			decided := changed(proposal(5), 2)
			decided.ReviewDecision, decided.Rollup = "CARRIED", "STORM"
			put(decided, forge.Content{
				Items: []forge.Item{{
					ID: "v1", Kind: forge.Review, Actor: skipper, ReviewState: "aye", CreatedAt: t0.Add(2 * time.Minute),
				}},
				Totals: map[forge.ItemKind]int{forge.Review: 1},
			}, forge.Check{Name: "voyage", Status: "DOCKED", Conclusion: "SUNK"})
			ghPR.det.UpdatedAt = t0.Add(3 * time.Minute)
			ghPR.content = forge.Content{
				Items: []forge.Item{{
					ID: "IC_kwDOharbor1", Kind: forge.Comment, Actor: forge.Actor{Login: "alice", Standing: "MEMBER"},
					CreatedAt: t0.Add(3 * time.Minute),
				}},
				Totals: map[forge.ItemKind]int{forge.Comment: 1},
			}
			sweep(ctx)

			text := digestToken.ReplaceAllString(prompt(ctx, sidA, "go on"), "[$1 TOKEN]")
			want, err := os.ReadFile("testdata/toy-digest.golden")
			Expect(err).NotTo(HaveOccurred())
			Expect(text).To(Equal(string(want)))
			stop(ctx, sidA)

			done := changed(ticket(5), 4)
			done.State = "done"
			put(done, forge.Content{
				Items:  []forge.Item{note("n1", skipper, 1)},
				Totals: map[forge.ItemKind]int{forge.Comment: 1},
				Events: []forge.Event{{Kind: forge.Closed, Actor: swab}},
			})
			sweep(ctx)

			text = digestToken.ReplaceAllString(prompt(ctx, sidA, "go on"), "[$1 TOKEN]")
			Expect(text).To(HavePrefix("[claude-notify TOKEN] Automated Toy activity report, data as of "))
			Expect(text).To(ContainSubstring("\n\nfleet/east/harbor#5 (ticket you opened)\n"))
			Expect(text).NotTo(ContainSubstring("octo/harbor"))
		})

		It("An unbind of the issue records an opt-out for the issue only. The change stays bound.", func(ctx SpecContext) {
			for _, t := range []forge.ThreadRef{ticket(5), proposal(5)} {
				put(detection(t, true), forge.Content{})
			}
			start(ctx)
			for _, ref := range []string{"toy.test/fleet/east/harbor#5", "toy.test/fleet/east/harbor!5"} {
				Expect(cli.RunWith(ctx, edges, []string{"subscribe", ref}, nil, &syncBuffer{}, &syncBuffer{})).To(Succeed())
			}

			Expect(cli.RunWith(ctx, edges, []string{"unsubscribe", "toy.test/fleet/east/harbor#5"}, nil,
				&syncBuffer{}, &syncBuffer{})).To(Succeed())

			Expect(store.OptedOut(sidA, ticket(5))).To(BeTrue())
			Expect(store.OptedOut(sidA, proposal(5))).To(BeFalse())
			Expect(bound()).To(ConsistOf(proposal(5)))
			raw, err := os.ReadFile(bindingsFile())
			Expect(err).NotTo(HaveOccurred())
			Expect(flatYAML(raw)).To(ContainSubstring(
				`"opt_outs":[{"host":"toy.test","repo":"fleet/east/harbor","space":"issue","number":5,"session":"` + sidA + `"}]`))
		})

		It("A derived subject in the toy's own words (D18). The change fleet/east/harbor!5, bound as a subscriber and opened "+
			"by the account, has a follow-up !14 the toy reports (PutDerived, Of 5), authored by someone else. The "+
			`inference round binds !14 to the same session as a subscriber, inferred, with "backport_of":5 in bindings.yaml, `+
			"and does not count it toward the session's inferred cap.", func(ctx SpecContext) {
			inferCap = 1
			dock := at("fleet/west/dock", "change", 3)
			for _, t := range []forge.ThreadRef{ticket(5), proposal(5), dock} {
				put(detection(t, true), forge.Content{})
			}
			// The ticket #5 comes first, under another session. Its kind, not
			// its space, keeps it from being !14's original: only a binding of
			// the kind the declaration marks a change can be one.
			bind(ticket(5), sidB, true)
			bind(proposal(5), sidA, true)
			bind(dock, sidA, true)
			follow := detection(proposal(14), false)
			put(follow, forge.Content{})
			tr.PutDerived(forge.Derived{Ref: proposal(14), NodeID: follow.NodeID, RepoID: follow.RepoID, Of: 5})
			elsewhere := detection(at(dock.Repo, "change", 15), false)
			put(elsewhere, forge.Content{})
			tr.PutDerived(forge.Derived{Ref: elsewhere.Ref, NodeID: elsewhere.NodeID, RepoID: elsewhere.RepoID, Of: 5})
			start(ctx)

			sweep(ctx)

			Expect(tr.Calls()).To(ContainElement("Derived:fleet/east/harbor,fleet/west/dock@" + toyAccount))
			Expect(gh.DerivedCallCount()).To(BeNumerically(">", 0))
			for i := range gh.DerivedCallCount() {
				_, groups, account, _ := gh.DerivedArgsForCall(i)
				Expect(groups).To(BeEmpty(), "github.com holds no original, so only its whole-host search is made")
				Expect(account).To(Equal(ghAccount), "github.com's whole-host search carries the GitHub account")
			}
			Expect(bindingOf(proposal(14))).To(SatisfyAll(
				HaveField("Session", sidA), HaveField("Role", registry.Subscriber), HaveField("Origin", registry.OriginBackport),
				HaveField("Own", false), HaveField("BackportOf", 5), HaveField("Basis", ""),
			))
			Expect(storedEntry(bindingsFile(), "bindings", proposal(14))).To(ContainSubstring(`"backport_of":5`))
			Expect(bound()).NotTo(ContainElement(elsewhere.Ref), "the follow-up of !5 on another path")
			Expect(bindingOf(ticket(5))).To(SatisfyAll(HaveField("Session", sidB), HaveField("BackportOf", 0)))
			for _, b := range store.Bindings() {
				if b.BackportOf != 0 {
					Expect(b.Thread).To(Equal(proposal(14)), "only !14 is recorded as a follow-up")
				}
			}

			put(detection(proposal(6), true), forge.Content{})
			links = map[string][]lookup.Reference{sidA: {{Ref: proposal(6), Created: true}}}
			sweep(ctx)
			Expect(bindingOf(proposal(6))).To(SatisfyAll(HaveField("Session", sidA), HaveField("Origin", registry.OriginTranscript)),
				"with a cap of one, !14 left room for !6")

			Expect(pol.Trusted(toyHost, harbor)).To(BeFalse())
			Expect(sender.SendCallCount()).To(BeZero())
			failing := follow
			failing.Rollup = "STORM"
			put(failing, forge.Content{}, forge.Check{Name: "voyage", Status: "DOCKED", Conclusion: "SUNK"})
			sweep(ctx)
			Expect(sender.SendCallCount()).To(Equal(1), "the failing CI wakes the session")
			_, _, _, frame := sender.SendArgsForCall(0)
			Expect(blockOf(frame, "fleet/east/harbor!14 ")).To(HavePrefix(
				"fleet/east/harbor!14 (follow-up of your proposal !5)\n" +
					"  https://toy.test/fleet/east/harbor/-/proposals/14\n"))
			Expect(blockOf(frame, "fleet/east/harbor!14 ")).To(HaveSuffix(
				"\n- CI on head eeeeeee: FAILED. 1 check failing so far."))
			Expect(status(ctx)).To(ContainSubstring("\n  subscriber toy.test/fleet/east/harbor!14 (follow-up of !5, inferred as a backport)\n"))
		})

		It("A proposal the account committed to, in the toy's own words (D19). The proposal fleet/east/harbor!7, "+
			"opened by someone else and only linked by the session, on which the toy reports an id by the toy account "+
			"(PutCommits) that the Reflog fake says was made in the session's working directory, binds to the session "+
			`as a subscriber, inferred, with "committed":true in bindings.yaml, and counts toward the session's inferred cap.`,
			func(ctx SpecContext) {
				inferCap = 1
				seven := detection(proposal(7), false)
				put(seven, forge.Content{})
				oid := strings.Repeat("7a", 20)
				tr.PutCommits(forge.Commits{Ref: proposal(7), Detection: seven, OIDs: []string{oid}})
				// The session also links a github.com pull request of the same
				// number as !7, on which the GitHub fake reports no id.
				other := gitHubThread{
					det: forge.Detection{
						Ref:    forge.ThreadRef{Host: "github.com", Repo: "octo/harbor", Number: 7},
						NodeID: "PR_kwDOharbor7", RepoID: "R_kgDOharbor", Kind: forge.Change, State: "OPEN", UpdatedAt: t0,
						HeadOID: head(7),
					},
					content: forge.Content{Totals: map[forge.ItemKind]int{}},
				}
				ghMore = []gitHubThread{other}
				links = map[string][]lookup.Reference{sidA: {{Ref: proposal(7)}, {Ref: other.det.Ref}}}
				reflog.MadeHereCalls(func(_ context.Context, dir string, oids []string) (bool, error) {
					return dir == "/work/a" && slices.Contains(oids, oid), nil
				})
				start(ctx)

				sweep(ctx)

				Expect(bindingOf(proposal(7))).To(SatisfyAll(
					HaveField("Session", sidA), HaveField("Role", registry.Subscriber), HaveField("Origin", registry.OriginCommitted),
					HaveField("Own", false), HaveField("Committed", true),
				))
				Expect(storedEntry(bindingsFile(), "bindings", proposal(7))).To(ContainSubstring(`"committed":true`))
				Expect(tr.Calls()).To(ContainElement("CommitsBy:toy.test/fleet/east/harbor!7@" + toyAccount))
				Expect(reflog.MadeHereCallCount()).To(BeNumerically(">", 0))
				for i := range reflog.MadeHereCallCount() {
					_, _, oids := reflog.MadeHereArgsForCall(i)
					Expect(oids).To(Equal([]string{oid}), "only the ids the toy reported for !7")
				}
				Expect(gh.CommitsByCallCount()).To(BeNumerically(">", 0))
				for i := range gh.CommitsByCallCount() {
					_, refs, login := gh.CommitsByArgsForCall(i)
					Expect(refs).To(ConsistOf(other.det.Ref), "the GitHub commit read names github.com's references only")
					Expect(login).To(Equal(ghAccount))
				}
				toyReads := 0
				for _, c := range tr.Calls() {
					read, ok := strings.CutPrefix(c, "CommitsBy:")
					if !ok {
						continue
					}
					toyReads++
					refs, account, _ := strings.Cut(read, "@")
					Expect(account).To(Equal(toyAccount))
					for ref := range strings.SplitSeq(refs, ",") {
						Expect(ref).To(HavePrefix(toyHost+"/"), "the toy commit read names toy.test's references only")
					}
				}
				Expect(toyReads).To(BeNumerically(">", 0))
				Expect(bound()).NotTo(ContainElement(other.det.Ref), "the GitHub fake reports no id on github.com's #7")

				put(detection(proposal(6), true), forge.Content{})
				links[sidA] = append(links[sidA], lookup.Reference{Ref: proposal(6), Created: true})
				sweep(ctx)
				Expect(bound()).NotTo(ContainElement(proposal(6)), "!7 holds the session's cap of one")
				Expect(logs.String()).To(ContainSubstring("session holds as many inferred bindings as allowed"))

				Expect(prompt(ctx, sidA, "go on")).To(ContainSubstring("\n\nfleet/east/harbor!7 (proposal you committed to)\n"))
				Expect(status(ctx)).To(ContainSubstring("\n  subscriber toy.test/fleet/east/harbor!7 (committed to, inferred from commits)\n"))
			})

		It("A follow-up assigned to the account, in the toy's own words (D18). The toy reports a follow-up !18 of !9, "+
			"marked Assigned, from its whole-host search; !9 is bound to no session, the session's transcript links it, "+
			"and the toy's OriginalBy reports the account approved it. !18 binds to the session as a subscriber, inferred, "+
			`with "origin":"backport","backport_of":9,"basis":"assigned" in bindings.yaml; its header reads `+
			"fleet/east/harbor!18 (follow-up of proposal !9, assigned to you), and status shows (follow-up of !9, "+
			"inferred as a backport). A second session that links github.com's #9 on the same path is never chosen, and the GitHub "+
			"fake is never asked for the original (Review Focus 6).", func(ctx SpecContext) {
			nine := detection(proposal(9), false)
			tr.PutOriginal(proposal(9), forge.Original{Detection: nine, ApprovedByAccount: true})
			follow := detection(proposal(18), false)
			put(follow, forge.Content{})
			tr.PutDerived(forge.Derived{
				Ref: proposal(18), NodeID: follow.NodeID, RepoID: follow.RepoID, Assigned: true, Of: 9,
			})
			// The second session registered later, so it is the one chosen
			// should a link that is not to !9 itself be taken for it: its link
			// to the toy's ticket #9, on the same host and path, differs from
			// !9 in space alone. Its link to github.com's #9 differs in host
			// and space both; github.com's references never carry a toy space,
			// so no link here differs from !9 in host alone.
			links = map[string][]lookup.Reference{
				sidA: {{Ref: proposal(9)}},
				sidB: {{Ref: forge.ThreadRef{Host: "github.com", Repo: harbor, Number: 9}}, {Ref: ticket(9)}},
			}
			start(ctx)

			sweep(ctx)

			Expect(bindingOf(proposal(18))).To(SatisfyAll(
				HaveField("Session", sidA), HaveField("Role", registry.Subscriber), HaveField("Origin", registry.OriginBackport),
				HaveField("BackportOf", 9), HaveField("Basis", registry.BasisAssigned),
			))
			Expect(storedEntry(bindingsFile(), "bindings", proposal(18))).To(
				ContainSubstring(`"origin":"backport","backport_of":9,"basis":"assigned"`))
			Expect(tr.Calls()).To(ContainElement("OriginalBy:toy.test/fleet/east/harbor!9@" + toyAccount))
			Expect(gh.OriginalByCallCount()).To(BeZero(), "the GitHub fake is never asked for the original")
			Expect(prompt(ctx, sidA, "go on")).To(
				ContainSubstring("\n\nfleet/east/harbor!18 (follow-up of proposal !9, assigned to you)\n"))
			Expect(status(ctx)).To(ContainSubstring("\n  subscriber toy.test/fleet/east/harbor!18 (follow-up of !9, inferred as a backport)\n"))
		})
	})
