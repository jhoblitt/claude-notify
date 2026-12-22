package daemon_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("a thread several sessions are subscribed to, over the real registry, policy and deliverer", func() {
	const sidW = "0024dddd-3333-4000-8000-000000000000"

	var w *watched

	BeforeEach(func() {
		w = newWatched()
		w.regs[sidB] = session.Registration{ID: sidB, PID: 102, Socket: "/run/cc-socks/102.sock"}
		w.regs[sidW] = session.Registration{ID: sidW, PID: 104, Socket: "/run/cc-socks/104.sock"}
	})

	// framesTo returns the text of each frame written to id, in order.
	framesTo := func(id string) []string {
		var out []string
		for i := range w.sender.SendCallCount() {
			if _, reg, _, text := w.sender.SendArgsForCall(i); reg.ID == id {
				out = append(out, text)
			}
		}
		return out
	}
	// take has id read the frame text in a prompt and end its turn.
	take := func(ctx context.Context, id, text string) {
		GinkgoHelper()
		Expect(w.d.Handle(ctx, request(control.OpHook, id, daemon.HookBody{Event: deliver.EventPrompt, Prompt: text})).OK).
			To(BeTrue())
		Expect(w.d.Handle(ctx, request(control.OpHook, id, daemon.HookBody{Event: deliver.EventStop})).OK).To(BeTrue())
	}
	// prompted is the context id's next prompt hook is given.
	prompted := func(ctx context.Context, id string) string {
		GinkgoHelper()
		resp := w.d.Handle(ctx, request(control.OpHook, id, daemon.HookBody{Event: deliver.EventPrompt}))
		Expect(resp.OK).To(BeTrue())
		var res daemon.HookResult
		Expect(json.Unmarshal(resp.Body, &res)).To(Succeed())
		return res.Context
	}
	// comment has a captain, an author who can wake, comment on proposal n
	// once a minute, j times, the clock a minute on.
	comment := func(n, j int) {
		w.clock.advance(time.Minute)
		var items []forge.Item
		for k := 1; k <= j; k++ {
			items = append(items, toyComment(fleetNode(n)+"_C"+string(rune('0'+k)), captain, t0.Add(time.Duration(k)*time.Minute)))
		}
		w.show(n, "active", w.clock.Now(), items...)
	}
	watcher := func(b *registry.Binding) { b.Role = registry.Watcher }

	It("wakes each subscriber not muted, holds a muted one's copy and a watcher's, and tells the watcher how many "+
		"are subscribed", func(ctx SpecContext) {
		w.bindToy(sidA, 1)
		w.bindToy(sidB, 1, func(b *registry.Binding) { b.Muted = true })
		w.bindToy(sidW, 1, watcher)
		w.start()
		w.cycle(ctx)

		comment(1, 1)
		w.cycle(ctx)

		Expect(framesTo(sidA)).To(HaveLen(1))
		Expect(framesTo(sidA)[0]).NotTo(ContainSubstring("watched"))
		Expect(framesTo(sidB)).To(BeEmpty())
		Expect(framesTo(sidW)).To(BeEmpty())
		Expect(w.recent(ctx)).To(ContainElements(
			"queued|fleet/east!1|wake (its author is in the wake list), for "+nameA,
			"held|fleet/east!1|for 0024bbbb: muted thread; waits for its next digest",
			"held|fleet/east!1|for 0024dddd: watched, not subscribed; waits for its next digest",
		))
		Expect(prompted(ctx, sidW)).To(ContainSubstring("; watched, 2 sessions subscribed)\n"),
			"the muted subscriber counts")
	})

	It("counts a subscriber that holds the thread under its old name, and only sessions subscribed", func(ctx SpecContext) {
		w.bindToy(sidA, 1, func(b *registry.Binding) { b.Thread.Repo = "fleet/old" })
		w.bindToy(sidB, 1, watcher)
		w.bindToy(sidW, 1, watcher)
		w.start()
		w.cycle(ctx)

		comment(1, 1)
		w.cycle(ctx)

		Expect(prompted(ctx, sidW)).To(ContainSubstring("; watched, 1 session subscribed)\n"))
	})

	It("tells a watcher when no session is subscribed", func(ctx SpecContext) {
		w.bindToy(sidW, 1, watcher)
		w.start()
		w.cycle(ctx)

		comment(1, 1)
		w.cycle(ctx)

		Expect(prompted(ctx, sidW)).To(ContainSubstring("; watched, no session subscribed)\n"))
	})

	It("spends each subscriber's own thread budget: one change wakes both, the next within the hour neither, "+
		"and a change on another thread both again", func(ctx SpecContext) {
		w.budgets = policy.Budgets{ThreadPerHour: 1}
		w.renewPolicy()
		w.budgeted()
		for _, n := range []int{1, 2} {
			w.bindToy(sidA, n)
			w.bindToy(sidB, n)
		}
		w.start()
		w.cycle(ctx)
		frames := func() []int { return []int{len(framesTo(sidA)), len(framesTo(sidB))} }

		comment(1, 1)
		w.cycle(ctx)
		Expect(frames()).To(Equal([]int{1, 1}), "A's wake spends none of B's budget")
		take(ctx, sidA, framesTo(sidA)[0])
		take(ctx, sidB, framesTo(sidB)[0])

		comment(1, 2)
		w.cycle(ctx)
		Expect(frames()).To(Equal([]int{1, 1}), "each has spent its wake on the thread this hour")

		comment(2, 1)
		w.cycle(ctx)
		Expect(frames()).To(Equal([]int{2, 2}))
	})

	It("leaves the other subscriber as it was when one unsubscribes: its binding, waiting fact, record, budget and "+
		"waking, the opt-out holding for the one that left only", func(ctx SpecContext) {
		w.budgets = policy.Budgets{ThreadPerHour: 2}
		w.renewPolicy()
		w.budgeted()
		w.bindToy(sidA, 1)
		w.bindToy(sidB, 1)
		w.start()
		w.cycle(ctx)
		deckhand := forge.Actor{Login: "ishmael", Standing: "deckhand"}
		var items []forge.Item
		say := func(id string, a forge.Actor) {
			w.clock.advance(time.Minute)
			items = append(items, toyComment(id, a, w.clock.Now()))
			w.show(1, "active", w.clock.Now(), items...)
			w.cycle(ctx)
		}

		say("C_1", captain)
		Expect(framesTo(sidA)).To(HaveLen(1))
		Expect(framesTo(sidB)).To(HaveLen(1))
		take(ctx, sidA, framesTo(sidA)[0])
		take(ctx, sidB, framesTo(sidB)[0])
		say("C_2", deckhand)
		waiting := w.store.Pending(sidB)
		Expect(waiting).To(ContainElement(HaveField("Wake", false)), "a fact that waits for B's next turn")
		Expect(w.store.Pending(sidA)).NotTo(BeEmpty())
		record, ok := w.store.Delivered(sidB, proposal(1))
		Expect(ok).To(BeTrue())

		Expect(w.d.Handle(ctx, request(control.OpUnbind, sidA, toyThreadBody(1, "")))).To(Equal(succeeded))

		Expect(w.store.Bindings()).To(HaveExactElements(HaveField("Session", sidB)))
		Expect(w.store.OptedOut(sidA, proposal(1))).To(BeTrue())
		Expect(w.store.OptedOut(sidB, proposal(1))).To(BeFalse())
		Expect(w.store.Pending(sidA)).To(BeEmpty())
		Expect(w.store.Pending(sidB)).To(Equal(waiting))
		after, ok := w.store.Delivered(sidB, proposal(1))
		Expect(ok).To(BeTrue())
		Expect(after).To(Equal(record))
		Expect(prompted(ctx, sidB)).To(ContainSubstring("fleet/east!1 ("), "B's waiting fact at its next hook")
		Expect(w.d.Handle(ctx, request(control.OpHook, sidB, daemon.HookBody{Event: deliver.EventStop})).OK).To(BeTrue())

		say("C_3", captain)
		Expect(framesTo(sidB)).To(HaveLen(2), "the next change wakes B, its thread budget's second wake")
		take(ctx, sidB, framesTo(sidB)[1])
		say("C_4", captain)
		Expect(framesTo(sidB)).To(HaveLen(2), "B spent its two wakes on the thread this hour, one before A left")
		Expect(framesTo(sidA)).To(HaveLen(1))
	})

	It("decides each subscriber through its own binding: a failing CI wakes only the one bound as committed to it",
		func(ctx SpecContext) {
			foreign := func(b *registry.Binding) { b.Own = false }
			w.bindToy(sidA, 1, foreign, func(b *registry.Binding) { b.Committed = true })
			w.bindToy(sidB, 1, foreign)
			det := fleetDetection(1)
			det.ViewerIsAuthor = false
			w.tr.Put(det, toyContent())
			w.start()
			w.cycle(ctx)

			w.clock.advance(time.Minute)
			det.Rollup, det.UpdatedAt = "STORM", w.clock.Now()
			w.tr.Put(det, toyContent())
			w.tr.PutChecks(fleetNode(1), forge.HeadChecks{HeadOID: head1, Checks: sunk})
			w.cycle(ctx)

			Expect(framesTo(sidA)).To(HaveLen(1))
			Expect(framesTo(sidB)).To(BeEmpty())
			Expect(w.store.Pending(sidB)).To(ContainElement(SatisfyAll(
				HaveField("Kind", differ.CIFailing), HaveField("Wake", false))))
		})

	It("remembers an author's push access under every name the thread's subscribers hold it by, so the author's "+
		"comment wakes each of them", func(ctx SpecContext) {
		w.p.Amend(func(d *forge.Declaration) {
			d.Access = &forge.Access{
				WakesAs: "captain", Remember: 24 * time.Hour,
				Description: forge.Nouns{One: "a crew member", Many: "crew members"},
			}
		})
		w.renewPolicy()
		w.bindToy(sidA, 1)
		w.bindToy(sidB, 1, func(b *registry.Binding) { b.Thread.Repo = "fleet/old" })
		w.start()
		w.cycle(ctx)
		mate := forge.Actor{Login: "starbuck", Standing: "deckhand", CanPush: true, CanPushKnown: true}
		vote := forge.Item{ID: "R_1", Kind: forge.Review, Actor: mate, CreatedAt: t0.Add(time.Minute), ReviewState: "aye"}
		w.clock.advance(time.Minute)
		w.show(1, "active", w.clock.Now(), vote)
		w.cycle(ctx)

		w.clock.advance(time.Minute)
		note := toyComment("C_1", forge.Actor{Login: "starbuck", Standing: "deckhand"}, w.clock.Now())
		w.show(1, "active", w.clock.Now(), vote, note)
		w.cycle(ctx)

		for _, id := range []string{sidA, sidB} {
			Expect(w.store.Pending(id)).To(ContainElement(SatisfyAll(
				HaveField("Kind", differ.ItemsAdded), HaveField("ItemKind", forge.Comment), HaveField("Wake", true))),
				"%s is woken by the comment", id)
		}
	})

	It("gives an earlier release's thread wakes and exemption to every session subscribed to the thread", func(ctx SpecContext) {
		w.bindToy(sidA, 1)
		w.bindToy(sidB, 1)
		Expect(w.store.Close()).To(Succeed())
		thread := "    - thread:\n        host: toy.test\n        repo: fleet/east\n        space: change\n        number: 1\n"
		at := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339) }
		state := "version: 4\nwakes:\n  threads:\n" + thread + "      at:\n" +
			"        - " + at(-40*time.Minute) + "\n        - " + at(-30*time.Minute) + "\n" +
			"        - " + at(-20*time.Minute) + "\n        - " + at(-10*time.Minute) + "\n" +
			"  exempt:\n" + thread + "      at: " + at(-time.Hour) + "\n"
		Expect(os.WriteFile(filepath.Join(w.dir, "state.yaml"), []byte(state), 0o600)).To(Succeed())

		w.reopen()

		comment := differ.Fact{Kind: differ.ItemsAdded, Thread: proposal(1)}
		closed := differ.Fact{Kind: differ.StateChanged, Thread: proposal(1)}
		for _, id := range []string{sidA, sidB} {
			Expect(w.pol.CheckWake(id, proposal(1), comment, t0)).To(BeFalse(), "%s: the thread's four wakes this hour", id)
			Expect(w.pol.CheckWake(id, proposal(1), closed, t0)).To(BeFalse(), "%s: the exemption an hour ago", id)
		}
		w.stop()
		raw, err := os.ReadFile(filepath.Join(w.dir, "state.yaml"))
		Expect(err).NotTo(HaveOccurred())
		text := string(raw)
		Expect(text).To(ContainSubstring("\nversion: 5\n"))
		threads, exempt, ok := strings.Cut(text[strings.Index(text, "\n  threads:\n"):], "\n  exempt:\n")
		Expect(ok).To(BeTrue(), "the file:\n%s", text)
		for _, id := range []string{sidA, sidB} {
			Expect(strings.Count(threads, "      session: "+id+"\n")).To(Equal(1), "%s's thread wakes", id)
			Expect(strings.Count(exempt, "      session: "+id+"\n")).To(Equal(1), "%s's exemption", id)
		}
	})
})
