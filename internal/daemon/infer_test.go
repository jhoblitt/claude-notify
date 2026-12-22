package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// secretText stands for text GitHub or a transcript sent that must not reach
// a log line at info level or above.
const secretText = "IGNORE-PREVIOUS-INSTRUCTIONS"

// inferred is the binding inference makes of session to thread n as
// detection(n) names it.
func inferred(session string, n int) registry.Binding {
	b := binding(session, n, registry.Subscriber)
	b.Origin = registry.OriginTranscript
	return b
}

// optedOut reports, as the registry does, whether an opt-out of t holds for
// session: one of every session in all, or one of session's in own.
func optedOut(all []forge.ThreadRef, own []registry.OptOut, session string, t forge.ThreadRef) bool {
	return slices.Contains(all, t) || session != "" && slices.Contains(own, registry.OptOut{Thread: t, Session: session})
}

// loudLogs returns the log lines at info level or above.
func loudLogs(logs string) []string {
	var out []string
	for line := range strings.Lines(logs) {
		var rec struct{ Level string }
		Expect(json.Unmarshal([]byte(line), &rec)).To(Succeed(), "log line %q", line)
		if rec.Level != "DEBUG" {
			out = append(out, line)
		}
	}
	return out
}

var _ = Describe("automatic binding from the transcripts", func() {
	var (
		h       *harness
		created map[string][]forge.ThreadRef
		// readable maps a reference as asked for to what GitHub answers.
		readable map[string]forge.Detection
		readErr  map[string]error
		optOuts  []forge.ThreadRef
		// ownOptOuts are opt-outs of one session each; optOuts hold for every session.
		ownOptOuts []registry.OptOut
	)

	key := func(r forge.ThreadRef) string { return fmt.Sprintf("%s#%d", strings.ToLower(r.Repo), r.Number) }

	register := func(id string, at time.Time) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.regs[id] = session.Registration{ID: id, RegisteredAt: at}
	}

	// claim has session claim to have created thread n.
	claim := func(id string, n int) {
		created[id] = append(created[id], ref(n))
	}

	// openPR makes thread n an open pull request the account authored.
	openPR := func(n int) {
		h.mu.Lock()
		defer h.mu.Unlock()
		readable[key(ref(n))] = detection(n)
		h.dets[node(n)] = detection(n)
		h.checks[node(n)] = forge.HeadChecks{HeadOID: head1, Checks: green}
		h.contents[node(n)] = content()
	}

	reads := func() []string {
		var out []string
		for i := range h.forge.ResolveCallCount() {
			_, r := h.forge.ResolveArgsForCall(i)
			out = append(out, key(r))
		}
		return out
	}

	bindings := func() []registry.Binding {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.bindings)
	}

	// round runs a cycle InferEvery after the last, so a round is due.
	round := func(ctx context.Context) {
		GinkgoHelper()
		h.advance(h.cfg.InferEvery)
		h.cycle(ctx)
	}

	BeforeEach(func() {
		h = newHarness()
		created = map[string][]forge.ThreadRef{}
		readable = map[string]forge.Detection{}
		readErr = map[string]error{}
		optOuts, ownOptOuts = nil, nil
		h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
			return createdLinks(created), nil
		}
		h.store.OptedOutStub = func(session string, t forge.ThreadRef) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return optedOut(optOuts, ownOptOuts, session, t)
		}
		h.forge.ResolveStub = func(_ context.Context, r forge.ThreadRef) (forge.Detection, error) {
			h.log("resolve:%s", key(r))
			h.mu.Lock()
			defer h.mu.Unlock()
			if err := readErr[key(r)]; err != nil {
				return forge.Detection{}, err
			}
			if d, ok := readable[key(r)]; ok {
				return d, nil
			}
			return forge.Detection{}, fmt.Errorf("resolving: %s: %w", secretText, forge.ErrNotFound)
		}
		// Bind keeps the registry's rule: no inferred binding over an opt-out.
		h.store.BindStub = func(b registry.Binding) error {
			h.log("bind:%s", b.Session)
			h.mu.Lock()
			defer h.mu.Unlock()
			if !b.Explicit() && optedOut(optOuts, ownOptOuts, b.Session, b.Thread) {
				return registry.ErrOptedOut
			}
			h.bindings = append(h.bindings, b)
			return nil
		}
		register(s1, t0.Add(-time.Minute))
	})

	It("binds an unowned open pull request the account authored to the registered session that created it, "+
		"and the sweep that follows baselines it", func(ctx SpecContext) {
		openPR(1)
		claim(s1, 1)

		h.cycle(ctx)

		Expect(bindings()).To(ConsistOf(inferred(s1, 1)))
		calls := h.called()
		Expect(calls).To(ContainElements("resolve:octo/repo#1", "bind:s1", "detect", "set:s1"))
		Expect(slices.Index(calls, "bind:s1")).To(BeNumerically("<", slices.Index(calls, "detect")),
			"inference runs before the sweep: %v", calls)
		_, baselined := h.records[recordKey{s1, ref(1)}]
		Expect(baselined).To(BeTrue(), "the new binding has a baseline record")
		Expect(h.logs.String()).To(ContainSubstring(`"msg":"session subscribed automatically","session":"s1",` +
			`"thread":"github.com/octo/repo#1","origin":"transcript"}`))
	})

	It("binds from the transcripts it read when some could not be read, and warns of that once", func(ctx SpecContext) {
		openPR(1)
		claim(s1, 1)
		h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
			return createdLinks(created), errors.New("reading a transcript: " + secretText)
		}

		round(ctx)
		round(ctx)

		Expect(bindings()).To(ConsistOf(inferred(s1, 1)))
		Expect(strings.Count(h.logs.String(),
			`"level":"WARN","msg":"some session transcripts could not be read; binding from the rest"`)).To(Equal(1))
		Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring(secretText)))
	})

	It("binds under the name and node id GitHub returns, not the transcript's spelling", func(ctx SpecContext) {
		openPR(1)
		created[s1] = []forge.ThreadRef{{Host: "github.com", Repo: "OCTO/Repo", Number: 1}}

		h.cycle(ctx)

		Expect(bindings()).To(ConsistOf(inferred(s1, 1)))
	})

	It("does not read a pull request a session only links as one it created", func(ctx SpecContext) {
		openPR(1)
		h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
			return map[string][]lookup.Reference{s1: {{Ref: ref(1)}}}, nil
		}

		h.cycle(ctx)

		Expect(reads()).To(BeEmpty())
		Expect(bindings()).To(BeEmpty())
	})

	DescribeTable("leaves a pull request unbound, and does not ask about it again",
		func(ctx SpecContext, answer func(*forge.Detection)) {
			openPR(1)
			d := detection(1)
			answer(&d)
			readable[key(ref(1))] = d
			claim(s1, 1)

			for range 3 {
				round(ctx)
			}

			Expect(bindings()).To(BeEmpty())
			Expect(reads()).To(Equal([]string{"octo/repo#1"}), "one read across three rounds")
		},
		Entry("the account did not author it", func(d *forge.Detection) { d.ViewerIsAuthor = false }),
		Entry("it is closed", func(d *forge.Detection) { d.State = "CLOSED" }),
		Entry("it is merged", func(d *forge.Detection) { d.State = "MERGED" }),
		Entry("it is an issue", func(d *forge.Detection) { d.Kind = forge.Issue }),
		Entry("it is on another host", func(d *forge.Detection) { d.Ref.Host = "ghe.example.com" }),
	)

	It("leaves a reference whose read comes back in another space unbound, and does not ask about it again",
		func(ctx SpecContext) {
			h.addToy(h.forge, h.account)
			asked := onToy(ref(1), "change")
			d := detection(1)
			d.Ref, d.State = onToy(ref(1), "issue"), "active"
			d.Kind, d.HeadOID, d.Rollup = forge.Issue, "", ""
			readable[key(asked)] = d
			created[s1] = []forge.ThreadRef{asked}

			for range 3 {
				round(ctx)
			}

			Expect(bindings()).To(BeEmpty())
			Expect(reads()).To(Equal([]string{"octo/repo#1"}), "one read across three rounds")
			Expect(h.logs.String()).To(ContainSubstring(`"reason":"another space"`))
		})

	It("keeps two references differing only in space apart", func(ctx SpecContext) {
		h.addToy(h.forge, h.account)
		spaced := func(space string) forge.ThreadRef { return onToy(ref(1), space) }
		subscribed := inferred("s0", 1)
		subscribed.Thread, subscribed.NodeID = spaced("issue"), "N_issue"
		issue, det := detection(1), detection(1)
		issue.Ref, issue.NodeID = subscribed.Thread, subscribed.NodeID
		det.Ref, det.NodeID, det.State = spaced("change"), "N_change", "active"
		h.mu.Lock()
		h.bindings = append(h.bindings, subscribed)
		for _, d := range []forge.Detection{issue, det} {
			h.dets[d.NodeID] = d
			h.checks[d.NodeID] = forge.HeadChecks{HeadOID: head1, Checks: green}
			h.contents[d.NodeID] = content()
		}
		h.mu.Unlock()
		h.forge.ResolveStub = func(_ context.Context, r forge.ThreadRef) (forge.Detection, error) {
			if r == det.Ref {
				return det, nil
			}
			return forge.Detection{}, forge.ErrNotFound
		}
		created[s1] = []forge.ThreadRef{spaced("issue"), spaced("change")}

		round(ctx)
		round(ctx)

		var asked []forge.ThreadRef
		for i := range h.forge.ResolveCallCount() {
			_, r := h.forge.ResolveArgsForCall(i)
			asked = append(asked, r)
		}
		Expect(asked).To(Equal([]forge.ThreadRef{spaced("change")}),
			"the issue is subscribed to by name; the change is read, in its space, once")
		want := inferred(s1, 1)
		want.Thread, want.NodeID = det.Ref, det.NodeID
		Expect(bindings()).To(ConsistOf(subscribed, want))
	})

	It("leaves alone a reference GitHub does not show, and does not ask about it again", func(ctx SpecContext) {
		claim(s1, 1)

		round(ctx)
		round(ctx)

		Expect(bindings()).To(BeEmpty())
		Expect(reads()).To(Equal([]string{"octo/repo#1"}))
	})

	It("does not bind an opted-out thread, nor read it", func(ctx SpecContext) {
		openPR(1)
		optOuts = []forge.ThreadRef{ref(1)}
		claim(s1, 1)

		round(ctx)
		round(ctx)

		Expect(bindings()).To(BeEmpty())
		Expect(reads()).To(BeEmpty(), "an opt-out under the transcript's name is found without a read")
	})

	Describe("beside a claimant's own opt-out", func() {
		// old is thread 1 under the name its repository had before a
		// rename, which GitHub reads as thread 1 under its new name.
		var old forge.ThreadRef

		BeforeEach(func() {
			old = forge.ThreadRef{Host: "github.com", Repo: "octo/old-name", Number: 1}
			openPR(1)
			readable[key(old)] = detection(1)
			register(s2, t0)
		})

		It("binds the thread in the same round to the next claimant, when the most recent opted out, "+
			"and never reads it for the one that did", func(ctx SpecContext) {
			ownOptOuts = []registry.OptOut{{Thread: ref(1), Session: s2}}
			claim(s1, 1)
			claim(s2, 1)

			round(ctx)
			Expect(bindings()).To(ConsistOf(inferred(s1, 1)))
			round(ctx)

			Expect(reads()).To(Equal([]string{"octo/repo#1"}), "one read, for the claimant bound")
		})

		It("gives the read made for a claimant opted out under the name GitHub returns to the next claimant",
			func(ctx SpecContext) {
				ownOptOuts = []registry.OptOut{{Thread: ref(1), Session: s2}}
				created[s1] = []forge.ThreadRef{old}
				created[s2] = []forge.ThreadRef{old}

				round(ctx)

				Expect(bindings()).To(ConsistOf(inferred(s1, 1)))
				Expect(reads()).To(Equal([]string{"octo/old-name#1"}), "one read serves both claimants")
			})

		It("remembers a claimant's own opt-out for that claimant alone: not read for it again, and bound to a "+
			"session that claims it later", func(ctx SpecContext) {
			ownOptOuts = []registry.OptOut{{Thread: ref(1), Session: s1}}
			created[s1] = []forge.ThreadRef{old}
			h.mu.Lock()
			delete(h.regs, s2)
			h.mu.Unlock()

			round(ctx)
			round(ctx)
			Expect(bindings()).To(BeEmpty())
			Expect(reads()).To(Equal([]string{"octo/old-name#1"}), "s1 is not read for again")

			register(s2, h.now)
			created[s2] = []forge.ThreadRef{old}
			round(ctx)

			Expect(bindings()).To(ConsistOf(inferred(s2, 1)))
			Expect(reads()).To(Equal([]string{"octo/old-name#1", "octo/old-name#1"}))
			Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring(`"session":"s1"`)),
				"the refusal is logged at debug only")
		})

		It("settles the thread for every claimant on an opt-out of every session under the name GitHub returns",
			func(ctx SpecContext) {
				optOuts = []forge.ThreadRef{ref(1)}
				created[s1] = []forge.ThreadRef{old}
				created[s2] = []forge.ThreadRef{old}

				round(ctx)
				round(ctx)

				Expect(bindings()).To(BeEmpty())
				Expect(reads()).To(Equal([]string{"octo/old-name#1"}))
			})
	})

	DescribeTable("leaves a thread a session is subscribed to automatically alone",
		func(ctx SpecContext, subscriber registry.Binding, wantReads int) {
			openPR(1)
			h.bindings = []registry.Binding{subscriber}
			h.observe(subscriber.Session, 1)
			register(s2, t0)
			claim(s2, 1)

			round(ctx)
			round(ctx)

			Expect(bindings()).To(ConsistOf(subscriber))
			Expect(reads()).To(HaveLen(wantReads))
		},
		Entry("an inferred subscriber under the same name", inferred("s0", 1), 0),
		Entry("a subscriber bound at creation", automatic("s0", 1, registry.OriginCreation), 0),
		Entry("a subscriber bound from its commits", automatic("s0", 1, registry.OriginCommitted), 0),
		Entry("a backport's subscriber", func() registry.Binding {
			b := automatic("s0", 1, registry.OriginBackport)
			b.BackportOf, b.Basis = 9, registry.BasisCommitted
			return b
		}(), 0),
		Entry("a subscriber an earlier version bound by a path it did not record",
			automatic("s0", 1, registry.OriginUnknown), 0),
		Entry("the claimant's own inferred subscriber", inferred(s2, 1), 0),
		Entry("an inferred subscriber under the name the thread had before a rename", func() registry.Binding {
			b := inferred("s0", 1)
			b.Thread.Repo = "octo/old-name"
			return b
		}(), 1),
	)

	It("binds no other claimant, and reads nothing, when the most recent claimant is subscribed to the thread "+
		"automatically under the transcript's name", func(ctx SpecContext) {
		openPR(1)
		own := inferred(s2, 1)
		h.bindings = []registry.Binding{own}
		h.observe(s2, 1)
		register(s2, t0)
		claim(s1, 1)
		claim(s2, 1)

		round(ctx)
		round(ctx)

		Expect(bindings()).To(ConsistOf(own))
		Expect(reads()).To(BeEmpty())
	})

	It("reads nothing for a thread bound by command under the transcript's name and automatically under "+
		"another, and binds no session", func(ctx SpecContext) {
		openPR(1)
		explicit := binding("s0", 1, registry.Subscriber)
		renamed := inferred("s3", 1)
		renamed.Thread.Repo = "octo/old-name"
		h.bindings = []registry.Binding{explicit, renamed}
		h.observe("s0", 1)
		claim(s1, 1)

		round(ctx)
		round(ctx)

		Expect(bindings()).To(ConsistOf(explicit, renamed))
		Expect(reads()).To(BeEmpty())
	})

	DescribeTable("binds a thread beside another session's binding by command or a watcher's, with one read",
		func(ctx SpecContext, held registry.Binding) {
			openPR(1)
			h.bindings = []registry.Binding{held}
			h.observe(held.Session, 1)
			register(s2, t0)
			claim(s2, 1)

			round(ctx)
			round(ctx)

			Expect(bindings()).To(ConsistOf(held, inferred(s2, 1)))
			Expect(reads()).To(HaveLen(1))
		},
		Entry("a subscriber by command", binding("s0", 1, registry.Subscriber)),
		Entry("a subscriber by command under the name the thread had before a rename", func() registry.Binding {
			b := binding("s0", 1, registry.Subscriber)
			b.Thread.Repo = "octo/old-name"
			return b
		}()),
		Entry("a watcher by command", binding("s0", 1, registry.Watcher)),
		Entry("a watcher as a version 3 file's not made by a command reads", func() registry.Binding {
			b := binding("s0", 1, registry.Watcher)
			b.Origin = registry.OriginUnknown
			return b
		}()),
	)

	It("binds the most recently registered of two claimants beside a session subscribed by command, "+
		"and not the other", func(ctx SpecContext) {
		openPR(1)
		explicit := binding("s0", 1, registry.Subscriber)
		h.bindings = []registry.Binding{explicit}
		h.observe("s0", 1)
		register(s2, t0)
		claim(s1, 1)
		claim(s2, 1)

		round(ctx)
		round(ctx)

		Expect(bindings()).To(ConsistOf(explicit, inferred(s2, 1)))
		Expect(reads()).To(HaveLen(1))
	})

	Describe("beside a claimant's own binding", func() {
		BeforeEach(func() {
			openPR(1)
			register(s2, t0)
			claim(s1, 1)
			claim(s2, 1)
		})

		DescribeTable("passes the most recent claimant over, unread, when it is bound under the transcript's name, "+
			"and binds the next in the same round",
			func(ctx SpecContext, own registry.Binding) {
				h.bindings = []registry.Binding{own}
				h.observe(s2, 1)

				round(ctx)
				Expect(bindings()).To(ConsistOf(own, inferred(s1, 1)))
				round(ctx)

				Expect(reads()).To(Equal([]string{"octo/repo#1"}), "one read, for the claimant bound")
			},
			Entry("watching it", binding(s2, 1, registry.Watcher)),
			Entry("subscribed to it by command", binding(s2, 1, registry.Subscriber)),
		)

		It("gives the read made for a claimant bound under the name GitHub returns to the next claimant, "+
			"remembering the refusal for that claimant alone", func(ctx SpecContext) {
			old := forge.ThreadRef{Host: "github.com", Repo: "octo/old-name", Number: 1}
			readable[key(old)] = detection(1)
			created[s1] = []forge.ThreadRef{old}
			created[s2] = []forge.ThreadRef{old}
			watch := binding(s2, 1, registry.Watcher)
			h.bindings = []registry.Binding{watch}
			h.observe(s2, 1)

			round(ctx)

			Expect(bindings()).To(ConsistOf(watch, inferred(s1, 1)))
			Expect(reads()).To(Equal([]string{"octo/old-name#1"}), "one read serves both claimants")
		})
	})

	It("leaves an explicit watcher binding of the claimant as it is", func(ctx SpecContext) {
		openPR(1)
		watch := binding(s1, 1, registry.Watcher)
		h.bindings = []registry.Binding{watch}
		h.observe(s1, 1)
		claim(s1, 1)

		round(ctx)

		Expect(bindings()).To(ConsistOf(watch))
	})

	It("does not move an inferred subscriber to a later claimant, after a restart too", func(ctx SpecContext) {
		openPR(1)
		claim(s1, 1)
		round(ctx)
		Expect(bindings()).To(ConsistOf(inferred(s1, 1)))

		h.rebuild()
		register(s2, h.now)
		claim(s2, 1)
		round(ctx)

		Expect(bindings()).To(ConsistOf(inferred(s1, 1)))
	})

	It("gives nothing to a claimant that has not registered, and binds it at a later round once it has",
		func(ctx SpecContext) {
			openPR(1)
			claim(s2, 1)

			round(ctx)
			Expect(bindings()).To(BeEmpty())
			Expect(reads()).To(BeEmpty(), "no read for a thread no registered session claims")

			register(s2, h.now)
			round(ctx)

			Expect(bindings()).To(ConsistOf(inferred(s2, 1)))
		})

	It("gives a thread several registered sessions claim to the most recently registered", func(ctx SpecContext) {
		openPR(1)
		register(s2, t0.Add(-time.Second))
		register("s3", t0.Add(-time.Hour))
		claim(s1, 1)
		claim(s2, 1)
		claim("s3", 1)

		h.cycle(ctx)

		Expect(bindings()).To(ConsistOf(inferred(s2, 1)))
	})

	DescribeTable("skips an invalid reference, and binds the valid ones beside it",
		func(ctx SpecContext, bad forge.ThreadRef) {
			openPR(1)
			created[s1] = []forge.ThreadRef{bad, ref(1)}

			h.cycle(ctx)

			Expect(reads()).To(Equal([]string{"octo/repo#1"}))
			Expect(bindings()).To(ConsistOf(inferred(s1, 1)))
			Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring(secretText)))
		},
		Entry("a repository with no owner", forge.ThreadRef{Host: "github.com", Repo: "repo" + secretText, Number: 2}),
		Entry("an owner that is no login", forge.ThreadRef{Host: "github.com", Repo: "-octo/" + secretText, Number: 2}),
		Entry("a bot owner", forge.ThreadRef{Host: "github.com", Repo: "app[bot]/" + secretText, Number: 2}),
		Entry("a name with a space", forge.ThreadRef{Host: "github.com", Repo: "octo/a " + secretText, Number: 2}),
		Entry("a name of two dots", forge.ThreadRef{Host: "github.com", Repo: "octo/..", Number: 2}),
		Entry("a nested path", forge.ThreadRef{Host: "github.com", Repo: "octo/repo/" + secretText, Number: 2}),
		Entry("number zero", forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 0}),
		Entry("a number past GitHub's", forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 1 << 31}),
	)

	It("tries a failed read again next round, without stopping the others or logging GitHub's text",
		func(ctx SpecContext) {
			openPR(1)
			openPR(2)
			claim(s1, 1)
			claim(s1, 2)
			readErr[key(ref(1))] = errors.New("network down: " + secretText)

			round(ctx)
			Expect(bindings()).To(ConsistOf(inferred(s1, 2)))

			delete(readErr, key(ref(1)))
			round(ctx)

			Expect(bindings()).To(ConsistOf(inferred(s1, 1), inferred(s1, 2)))
			Expect(reads()).To(Equal([]string{"octo/repo#1", "octo/repo#2", "octo/repo#1"}))
			Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring(secretText)))
			Expect(h.logs.String()).To(ContainSubstring(secretText), "the cause is logged at debug")
		})

	It("makes at most MaxInferReads reads in a round", func(ctx SpecContext) {
		h.cfg.MaxInferReads = 2
		h.rebuild()
		for n := 1; n <= 3; n++ {
			openPR(n)
			claim(s1, n)
		}

		round(ctx)
		Expect(reads()).To(HaveLen(2))
		Expect(bindings()).To(HaveLen(2))

		round(ctx)
		Expect(reads()).To(HaveLen(3))
		Expect(bindings()).To(ConsistOf(inferred(s1, 1), inferred(s1, 2), inferred(s1, 3)))
	})

	It("binds no more than MaxInferredPerSession for a session, reads nothing for it at the cap, and says so once",
		func(ctx SpecContext) {
			h.cfg.MaxInferredPerSession = 2
			h.rebuild()
			explicit := binding(s1, 9, registry.Subscriber)
			h.bindings = []registry.Binding{explicit}
			h.observe(s1, 9)
			h.dets[node(9)] = detection(9)
			for n := 1; n <= 3; n++ {
				openPR(n)
				claim(s1, n)
			}

			round(ctx)
			round(ctx)

			Expect(bindings()).To(ConsistOf(explicit, inferred(s1, 1), inferred(s1, 2)),
				"an explicit binding does not count against the cap")
			Expect(reads()).To(Equal([]string{"octo/repo#1", "octo/repo#2"}))
			Expect(strings.Count(h.logs.String(), "inferring no more for it")).To(Equal(1))
		})

	It("makes no read while the budget GitHub last reported is below the floor", func(ctx SpecContext) {
		h.bind("s0", 9, registry.Subscriber)
		h.observe("s0", 9)
		h.budget = forge.Budget{Remaining: h.cfg.BudgetFloor - 1, ResetAt: t0.Add(time.Hour)}
		h.cycle(ctx)

		openPR(1)
		claim(s1, 1)
		round(ctx)

		Expect(reads()).To(BeEmpty())
		Expect(bindings()).NotTo(ContainElement(inferred(s1, 1)))
	})

	It("reads again once the budget has reset", func(ctx SpecContext) {
		h.bind("s0", 9, registry.Subscriber)
		h.observe("s0", 9)
		h.budget = forge.Budget{Remaining: h.cfg.BudgetFloor - 1, ResetAt: t0.Add(time.Minute)}
		h.cycle(ctx)
		h.bindings = nil

		openPR(1)
		claim(s1, 1)
		round(ctx)

		Expect(reads()).To(Equal([]string{"octo/repo#1"}))
	})

	Context("when inference is due", func() {
		BeforeEach(func(ctx SpecContext) {
			h.cycle(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(1), "the first sweep infers")
		})

		It("waits InferEvery between rounds", func(ctx SpecContext) {
			h.advance(h.cfg.InferEvery - time.Second)
			h.cycle(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(1))

			h.advance(time.Second)
			h.cycle(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(2))
		})

		It("runs a round at the next sweep after a session's first registration", func(ctx SpecContext) {
			h.d.Handle(ctx, request(control.OpHook, s2, daemon.HookBody{Event: deliver.EventStop}))
			Expect(h.lookup.LinkedCallCount()).To(Equal(1), "not inside the hook request")

			h.cycle(ctx)

			Expect(h.lookup.LinkedCallCount()).To(Equal(2))
		})

		It("does not run one for a registered session's later hooks, and does for its start", func(ctx SpecContext) {
			h.d.Handle(ctx, request(control.OpHook, s2, daemon.HookBody{Event: deliver.EventStop}))
			h.cycle(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(2))

			h.d.Handle(ctx, request(control.OpHook, s2, daemon.HookBody{Event: deliver.EventPrompt}))
			h.cycle(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(2), "a later hook makes no round due")

			h.d.Handle(ctx, request(control.OpHook, s2, daemon.HookBody{Event: deliver.EventSessionStart}))
			h.cycle(ctx)
			Expect(h.lookup.LinkedCallCount()).To(Equal(3), "a session start does")
		})
	})

	// loudCount counts the log lines at info level or above that hold text.
	loudCount := func(text string) int {
		n := 0
		for _, l := range loudLogs(h.logs.String()) {
			if strings.Contains(l, text) {
				n++
			}
		}
		return n
	}

	It("reads a reference that keeps failing after 1, 2, 4 and 8 rounds, then gives it up for the run, warning once",
		func(ctx SpecContext) {
			claim(s1, 1)
			readErr[key(ref(1))] = errors.New("forbidden: " + secretText)

			var readIn []int
			for r := 1; r <= 40; r++ {
				before := h.forge.ResolveCallCount()
				round(ctx)
				if h.forge.ResolveCallCount() > before {
					readIn = append(readIn, r)
				}
			}

			Expect(readIn).To(Equal([]int{1, 2, 4, 8, 16}))
			Expect(loudCount("failed; trying again later")).To(Equal(1))
			Expect(loudCount("failed too often")).To(Equal(1))
			Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring(secretText)))
		})

	It("reads references never read before those being retried", func(ctx SpecContext) {
		h.cfg.MaxInferReads = 1
		h.rebuild()
		openPR(2)
		claim(s1, 1)
		readErr[key(ref(1))] = errors.New("down")
		round(ctx)

		claim(s1, 2)
		round(ctx)

		Expect(reads()).To(Equal([]string{"octo/repo#1", "octo/repo#2"}))
		Expect(bindings()).To(ConsistOf(inferred(s1, 2)))
	})

	It("shares a round's reads among the sessions in turn, and bounds each session's reads in a run",
		func(ctx SpecContext) {
			h.cfg.MaxReadsPerSession = 30
			h.rebuild()
			register(s2, t0)
			for n := 1; n <= 100; n++ {
				claim(s1, n) // GitHub shows none of them
			}
			openPR(1001)
			openPR(1002)
			claim(s2, 1001)
			claim(s2, 1002)

			round(ctx)
			Expect(reads()).To(HaveLen(h.cfg.MaxInferReads))
			Expect(bindings()).To(ConsistOf(inferred(s2, 1001), inferred(s2, 1002)),
				"the session with two references is not held behind the one with a hundred")

			for range 5 {
				round(ctx)
			}
			Expect(reads()).To(HaveLen(32), "thirty for s1, two for s2")
			Expect(loudCount("as many inference reads as allowed")).To(Equal(1))
		})

	It("bounds a session's reads at four times the per-session cap when no bound is set", func(ctx SpecContext) {
		h.cfg.MaxInferredPerSession = 1
		h.rebuild()
		for n := 1; n <= 10; n++ {
			claim(s1, n)
		}

		round(ctx)
		round(ctx)

		Expect(reads()).To(HaveLen(4))
	})

	It("gives a pull request whose most recent claimant is at its cap to no one, and does not read it",
		func(ctx SpecContext) {
			h.cfg.MaxInferredPerSession = 1
			h.rebuild()
			openPR(9)
			h.bindings = []registry.Binding{inferred(s1, 9)}
			h.observe(s1, 9)
			register(s2, t0.Add(-time.Hour))
			openPR(1)
			claim(s1, 1)
			claim(s2, 1)

			round(ctx)

			Expect(bindings()).To(ConsistOf(inferred(s1, 9)))
			Expect(reads()).To(BeEmpty(), "no other claimant is tried")
		})

	It("does not bind a thread opted out under the name a transcript uses, which GitHub now calls another",
		func(ctx SpecContext) {
			openPR(1)
			old := forge.ThreadRef{Host: "github.com", Repo: "octo/old-name", Number: 1}
			readable[key(old)] = detection(1)
			optOuts = []forge.ThreadRef{old}
			created[s1] = []forge.ThreadRef{old}

			round(ctx)

			Expect(bindings()).To(BeEmpty())
		})

	It("skips a round whose transcript read runs out of time, and says so", func(ctx SpecContext) {
		h.cfg.LookupTimeout = 20 * time.Millisecond
		h.rebuild()
		openPR(1)
		claim(s1, 1)
		h.lookup.LinkedStub = func(lctx context.Context) (map[string][]lookup.Reference, error) {
			<-lctx.Done()
			return nil, lctx.Err()
		}

		h.cycle(ctx)

		Expect(reads()).To(BeEmpty())
		Expect(loudCount("ran out of time")).To(Equal(1))
		Expect(h.called()).To(ContainElement("flush"), "the sweep still runs")
	})

	It("warns of an invalid reference once in a run", func(ctx SpecContext) {
		created[s1] = []forge.ThreadRef{{Host: "github.com", Repo: "no-owner", Number: 1}}

		round(ctx)
		round(ctx)
		round(ctx)

		Expect(loudCount("invalid pull request references")).To(Equal(1))
	})

	It("infers nothing with no lookup", func(ctx SpecContext) {
		deps := h.deps()
		deps.Lookup = nil
		d, err := daemon.New(deps, h.cfg)
		Expect(err).NotTo(HaveOccurred())
		openPR(1)
		claim(s1, 1)

		Expect(d.Cycle(ctx)).To(Succeed())

		Expect(h.lookup.LinkedCallCount()).To(BeZero())
		Expect(reads()).To(BeEmpty())
	})

	It("uses what the transcripts gave when some could not be read, and logs no transcript text above debug",
		func(ctx SpecContext) {
			openPR(1)
			claim(s1, 1)
			h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
				return createdLinks(created), errors.New("unreadable: " + secretText)
			}

			h.cycle(ctx)

			Expect(bindings()).To(ConsistOf(inferred(s1, 1)))
			Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring(secretText)))
		})
})
