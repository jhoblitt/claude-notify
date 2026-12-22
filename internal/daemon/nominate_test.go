package daemon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// nominated is the binding a nomination makes of session to thread n as
// detection(n) names it.
func nominated(session string, n int) registry.Binding {
	b := binding(session, n, registry.Subscriber)
	b.Origin = registry.OriginCreation
	return b
}

// automatic is a subscriber binding of session to thread n as detection(n)
// names it, made without a command, by origin.
func automatic(session string, n int, origin registry.Origin) registry.Binding {
	b := binding(session, n, registry.Subscriber)
	b.Origin = origin
	return b
}

// v3Binding is a version 3 bindings file holding one binding of session s0
// to thread 1, in role, not made by a command.
func v3Binding(role string) string {
	return "version: 3\nbindings:\n" +
		"  - thread:\n      host: github.com\n      repo: octo/repo\n      number: 1\n" +
		"    node_id: PR_1\n    repo_id: R_repo\n    kind: 1\n    own: true\n    session: s0\n" +
		"    role: " + role + "\n    explicit: false\n    muted: false\n"
}

// createdAgo is detection(n), the account's open pull request, created age
// before t0.
func createdAgo(n int, age time.Duration) forge.Detection {
	d := detection(n)
	d.CreatedAt = t0.Add(-age)
	return d
}

// threadsOn returns a body naming threads ns of octo/repo on host.
func threadsOn(host string, ns ...int) []daemon.ThreadBody {
	out := make([]daemon.ThreadBody, len(ns))
	for i, n := range ns {
		out[i] = daemon.ThreadBody{Host: host, Repo: "octo/repo", Number: n}
	}
	return out
}

func nominateRequest(sessionID string, body daemon.NominateBody) control.Request {
	GinkgoHelper()
	raw, err := json.Marshal(body)
	Expect(err).NotTo(HaveOccurred())
	return control.Request{Op: control.OpNominate, Session: sessionID, Body: raw}
}

var _ = Describe("a thread a tool's output nominated", func() {
	const timeout = 5 * time.Second

	var (
		h *harness
		// readable maps a reference as asked for to what the host answers;
		// readErr to the error it fails with.
		readable map[string]forge.Detection
		readErr  map[string]error
		optOuts  []forge.ThreadRef
		// ownOptOuts are opt-outs of one session each; optOuts hold for every session.
		ownOptOuts []registry.OptOut
		// gate, when set, is called by every resolve before it answers.
		gate func(r forge.ThreadRef)
	)

	key := func(r forge.ThreadRef) string { return fmt.Sprintf("%s#%d", strings.ToLower(r.Repo), r.Number) }

	register := func(id string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.regs[id] = session.Registration{ID: id, RegisteredAt: t0.Add(-time.Hour)}
	}

	readableAs := func(d forge.Detection) {
		h.mu.Lock()
		defer h.mu.Unlock()
		readable[key(d.Ref)] = d
	}

	reads := func() int { return h.forge.ResolveCallCount() }

	bindings := func() []registry.Binding {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.bindings)
	}

	nominate := func(ctx context.Context, sessionID string, ns ...int) control.Response {
		GinkgoHelper()
		return h.d.Handle(ctx, nominateRequest(sessionID, daemon.NominateBody{Threads: threadsOn("github.com", ns...)}))
	}

	judge := func(ctx context.Context) { h.d.JudgeDue(ctx) }

	// tens returns the ten numbers from first.
	tens := func(first int) []int {
		out := make([]int, 10)
		for i := range out {
			out[i] = first + i
		}
		return out
	}

	BeforeEach(func() {
		h = newHarness()
		readable, readErr, optOuts, ownOptOuts, gate = map[string]forge.Detection{}, map[string]error{}, nil, nil, nil
		h.store.OptedOutStub = func(session string, t forge.ThreadRef) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return optedOut(optOuts, ownOptOuts, session, t)
		}
		h.forge.ResolveStub = func(_ context.Context, r forge.ThreadRef) (forge.Detection, error) {
			h.log("resolve:%s", key(r))
			if gate != nil {
				gate(r)
			}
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
		// Bind keeps the registry's rules: no inferred binding over an
		// opt-out, and a session's binding to a thread replaced, not doubled.
		h.store.BindStub = func(b registry.Binding) error {
			h.log("bind:%s", b.Session)
			h.mu.Lock()
			defer h.mu.Unlock()
			if !b.Explicit() && optedOut(optOuts, ownOptOuts, b.Session, b.Thread) {
				return registry.ErrOptedOut
			}
			if i := slices.IndexFunc(h.bindings, func(o registry.Binding) bool {
				return o.Session == b.Session && o.Thread == b.Thread
			}); i >= 0 {
				h.bindings[i] = b
				return nil
			}
			h.bindings = append(h.bindings, b)
			return nil
		}
		register(s1)
	})

	// subscribe has session subscribe to thread n by command.
	subscribe := func(ctx context.Context, sessionID string, n int) control.Response {
		GinkgoHelper()
		raw, err := json.Marshal(daemon.ThreadBody{Repo: "octo/repo", Number: n})
		Expect(err).NotTo(HaveOccurred())
		return h.d.Handle(ctx, control.Request{Op: control.OpBind, Session: sessionID, Body: raw})
	}

	// add adds bs to the bindings.
	add := func(bs ...registry.Binding) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.bindings = append(h.bindings, bs...)
	}

	const refusedLine = `"msg":"nominated thread not bound","thread":"github.com/octo/repo#1",` +
		`"reason":"bound automatically or opted out"`

	It("is bound to the session, as inference binds, when the account opened it 9 minutes ago; "+
		"the request reads nothing, and the sweep that follows baselines it", func(ctx SpecContext) {
		readableAs(createdAgo(1, 9*time.Minute))

		Expect(nominate(ctx, s1, 1)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
		Expect(reads()).To(BeZero(), "the request only queues")
		judge(ctx)

		Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
		Expect(h.logs.String()).To(ContainSubstring(`"level":"INFO","msg":"session subscribed automatically","session":"s1",` +
			`"thread":"github.com/octo/repo#1","origin":"creation"}`))
		h.mu.Lock()
		h.dets[node(1)] = detection(1)
		h.checks[node(1)] = forge.HeadChecks{HeadOID: head1, Checks: green}
		h.contents[node(1)] = content()
		h.mu.Unlock()
		h.cycle(ctx)
		_, baselined := h.records[recordKey{s1, ref(1)}]
		Expect(baselined).To(BeTrue())
	})

	DescribeTable("is not bound, and not read again",
		func(ctx SpecContext, mutate func(d *forge.Detection)) {
			d := createdAgo(1, 9*time.Minute)
			mutate(&d)
			readableAs(d)

			nominate(ctx, s1, 1)
			judge(ctx)
			nominate(ctx, s1, 1)
			judge(ctx)

			Expect(bindings()).To(BeEmpty())
			Expect(reads()).To(Equal(1))
			Expect(loudLogs(h.logs.String())).To(BeEmpty())
		},
		Entry("when it was created 11 minutes ago", func(d *forge.Detection) { d.CreatedAt = t0.Add(-11 * time.Minute) }),
		Entry("when another account opened it", func(d *forge.Detection) { d.ViewerIsAuthor = false }),
		Entry("when it is closed", func(d *forge.Detection) { d.State = "CLOSED" }),
		Entry("when its creation time is unknown", func(d *forge.Detection) { d.CreatedAt = time.Time{} }),
		Entry("when it is an issue", func(d *forge.Detection) { d.Kind, d.HeadOID, d.Rollup = forge.Issue, "", "" }),
		Entry("when it was created far ahead of the daemon's clock", func(d *forge.Detection) { d.CreatedAt = t0.Add(time.Hour) }),
		Entry("when it was created 11 minutes ahead of the daemon's clock", func(d *forge.Detection) {
			d.CreatedAt = t0.Add(11 * time.Minute)
		}),
	)

	DescribeTable("is not bound, nor read, for any session, when a session is subscribed to it automatically",
		func(ctx SpecContext, held registry.Binding) {
			register(s2)
			readableAs(createdAgo(1, time.Minute))
			add(held)

			nominate(ctx, s1, 1)
			judge(ctx)
			nominate(ctx, s2, 1)

			Expect(h.d.Queued()).To(BeZero(), "the thread is settled for every session")
			Expect(reads()).To(BeZero())
			Expect(bindings()).To(ConsistOf(held))
			Expect(h.logs.String()).To(ContainSubstring(refusedLine))
		},
		Entry("at its creation", automatic("s0", 1, registry.OriginCreation)),
		Entry("from its transcript", automatic("s0", 1, registry.OriginTranscript)),
		Entry("from its commits", automatic("s0", 1, registry.OriginCommitted)),
		Entry("as a backport", func() registry.Binding {
			b := automatic("s0", 1, registry.OriginBackport)
			b.BackportOf, b.Basis = 9, registry.BasisCommitted
			return b
		}()),
		Entry("from a private fork", automatic("s0", 1, registry.OriginFork)),
		Entry("by a path an earlier version did not record", automatic("s0", 1, registry.OriginUnknown)),
		Entry("muted", func() registry.Binding {
			b := automatic("s0", 1, registry.OriginCreation)
			b.Muted = true
			return b
		}()),
	)

	It("is not bound when a session is subscribed to it automatically under another name", func(ctx SpecContext) {
		readableAs(createdAgo(1, time.Minute))
		renamed := automatic(s2, 1, registry.OriginTranscript)
		renamed.Thread.Repo = "octo/old-name"
		add(renamed)

		nominate(ctx, s1, 1)
		judge(ctx)

		Expect(reads()).To(Equal(1))
		Expect(bindings()).To(ConsistOf(renamed))
	})

	Describe("beside other sessions' bindings by command", func() {
		BeforeEach(func() {
			register(s2)
			register("s3")
			readableAs(createdAgo(1, time.Minute))
		})

		It("is bound beside a session subscribed to it by command, whose binding stays; then that automatic "+
			"binding refuses a third session's nomination", func(ctx SpecContext) {
			h.bind(s2, 1, registry.Subscriber)

			nominate(ctx, s1, 1)
			judge(ctx)
			Expect(bindings()).To(ConsistOf(binding(s2, 1, registry.Subscriber), nominated(s1, 1)))

			nominate(ctx, "s3", 1)
			Expect(h.d.Queued()).To(BeZero(), "the thread is settled for every session once bound automatically")
			h.rebuild()
			nominate(ctx, "s3", 1)
			judge(ctx)

			Expect(bindings()).To(ConsistOf(binding(s2, 1, registry.Subscriber), nominated(s1, 1)))
			Expect(reads()).To(Equal(1), "the third session's nomination is refused without a read, after a restart too")
			Expect(h.logs.String()).To(ContainSubstring(refusedLine))
		})

		DescribeTable("is bound beside a session watching it",
			func(ctx SpecContext, watcher registry.Binding) {
				add(watcher)

				nominate(ctx, s1, 1)
				judge(ctx)

				Expect(bindings()).To(ConsistOf(watcher, nominated(s1, 1)))
				Expect(reads()).To(Equal(1))
			},
			Entry("by command", binding(s2, 1, registry.Watcher)),
			Entry("as a version 3 file's watcher not made by a command reads", func() registry.Binding {
				b := binding(s2, 1, registry.Watcher)
				b.Origin = registry.OriginUnknown
				return b
			}()),
		)

		It("keeps a session bound automatically when another subscribes by command, and its binding still "+
			"refuses a third session's", func(ctx SpecContext) {
			nominate(ctx, s1, 1)
			judge(ctx)
			Expect(subscribe(ctx, s2, 1)).To(HaveField("OK", BeTrue()))

			h.rebuild()
			nominate(ctx, "s3", 1)
			judge(ctx)

			explicit := nominated(s2, 1)
			explicit.Origin = registry.OriginCommand
			Expect(bindings()).To(ConsistOf(nominated(s1, 1), explicit))
			Expect(reads()).To(Equal(2), "the nomination's read and the command's; none for the third session")
			Expect(h.logs.String()).To(ContainSubstring(refusedLine), "the binding, not the run's memory, refuses it")
		})

		It("is refused for every session, unread, when a session's binding by command holds the nominated name "+
			"and an automatic binding of the same thread holds another", func(ctx SpecContext) {
			renamed := automatic("s0", 1, registry.OriginTranscript)
			renamed.Thread.Repo = "octo/old-name"
			add(binding(s2, 1, registry.Subscriber), renamed)

			nominate(ctx, s1, 1)
			judge(ctx)
			nominate(ctx, "s3", 1)

			Expect(h.d.Queued()).To(BeZero(), "the thread is settled for every session")
			Expect(reads()).To(BeZero())
			Expect(bindings()).To(ConsistOf(binding(s2, 1, registry.Subscriber), renamed))
			Expect(h.logs.String()).To(ContainSubstring(refusedLine))
		})

		It("stores a session's own automatic binding as made by command once it subscribes to it, "+
			"which then refuses no other session's once the run's answer is forgotten", func(ctx SpecContext) {
			nominate(ctx, s1, 1)
			judge(ctx)

			Expect(subscribe(ctx, s1, 1)).To(HaveField("OK", BeTrue()))
			Expect(h.store.BindArgsForCall(h.store.BindCallCount() - 1)).To(HaveField("Origin", registry.OriginCommand))

			h.rebuild()
			nominate(ctx, s2, 1)
			judge(ctx)

			explicit := nominated(s1, 1)
			explicit.Origin = registry.OriginCommand
			Expect(bindings()).To(ConsistOf(explicit, nominated(s2, 1)))
		})
	})

	DescribeTable("is not read for a session bound to it under the nominated name, again or ever, "+
		"and is bound to another session that names it",
		func(ctx SpecContext, own registry.Binding) {
			register(s2)
			readableAs(createdAgo(1, time.Minute))
			add(own)

			nominate(ctx, s1, 1)
			judge(ctx)
			nominate(ctx, s1, 1)
			Expect(h.d.Queued()).To(BeZero(), "the session's refusal is remembered")
			Expect(reads()).To(BeZero())

			nominate(ctx, s2, 1)
			judge(ctx)

			Expect(reads()).To(Equal(1))
			Expect(bindings()).To(ConsistOf(own, nominated(s2, 1)))
			Expect(h.logs.String()).To(ContainSubstring(refusedLine))
		},
		Entry("watching it", binding(s1, 1, registry.Watcher)),
		Entry("subscribed to it by command", binding(s1, 1, registry.Subscriber)),
	)

	It("is refused for a session bound to it under another name, that session alone, after the one read",
		func(ctx SpecContext) {
			register(s2)
			readableAs(createdAgo(1, time.Minute))
			renamed := binding(s1, 1, registry.Watcher)
			renamed.Thread.Repo = "octo/old-name"
			add(renamed)

			nominate(ctx, s1, 1)
			judge(ctx)
			nominate(ctx, s1, 1)
			Expect(h.d.Queued()).To(BeZero(), "the session's refusal is remembered")
			nominate(ctx, s2, 1)
			judge(ctx)

			Expect(reads()).To(Equal(2), "one read for each session's nomination")
			Expect(bindings()).To(ConsistOf(renamed, nominated(s2, 1)))
		})

	It("counts only a session's automatic bindings toward its cap", func(ctx SpecContext) {
		h.cfg.MaxInferredPerSession = 3
		h.rebuild()
		readableAs(createdAgo(1, time.Minute))
		readableAs(createdAgo(2, time.Minute))
		var held []registry.Binding
		for n := 21; n <= 25; n++ {
			held = append(held, binding(s1, n, registry.Subscriber))
		}
		held = append(held, nominated(s1, 11), nominated(s1, 12))
		add(held...)

		nominate(ctx, s1, 1)
		judge(ctx)
		nominate(ctx, s1, 2)
		judge(ctx)

		Expect(bindings()).To(ConsistOf(append(held, nominated(s1, 1))))
		Expect(reads()).To(Equal(1), "nothing is read for the session at its cap")
		Expect(h.logs.String()).To(ContainSubstring(`"reason":"session at its cap"`))
	})

	DescribeTable("judges a binding a version 3 file holds by how that file reads it",
		func(ctx SpecContext, v3 string, bound bool) {
			dir := filepath.Join(GinkgoT().TempDir(), "state")
			Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "bindings.yaml"), []byte(v3), 0o600)).To(Succeed())
			store, _, err := registry.Open(dir)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(store.Close)
			before := store.Bindings()
			Expect(before).To(HaveLen(1))
			h.store.BindingsStub, h.store.BindStub, h.store.OptedOutStub = store.Bindings, store.Bind, store.OptedOut
			readableAs(createdAgo(1, time.Minute))

			nominate(ctx, s1, 1)
			judge(ctx)

			if bound {
				Expect(store.Bindings()).To(ConsistOf(before[0], nominated(s1, 1)))
			} else {
				Expect(store.Bindings()).To(Equal(before))
				Expect(reads()).To(BeZero())
			}
		},
		Entry("a watcher with explicit: false blocks nothing", v3Binding("watcher"), true),
		Entry("an owner with explicit: false blocks as an automatic subscriber", v3Binding("owner"), false),
	)

	It("is not bound, nor read, when an opt-out is recorded for it", func(ctx SpecContext) {
		readableAs(createdAgo(1, time.Minute))
		optOuts = []forge.ThreadRef{ref(1)}

		nominate(ctx, s1, 1)
		judge(ctx)

		Expect(reads()).To(BeZero())
		Expect(bindings()).To(BeEmpty())
	})

	It("is not read for a session that opted out of it, again or ever, and is bound to another session that names it",
		func(ctx SpecContext) {
			register(s2)
			readableAs(createdAgo(1, time.Minute))
			ownOptOuts = []registry.OptOut{{Thread: ref(1), Session: s1}}

			nominate(ctx, s1, 1)
			judge(ctx)
			nominate(ctx, s1, 1)
			Expect(h.d.Queued()).To(BeZero(), "the session's refusal is remembered")
			judge(ctx)
			Expect(reads()).To(BeZero())
			Expect(bindings()).To(BeEmpty())

			nominate(ctx, s2, 1)
			judge(ctx)

			Expect(reads()).To(Equal(1))
			Expect(bindings()).To(ConsistOf(nominated(s2, 1)))
			Expect(loudLogs(h.logs.String())).NotTo(ContainElement(ContainSubstring(`"session":"s1"`)))
		})

	It("queues another session's nomination of a thread one session's waits for, and binds it when the first "+
		"session is refused for its opt-out under the name the host returns", func(ctx SpecContext) {
		register(s2)
		readableAs(createdAgo(1, time.Minute))
		old := forge.ThreadRef{Host: "github.com", Repo: "octo/old-name", Number: 1}
		h.mu.Lock()
		readable[key(old)] = createdAgo(1, time.Minute)
		h.mu.Unlock()
		ownOptOuts = []registry.OptOut{{Thread: ref(1), Session: s1}}
		body := daemon.NominateBody{Threads: []daemon.ThreadBody{{Host: "github.com", Repo: old.Repo, Number: 1}}}

		h.d.Handle(ctx, nominateRequest(s1, body))
		h.d.Handle(ctx, nominateRequest(s2, body))
		Expect(h.d.Queued()).To(Equal(2))
		judge(ctx)

		Expect(bindings()).To(ConsistOf(nominated(s2, 1)))
		Expect(reads()).To(Equal(2), "one read for each session's nomination")
		h.d.Handle(ctx, nominateRequest(s1, body))
		Expect(h.d.Queued()).To(BeZero(), "a subscribed thread is settled for every session")
	})

	It("is read once for two sessions' nominations waiting together, when that read answers it for every session",
		func(ctx SpecContext) {
			register(s2)
			readableAs(createdAgo(1, time.Hour))

			nominate(ctx, s1, 1)
			nominate(ctx, s2, 1)
			Expect(h.d.Queued()).To(Equal(2))
			judge(ctx)

			Expect(reads()).To(Equal(1))
			Expect(bindings()).To(BeEmpty())
			Expect(h.d.Queued()).To(BeZero())
		})

	It("is queued and read once for one session's two nominations of it at once, as a doubled hook sends them, "+
		"and not again once judged", func(ctx SpecContext) {
		readableAs(createdAgo(1, time.Minute))

		nominate(ctx, s1, 1)
		nominate(ctx, s1, 1)
		Expect(h.d.Queued()).To(Equal(1))
		judge(ctx)

		Expect(reads()).To(Equal(1))
		Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
		nominate(ctx, s1, 1)
		Expect(h.d.Queued()).To(BeZero())
	})

	It("is not queued for a session the daemon does not know", func(ctx SpecContext) {
		readableAs(createdAgo(1, time.Minute))

		Expect(nominate(ctx, "stranger", 1)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
		judge(ctx)

		Expect(reads()).To(BeZero())
		Expect(bindings()).To(BeEmpty())
	})

	It("is not read while the session is at its cap, and is bound once the cap frees", func(ctx SpecContext) {
		h.cfg.MaxInferredPerSession = 1
		h.rebuild()
		readableAs(createdAgo(1, time.Minute))
		held := nominated(s1, 2)
		h.mu.Lock()
		h.bindings = append(h.bindings, held)
		h.mu.Unlock()

		nominate(ctx, s1, 1)
		judge(ctx)
		Expect(reads()).To(BeZero())
		Expect(bindings()).To(ConsistOf(held))

		h.mu.Lock()
		h.bindings = nil
		h.mu.Unlock()
		nominate(ctx, s1, 1)
		judge(ctx)
		Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
	})

	It("is read again once after a failed read, later, and then never", func(ctx SpecContext) {
		readErr[key(ref(1))] = errors.New("transport failed " + secretText)

		nominate(ctx, s1, 1)
		judge(ctx)
		Expect(reads()).To(Equal(1))
		judge(ctx)
		Expect(reads()).To(Equal(1), "not before the retry is due")
		h.advance(time.Minute)
		judge(ctx)
		Expect(reads()).To(Equal(2))
		h.advance(time.Minute)
		judge(ctx)
		nominate(ctx, s1, 1)
		judge(ctx)

		Expect(reads()).To(Equal(2))
		Expect(bindings()).To(BeEmpty())
		Expect(strings.Join(loudLogs(h.logs.String()), "")).NotTo(ContainSubstring(secretText))
	})

	It("is bound by the read made again when that one succeeds", func(ctx SpecContext) {
		readErr[key(ref(1))] = errors.New("transport failed")
		readableAs(createdAgo(1, time.Minute))

		nominate(ctx, s1, 1)
		judge(ctx)
		delete(readErr, key(ref(1)))
		h.advance(time.Minute)
		judge(ctx)

		Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
	})

	It("waits at most 100 to a queue, 20 of them a session's, dropping the rest", func(ctx SpecContext) {
		for i := range 6 {
			id := fmt.Sprintf("s-%d", i)
			register(id)
			for first := 0; first < 20; first += 10 {
				Expect(nominate(ctx, id, tens(1000*(i+1)+first)...).OK).To(BeTrue())
			}
		}
		Expect(nominate(ctx, s1, tens(1)...).OK).To(BeTrue())
		judge(ctx)

		Expect(reads()).To(Equal(100))
		Expect(h.logs.String()).To(ContainSubstring(`"msg":"nominations waiting to be judged at their bound; dropped","count":10`))
	})

	It("lets a session flooding nominations make at most 20 wait and 60 reads an hour, "+
		"while another session's nomination is judged and bound", func(ctx SpecContext) {
		register(s2)
		readableAs(createdAgo(1, time.Minute))
		for n := 1000; n < 2500; n++ {
			readableAs(createdAgo(n, time.Hour))
		}
		for n := 3000; n < 3010; n++ {
			readableAs(createdAgo(n, time.Hour))
		}

		for i := range 50 {
			Expect(nominate(ctx, s1, tens(1000+10*i)...).OK).To(BeTrue())
			if i == 0 {
				judge(ctx)
				Expect(reads()).To(Equal(10), "the first ten are read")
			}
			if i == 25 {
				nominate(ctx, s2, 1)
			}
			h.advance(time.Second)
		}
		judge(ctx)

		Expect(bindings()).To(ConsistOf(nominated(s2, 1)))
		Expect(reads()).To(Equal(1+10+20), "ten read, then 20 waiting at once; the other session's one")
		for range 10 {
			for i := range 50 {
				nominate(ctx, s1, tens(2000+10*i)...)
			}
			judge(ctx)
		}
		Expect(reads()-1).To(Equal(60), "at most 60 reads for the flooding session in the hour")
		Expect(h.logs.String()).To(ContainSubstring(`"reason":"session's reads this hour spent"`))

		h.advance(time.Hour)
		nominate(ctx, s1, tens(3000)...)
		judge(ctx)
		Expect(reads()-1).To(Equal(70), "an hour later it reads again")
	})

	It("stops reading once its own reads bring the budget the last sweep saw below the floor", func(ctx SpecContext) {
		h.bind(s2, 5, registry.Watcher)
		h.observe(s2, 5)
		h.budget = forge.Budget{Remaining: h.cfg.BudgetFloor + 2, ResetAt: t0.Add(time.Hour)}
		h.cycle(ctx)
		for n := 10; n < 20; n++ {
			readableAs(createdAgo(n, time.Hour))
		}

		nominate(ctx, s1, tens(10)...)
		judge(ctx)
		Expect(reads()).To(Equal(3), "while the budget less its reads is at or above the floor")

		h.budget = forge.Budget{Remaining: 5000, ResetAt: t0.Add(time.Hour)}
		h.cycle(ctx)
		nominate(ctx, s1, tens(10)...)
		judge(ctx)
		Expect(reads()).To(Equal(10), "a sweep's new budget lets the rest be read")
	})

	DescribeTable("measures the ten minutes from when the nomination was received, however long it waited",
		func(ctx SpecContext, createdBeforeReceipt time.Duration, bound bool) {
			readableAs(createdAgo(1, createdBeforeReceipt))

			nominate(ctx, s1, 1)
			h.advance(15 * time.Minute)
			judge(ctx)

			if bound {
				Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
			} else {
				Expect(bindings()).To(BeEmpty())
			}
		},
		Entry("created 1 minute before: bound", time.Minute, true),
		Entry("created 11 minutes before: not bound", 11*time.Minute, false),
		Entry("created 9 minutes after, ahead of the clock: bound", -9*time.Minute, true),
		Entry("created 11 minutes after, ahead of the clock: not bound", -11*time.Minute, false),
	)

	It("reads a thread not found once more, and binds it when the second read finds it", func(ctx SpecContext) {
		nominate(ctx, s1, 1)
		judge(ctx)
		Expect(reads()).To(Equal(1))
		readableAs(createdAgo(1, time.Minute))
		h.advance(time.Minute)
		judge(ctx)

		Expect(reads()).To(Equal(2))
		Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
	})

	It("remembers nothing of a thread not found twice, so it is read and bound when named once it exists",
		func(ctx SpecContext) {
			nominate(ctx, s1, 1)
			judge(ctx)
			h.advance(time.Minute)
			judge(ctx)
			Expect(reads()).To(Equal(2))

			readableAs(createdAgo(1, time.Minute))
			nominate(ctx, s1, 1)
			judge(ctx)

			Expect(reads()).To(Equal(3))
			Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
		})

	It("forgets a session's read times once the hour has passed, though it never nominates again", func(ctx SpecContext) {
		register(s2)
		readableAs(createdAgo(1, time.Hour))
		readableAs(createdAgo(2, time.Hour))

		nominate(ctx, s2, 1)
		judge(ctx)
		Expect(h.d.ReadTimesHeld()).To(ConsistOf(s2))
		h.advance(time.Hour + time.Minute)
		nominate(ctx, s1, 2)
		judge(ctx)

		Expect(h.d.ReadTimesHeld()).To(ConsistOf(s1))
	})

	Describe("on a host whose provider panics", func() {
		// toyCreated is toy proposal n, the account's, open, created a minute
		// before t0.
		toyCreated := func(n int) forge.Detection {
			d := toyDetection(n)
			d.CreatedAt = t0.Add(-time.Minute)
			return d
		}

		nominateToy := func(ctx context.Context, ns ...int) control.Response {
			GinkgoHelper()
			body := daemon.NominateBody{}
			for _, n := range ns {
				body.Threads = append(body.Threads, daemon.ThreadBody{Host: toyHost, Repo: "octo/repo", Space: "change", Number: n})
			}
			return h.d.Handle(ctx, nominateRequest(s1, body))
		}

		It("takes a read that panicked as a failed one: read once more, then settled, nothing bound, "+
			"the next thread read and bound, and the panic's value in no log line", func(ctx SpecContext) {
			tr := toy.New().Reader(toyHost)
			h.addToy(tr, "toy-me")
			tr.Put(toyCreated(5), content())
			tr.Put(toyCreated(6), content())
			tr.Gate(panicIn("Resolve"))

			Expect(nominateToy(ctx, 5)).To(HaveField("OK", BeTrue()))
			judge(ctx)
			h.advance(time.Minute)
			judge(ctx)
			tr.Gate(nil)
			h.advance(time.Minute)
			nominateToy(ctx, 5, 6)
			judge(ctx)

			Expect(tr.Calls()).To(HaveExactElements("Resolve", "Resolve", "Resolve"))
			Expect(bindings()).To(ConsistOf(registry.Binding{
				Thread: toyRef(6), NodeID: toyNode(6), RepoID: "R_toy", Kind: forge.Change, Own: true, Session: s1,
				Role: registry.Subscriber, Origin: registry.OriginCreation,
			}))
			Expect(loudLogs(h.logs.String())).To(ContainElement(recovered("Resolve")))
			Expect(h.logs.String()).NotTo(ContainSubstring(panicText))
		})

		It("queues no reference whose check panicked, answers, and logs none of the panic's value", func(ctx SpecContext) {
			tr := toy.New().Reader(toyHost)
			h.extra = []daemon.Host{{Name: toyHost, Provider: panickyToy{toy.New(), "ValidRef"}, Reader: tr, Account: "toy-me"}}
			h.rebuild()
			tr.Put(toyCreated(5), content())

			Expect(nominateToy(ctx, 5)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			judge(ctx)

			Expect(tr.Calls()).To(BeEmpty())
			Expect(bindings()).To(BeEmpty())
			Expect(loudLogs(h.logs.String())).To(ContainElement(recovered("ValidRef")))
			Expect(h.logs.String()).NotTo(ContainSubstring(panicText))
		})
	})

	It("is not bound when the host answers it on another host", func(ctx SpecContext) {
		d := createdAgo(1, time.Minute)
		d.Ref.Host = "github.example.com"
		readableAs(d)

		nominate(ctx, s1, 1)
		judge(ctx)

		Expect(reads()).To(Equal(1))
		Expect(bindings()).To(BeEmpty())
		Expect(h.logs.String()).To(ContainSubstring(`"reason":"another host"`))
	})

	It("is not bound when the host answers it in another number space", func(ctx SpecContext) {
		reader := toy.New().Reader(toyHost)
		h.addToy(reader, "toy-me")
		asked := forge.ThreadRef{Host: toyHost, Repo: "fleet/east", Space: "change", Number: 5}
		reader.PutResolve(asked, forge.Detection{
			Ref: forge.ThreadRef{Host: toyHost, Repo: "fleet/east", Space: "issue", Number: 5}, NodeID: "T_5", RepoID: "R_fleet",
			Kind: forge.Issue, State: "active", ViewerIsAuthor: true, CreatedAt: t0.Add(-time.Minute),
		})

		h.d.Handle(ctx, nominateRequest(s1, daemon.NominateBody{Threads: []daemon.ThreadBody{
			{Host: toyHost, Repo: "fleet/east", Space: "change", Number: 5},
		}}))
		judge(ctx)

		Expect(reader.Calls()).To(ConsistOf("Resolve"))
		Expect(bindings()).To(BeEmpty())
		Expect(h.logs.String()).To(ContainSubstring(`"reason":"another space"`))
	})

	Describe("in a number space that holds no change", func() {
		// toyThread is toy thread n of fleet/east in space, the account's,
		// open, created a minute before t0.
		toyThread := func(space string, kind forge.ThreadKind, n int) forge.Detection {
			return forge.Detection{
				Ref:    forge.ThreadRef{Host: toyHost, Repo: "fleet/east", Space: space, Number: n},
				NodeID: fmt.Sprintf("T_%s_%d", space, n), RepoID: "R_fleet", Kind: kind, State: "active",
				ViewerIsAuthor: true, CreatedAt: t0.Add(-time.Minute),
			}
		}

		nominateOn := func(ctx context.Context, threads ...forge.ThreadRef) control.Response {
			GinkgoHelper()
			body := daemon.NominateBody{}
			for _, t := range threads {
				body.Threads = append(body.Threads, daemon.ThreadBody{Host: t.Host, Repo: t.Repo, Space: t.Space, Number: t.Number})
			}
			return h.d.Handle(ctx, nominateRequest(s1, body))
		}

		It("is counted as not valid, never queued and never read", func(ctx SpecContext) {
			reader := toy.New().Reader(toyHost)
			h.addToy(reader, "toy-me")
			var refs []forge.ThreadRef
			for n := 1; n <= 10; n++ {
				ticket := toyThread("issue", forge.Issue, n)
				reader.Put(ticket, forge.Content{})
				refs = append(refs, ticket.Ref)
			}

			resp := nominateOn(ctx, refs...)
			queued := h.d.Queued()
			judge(ctx)

			Expect(resp).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			Expect(queued).To(BeZero())
			Expect(reader.Calls()).To(BeEmpty())
			Expect(bindings()).To(BeEmpty())
			Expect(h.logs.String()).To(ContainSubstring(`"msg":"nominated threads not on a configured host or not valid there","count":10`))
		})

		It("leaves the change of the same number read and bound", func(ctx SpecContext) {
			reader := toy.New().Reader(toyHost)
			h.addToy(reader, "toy-me")
			ticket, proposal := toyThread("issue", forge.Issue, 5), toyThread("change", forge.Change, 5)
			reader.Put(ticket, forge.Content{})
			reader.Put(proposal, forge.Content{})

			nominateOn(ctx, ticket.Ref, proposal.Ref)
			judge(ctx)

			Expect(reader.Calls()).To(HaveExactElements("Resolve"))
			Expect(bindings()).To(ConsistOf(registry.Binding{
				Thread: proposal.Ref, NodeID: proposal.NodeID, RepoID: "R_fleet", Kind: forge.Change, Own: true, Session: s1,
				Role: registry.Subscriber, Origin: registry.OriginCreation,
			}))
			Expect(h.logs.String()).To(ContainSubstring(`"msg":"nominated threads not on a configured host or not valid there","count":1`))
		})
	})

	It("is neither queued nor read with inference off", func(ctx SpecContext) {
		h.cfg.InferOff = true
		h.rebuild()
		readableAs(createdAgo(1, time.Minute))

		Expect(nominate(ctx, s1, 1)).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
		judge(ctx)

		Expect(reads()).To(BeZero())
		Expect(bindings()).To(BeEmpty())
		Expect(h.logs.String()).To(ContainSubstring(`"msg":"binding at creation is off; nominated threads not judged"`))
	})

	It("is bound with inference on and no transcripts to read, as for another configuration directory", func(ctx SpecContext) {
		deps := h.deps()
		deps.Lookup = nil
		d, err := daemon.New(deps, h.cfg)
		Expect(err).NotTo(HaveOccurred())
		h.d = d
		readableAs(createdAgo(1, time.Minute))

		nominate(ctx, s1, 1)
		judge(ctx)

		Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
	})

	It("forgets the oldest judged reference past the bound, and reads it again when nominated", func(ctx SpecContext) {
		h.d.LimitJudged(2)
		for n := 1; n <= 3; n++ {
			readableAs(createdAgo(n, time.Hour))
		}

		nominate(ctx, s1, 1, 2, 3)
		judge(ctx)
		nominate(ctx, s1, 1, 2, 3)
		judge(ctx)

		Expect(h.called()).To(HaveExactElements(
			"resolve:octo/repo#1", "resolve:octo/repo#2", "resolve:octo/repo#3", "resolve:octo/repo#1"))
	})

	DescribeTable("is bound to the session the transcript path names when the session id is not one the daemon knows",
		func(ctx SpecContext, transcript string) {
			readableAs(createdAgo(1, time.Minute))

			h.d.Handle(ctx, nominateRequest("unknown-id", daemon.NominateBody{
				Threads: threadsOn("github.com", 1), Transcript: transcript, Agent: "agent-a1", AgentType: "Explore",
			}))
			judge(ctx)

			Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
			Expect(h.logs.String()).To(ContainSubstring(`"msg":"threads nominated","session":"unknown-id","transcript_session":`))
			Expect(h.logs.String()).To(ContainSubstring(`"agent":"agent-a1","agent_type":"Explore"`))
		},
		Entry("a session's own transcript", "/home/u/.claude/projects/-work/s1.jsonl"),
		Entry("a subagent's transcript", "/home/u/.claude/projects/-work/s1/subagents/agent-a1.jsonl"),
	)

	DescribeTable("is refused when the request is malformed or over its bounds, and reads nothing",
		func(ctx SpecContext, sessionID, body, outcome string) {
			resp := h.d.Handle(ctx, control.Request{Op: control.OpNominate, Session: sessionID, Body: json.RawMessage(body)})
			judge(ctx)

			Expect(resp).To(Equal(control.Response{Outcome: outcome}))
			Expect(reads()).To(BeZero())
		},
		Entry("not JSON", s1, `{`, daemon.OutcomeBadBody),
		Entry("no threads", s1, `{"threads":[]}`, daemon.OutcomeBadBody),
		Entry("eleven threads", s1, func() string {
			raw, err := json.Marshal(daemon.NominateBody{Threads: threadsOn("github.com", 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11)})
			Expect(err).NotTo(HaveOccurred())
			return string(raw)
		}(), daemon.OutcomeBadBody),
		Entry("a thread naming no host", s1, `{"threads":[{"repo":"octo/repo","number":1}]}`, daemon.OutcomeBadBody),
		Entry("a transcript path over its bound", s1,
			`{"threads":[{"host":"github.com","repo":"octo/repo","number":1}],"transcript":"`+strings.Repeat("a", 5000)+`"}`,
			daemon.OutcomeBadBody),
		Entry("no session and no transcript", "", `{"threads":[{"host":"github.com","repo":"octo/repo","number":1}]}`,
			daemon.OutcomeNoSession),
	)

	It("queues nothing on a host that is not configured or not valid there, and logs none of it", func(ctx SpecContext) {
		h.d.Handle(ctx, nominateRequest(s1, daemon.NominateBody{Threads: []daemon.ThreadBody{
			{Host: "gitlab.example", Repo: "octo/repo", Number: 1},
			{Host: "github.com", Repo: "octo/repo\n" + secretText, Number: 2},
			{Host: "github.com", Repo: "octo/repo", Space: "merge_request", Number: 3},
		}}))
		judge(ctx)

		Expect(reads()).To(BeZero())
		Expect(h.logs.String()).NotTo(ContainSubstring(secretText))
		Expect(h.logs.String()).NotTo(ContainSubstring("gitlab.example"))
		Expect(h.logs.String()).To(ContainSubstring(`"msg":"nominated threads not on a configured host or not valid there","count":3`))
	})

	It("queues no thread its host's declaration does not find well formed, and judges the one beside it",
		func(ctx SpecContext) {
			readableAs(createdAgo(1, time.Minute))

			Expect(h.d.Handle(ctx, nominateRequest(s1, daemon.NominateBody{Threads: []daemon.ThreadBody{
				{Host: "github.com", Repo: "octo/repo", Number: 3, Ident: "x"},
				{Host: "github.com", Repo: "octo/repo", Ident: "x"},
				{Host: "github.com", Repo: "octo/repo", Number: 1},
			}}))).To(Equal(control.Response{OK: true, Outcome: daemon.OutcomeOK}))
			judge(ctx)

			Expect(h.called()).To(ContainElement("resolve:octo/repo#1"))
			Expect(reads()).To(Equal(1), "only the well-formed thread is read")
			Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
			Expect(h.logs.String()).To(ContainSubstring(
				`"msg":"nominated threads not on a configured host or not valid there","count":2`))
		})

	It("is not read while its host's budget is known to be below the floor", func(ctx SpecContext) {
		h.bind(s2, 5, registry.Watcher)
		h.observe(s2, 5)
		h.budget = forge.Budget{Remaining: h.cfg.BudgetFloor - 1, ResetAt: t0.Add(time.Hour)}
		h.cycle(ctx)
		readableAs(createdAgo(1, time.Minute))

		nominate(ctx, s1, 1)
		judge(ctx)

		Expect(reads()).To(BeZero())
	})

	It("is not read on a host that is unavailable", func(ctx SpecContext) {
		reader := toy.New().Reader(toyHost)
		h.extra = append(h.extra, daemon.Host{Name: toyHost, Provider: toy.New(), Reader: reader, Unavailable: true})
		h.rebuild()

		h.d.Handle(ctx, nominateRequest(s1, daemon.NominateBody{Threads: []daemon.ThreadBody{
			{Host: toyHost, Repo: "fleet/east", Space: "change", Number: 5},
		}}))
		judge(ctx)

		Expect(reader.Calls()).To(BeEmpty())
	})

	It("is bound on a host of another provider, by its own number space", func(ctx SpecContext) {
		reader := toy.New().Reader(toyHost)
		h.addToy(reader, "toy-me")
		proposal := forge.Detection{
			Ref: forge.ThreadRef{Host: toyHost, Repo: "fleet/east", Space: "change", Number: 5}, NodeID: "T_5", RepoID: "R_fleet",
			Kind: forge.Change, State: "active", ViewerIsAuthor: true, CreatedAt: t0.Add(-time.Minute),
		}
		reader.Put(proposal, forge.Content{})

		h.d.Handle(ctx, nominateRequest(s1, daemon.NominateBody{Threads: []daemon.ThreadBody{
			{Host: toyHost, Repo: "fleet/east", Space: "change", Number: 5},
		}}))
		judge(ctx)

		Expect(bindings()).To(ConsistOf(registry.Binding{
			Thread: proposal.Ref, NodeID: "T_5", RepoID: "R_fleet", Kind: forge.Change, Own: true, Session: s1, Role: registry.Subscriber,
			Origin: registry.OriginCreation,
		}))
	})

	Describe("beside automatic binding from the transcripts", func() {
		BeforeEach(func() {
			register(s2)
			readableAs(createdAgo(1, time.Minute))
		})

		It("leaves inference finding a session subscribed to the thread when it binds first", func(ctx SpecContext) {
			h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
				return createdLinks(map[string][]forge.ThreadRef{s2: {ref(1)}}), nil
			}
			nominate(ctx, s1, 1)
			judge(ctx)
			h.cycle(ctx)

			Expect(bindings()).To(ConsistOf(nominated(s1, 1)))
			Expect(reads()).To(Equal(1), "inference settles a thread subscribed to by name without a read")
		})

		It("finds a session subscribed to the thread, without a read, when inference binds first", func(ctx SpecContext) {
			h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
				return createdLinks(map[string][]forge.ThreadRef{s2: {ref(1)}}), nil
			}
			h.cycle(ctx)
			nominate(ctx, s1, 1)
			judge(ctx)

			Expect(bindings()).To(ConsistOf(inferred(s2, 1)))
			Expect(reads()).To(Equal(1))
		})

		It("binds exactly one of two sessions when the nomination worker and an inference round read the thread "+
			"at once, whichever binds first, and refuses the other for the thread", func(ctx SpecContext) {
			register("s3")
			h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
				return createdLinks(map[string][]forge.ThreadRef{s2: {ref(1)}}), nil
			}
			arrived, both := make(chan struct{}, 2), make(chan struct{})
			gate = func(r forge.ThreadRef) {
				if r.Number == 1 {
					arrived <- struct{}{}
					<-both
				}
			}
			nominate(ctx, s1, 1)
			judged, swept := make(chan struct{}), make(chan struct{})
			go func() {
				defer GinkgoRecover()
				defer close(judged)
				judge(ctx)
			}()
			go func() {
				defer GinkgoRecover()
				defer close(swept)
				h.cycle(ctx)
			}()
			for range 2 {
				Eventually(arrived).WithTimeout(timeout).Should(Receive(), "both paths read before either binds")
			}
			close(both)
			Eventually(judged).WithTimeout(timeout).Should(BeClosed())
			Eventually(swept).WithTimeout(timeout).Should(BeClosed())
			gate = nil

			Expect(bindings()).To(HaveExactElements(BeElementOf(nominated(s1, 1), inferred(s2, 1))))
			if bindings()[0].Session == s2 {
				Expect(h.logs.String()).To(ContainSubstring(refusedLine), "the nomination is refused for the thread")
			}
			nominate(ctx, "s3", 1)
			Expect(h.d.Queued()).To(BeZero(), "the thread is settled for every session's nomination")
			h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
				return createdLinks(map[string][]forge.ThreadRef{s2: {ref(1)}, "s3": {ref(1)}}), nil
			}
			h.advance(h.cfg.InferEvery)
			h.cycle(ctx)
			Expect(reads()).To(Equal(2), "no later read for either path")
			Expect(bindings()).To(HaveLen(1))
		})
	})

	It("is read holding no daemon lock: a blocked read neither blocks a subscribe nor a status", func(ctx SpecContext) {
		readableAs(createdAgo(1, time.Minute))
		readableAs(detection(2))
		entered, release := make(chan struct{}), make(chan struct{})
		gate = func(r forge.ThreadRef) {
			if r.Number == 1 {
				close(entered)
				<-release
			}
		}
		nominate(ctx, s1, 1)
		judged := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			defer close(judged)
			judge(ctx)
		}()
		Eventually(entered).WithTimeout(timeout).Should(BeClosed())

		raw, err := json.Marshal(daemon.ThreadBody{Repo: "octo/repo", Number: 2})
		Expect(err).NotTo(HaveOccurred())
		bound := make(chan control.Response, 1)
		go func() { bound <- h.d.Handle(ctx, control.Request{Op: control.OpBind, Session: s2, Body: raw}) }()
		Eventually(bound).WithTimeout(timeout).Should(Receive(HaveField("OK", BeTrue())))
		status := make(chan control.Response, 1)
		go func() { status <- h.d.Handle(ctx, control.Request{Op: control.OpStatus}) }()
		Eventually(status).WithTimeout(timeout).Should(Receive(HaveField("OK", BeTrue())))

		close(release)
		Eventually(judged).WithTimeout(timeout).Should(BeClosed())
		Expect(bindings()).To(ContainElement(nominated(s1, 1)))
	})

	It("is judged by the worker Run starts, which waits for a retry through its timer", func(ctx SpecContext) {
		fire := make(chan time.Time)
		waits := make(chan time.Duration, 4)
		h.d.SetAfter(func(d time.Duration) <-chan time.Time {
			waits <- d
			return fire
		})
		readErr[key(ref(1))] = errors.New("transport failed")
		readableAs(createdAgo(1, time.Minute))
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.d.JudgeNominations(workerCtx)
		}()
		DeferCleanup(func() {
			stop()
			Eventually(done).WithTimeout(timeout).Should(BeClosed())
		})

		nominate(ctx, s1, 1)
		Eventually(waits).WithTimeout(timeout).Should(Receive(Equal(30 * time.Second)))
		h.mu.Lock()
		delete(readErr, key(ref(1)))
		h.mu.Unlock()
		h.advance(time.Minute)
		fire <- t0

		Eventually(bindings).WithTimeout(timeout).Should(ConsistOf(nominated(s1, 1)))
	})
})
