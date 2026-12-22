package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// demoFork is the private fork of the made-up advisory on octo/demo, as
// GitHub names it.
const demoFork = "octo/demo-ghsa-2c3m-9v4x-q7rw"

// The sessions of the fork rule's specs: A, B and C registered, E exited
// with its bindings kept, D outside the set.
const (
	sesA = "sa"
	sesB = "sb"
	sesC = "sc"
	sesD = "sd"
	sesE = "se"
)

// forkMadeMsg and forkRecordedMsg are the fork rule's two info lines.
const (
	forkMadeMsg     = "subject bound to a session subscribed to a thread in its private fork"
	forkRecordedMsg = "private fork recorded on the session's binding to the subject"
	forkFailedMsg   = "reading a subject a private fork names failed; trying again later"
	forkGaveUpMsg   = "reading a subject a private fork names failed too often; not tried again until the daemon restarts"
)

// fromFork is the binding the fork rule makes of session to the advisory on
// octo/demo.
func fromFork(session string) registry.Binding {
	return registry.Binding{
		Thread: advisoryThread(), NodeID: advisoryNode, RepoID: demoRepoID, Kind: forge.Advisory,
		Session: session, Role: registry.Subscriber, Origin: registry.OriginFork, Basis: registry.BasisFork,
	}
}

// byCommand is session's binding to the advisory on octo/demo that
// subscribe made.
func byCommand(session string) registry.Binding {
	b := fromFork(session)
	b.Origin, b.Basis = registry.OriginCommand, ""
	return b
}

// refName keys a reference as the fork rule's reader stub reads it.
func refName(r forge.ThreadRef) string {
	return fmt.Sprintf("%s/%s/%s#%s%d", strings.ToLower(r.Host), strings.ToLower(r.Repo), r.Space, r.Ident, r.Number)
}

var _ = Describe("an advisory bound to the sessions subscribed to a pull request in its private fork", func() {
	var (
		h *harness
		// readable maps a reference to what its host answers; readErr to
		// the error it fails with.
		readable map[string]forge.Detection
		readErr  map[string]error
		// optOuts are opt-outs of one session each.
		optOuts []registry.OptOut
		// bindErr, when set, fails every write of a binding.
		bindErr error
		// created are the pull requests the transcripts show each session
		// created.
		created map[string][]forge.ThreadRef
	)

	reads := func() []string {
		var out []string
		for i := range h.forge.ResolveCallCount() {
			_, r := h.forge.ResolveArgsForCall(i)
			out = append(out, refName(r))
		}
		return out
	}

	bindings := func() []registry.Binding {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Clone(h.bindings)
	}

	// onAdvisory returns the bindings to the advisory on octo/demo.
	onAdvisory := func() []registry.Binding {
		return slices.DeleteFunc(bindings(), func(b registry.Binding) bool { return b.NodeID != advisoryNode })
	}

	hold := func(bs ...registry.Binding) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.bindings = append(h.bindings, bs...)
		for _, b := range bs {
			if b.Kind == forge.Change {
				h.dets[b.NodeID] = forge.Detection{
					Ref: b.Thread, NodeID: b.NodeID, RepoID: b.RepoID, Kind: forge.Change, State: "OPEN",
					UpdatedAt: t0.Add(-time.Hour), HeadOID: head1, Rollup: "SUCCESS",
				}
				h.checks[b.NodeID] = forge.HeadChecks{HeadOID: head1, Checks: green}
				h.contents[b.NodeID] = content()
			}
		}
	}

	// answer has the host answer det for its own reference, and the sweep
	// detect it.
	answer := func(det forge.Detection) {
		h.mu.Lock()
		defer h.mu.Unlock()
		readable[refName(det.Ref)] = det
		h.dets[det.NodeID] = det
		h.contents[det.NodeID] = content()
	}

	register := func(ids ...string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, id := range ids {
			h.regs[id] = session.Registration{ID: id, RegisteredAt: t0.Add(-time.Hour)}
		}
	}

	// round runs a cycle InferEvery after the last, so a round is due.
	round := func(ctx context.Context) {
		GinkgoHelper()
		h.advance(h.cfg.InferEvery)
		h.cycle(ctx)
	}

	loudLines := func() string { return strings.Join(loudLogs(h.logs.String()), "") }

	// sixAdvisories replaces the bindings with A's subscriber bindings to a
	// pull request in each of six advisories' private forks, each advisory
	// naming its fork, and returns the advisories' references in key order.
	sixAdvisories := func() []forge.ThreadRef {
		h.mu.Lock()
		h.bindings = nil
		h.mu.Unlock()
		ids := []string{
			"GHSA-2c3m-9v4x-q7r2", "GHSA-2c3m-9v4x-q7r3", "GHSA-2c3m-9v4x-q7r4",
			"GHSA-2c3m-9v4x-q7r5", "GHSA-2c3m-9v4x-q7r6", "GHSA-2c3m-9v4x-q7r7",
		}
		var refs []forge.ThreadRef
		for i, id := range ids {
			repoID := fmt.Sprintf("R_kgDOfork%d", i)
			hold(forkPR(sesA, "octo/demo-"+strings.ToLower(id), repoID, i+1, registry.Subscriber))
			det := demoAdvisory(repoID)
			det.Ref.Ident, det.NodeID = id, demoRepoID+"/"+id
			answer(det)
			refs = append(refs, det.Ref)
		}
		return refs
	}

	// failWith makes every read of the advisory on octo/demo fail with err.
	failWith := func(err error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		readErr[refName(advisoryThread())] = err
	}

	BeforeEach(func() {
		h = newHarness()
		readable, readErr, optOuts, bindErr, created = map[string]forge.Detection{}, map[string]error{}, nil, nil,
			map[string][]forge.ThreadRef{}
		h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			return createdLinks(created), nil
		}
		h.store.OptedOutStub = func(session string, t forge.ThreadRef) bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return optedOut(nil, optOuts, session, t)
		}
		h.forge.ResolveStub = func(_ context.Context, r forge.ThreadRef) (forge.Detection, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if err := readErr[refName(r)]; err != nil {
				return forge.Detection{}, err
			}
			if d, ok := readable[refName(r)]; ok {
				return d, nil
			}
			return forge.Detection{}, fmt.Errorf("resolving: %s: %w", secretText, forge.ErrNotFound)
		}
		// Bind keeps the registry's rules: a session's binding to a thread
		// is replaced, and no automatic binding goes over an opt-out.
		h.store.BindStub = func(b registry.Binding) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if bindErr != nil {
				return bindErr
			}
			i := slices.IndexFunc(h.bindings, func(o registry.Binding) bool {
				return o.Session == b.Session && o.Thread == b.Thread
			})
			if !b.Explicit() && optedOut(nil, optOuts, b.Session, b.Thread) &&
				(i < 0 || h.bindings[i].NodeID != b.NodeID) {
				return registry.ErrOptedOut
			}
			if i >= 0 {
				h.bindings[i] = b
			} else {
				h.bindings = append(h.bindings, b)
			}
			return nil
		}
		register(sesA, sesB, sesC)
		hold(
			forkPR(sesA, demoFork, forkRepoID, 4, registry.Subscriber),
			forkPR(sesB, demoFork, forkRepoID, 4, registry.Subscriber),
			forkPR(sesC, demoFork, forkRepoID, 4, registry.Watcher),
			forkPR(sesE, demoFork, forkRepoID, 4, registry.Subscriber),
		)
		answer(demoAdvisory(forkRepoID))
	})

	It("binds every session subscribed to the pull request, an exited one included, and not its watcher, "+
		"with one read, and reads it no more", func(ctx SpecContext) {
		h.cycle(ctx)
		round(ctx)

		Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesB), fromFork(sesE)))
		Expect(h.store.BindCallCount()).To(Equal(3), "no other session is given it")
		Expect(reads()).To(Equal([]string{refName(advisoryThread())}))
		Expect(int(fromFork(sesA).Kind)).To(Equal(3))
		for _, s := range []string{sesA, sesB, sesE} {
			Expect(h.logs.String()).To(ContainSubstring(`"level":"INFO","msg":"` + forkMadeMsg + `","session":"` + s +
				`","thread":"github.com/octo/demo#GHSA-2c3m-9v4x-q7rw","origin":"fork"}`))
		}
	})

	It("gives each its own unmuted binding, which its next sweep baselines", func(ctx SpecContext) {
		h.cycle(ctx)

		for _, s := range []string{sesA, sesB} {
			_, baselined := h.records[recordKey{s, advisoryThread()}]
			Expect(baselined).To(BeTrue(), "the binding of %s has a record", s)
		}
	})

	It("says the account opened an advisory it created", func(ctx SpecContext) {
		own := demoAdvisory(forkRepoID)
		own.ViewerIsAuthor = true
		answer(own)

		h.cycle(ctx)

		b := fromFork(sesA)
		b.Own = true
		Expect(onAdvisory()).To(ContainElement(b))
	})

	It("decides the binding as one subscribe makes, apart from its origin and basis", func() {
		facts := []differ.Fact{
			{Kind: differ.StateChanged, Thread: advisoryThread(), Value: "PUBLISHED"},
			{
				Kind: differ.ItemsAdded, Thread: advisoryThread(), ItemKind: forge.Comment, Count: 1,
				Actor: forge.Actor{Login: "reporter", Standing: github.AdvisoryCollaborator},
			},
			{
				Kind: differ.ItemsAdded, Thread: advisoryThread(), ItemKind: forge.Comment, Count: 1,
				Actor: forge.Actor{Login: "someone", Standing: "NONE"},
			},
		}
		decided := func(b registry.Binding) []policy.Disposition {
			var out []policy.Disposition
			for _, d := range h.real.DecideAll(context.Background(), facts, b, "") {
				out = append(out, d.Disposition)
			}
			return out
		}

		Expect(decided(fromFork(sesA))).To(Equal(decided(byCommand(sesA))))
		Expect(decided(fromFork(sesA))).To(ContainElement(policy.Wake))
	})

	DescribeTable("binds nothing, settles the advisory and logs nothing above debug, when the advisory as read",
		func(ctx SpecContext, mutate func(*forge.Detection), reason string) {
			det := demoAdvisory(forkRepoID)
			mutate(&det)
			h.mu.Lock()
			readable[refName(advisoryThread())] = det
			h.mu.Unlock()

			h.cycle(ctx)
			round(ctx)

			Expect(onAdvisory()).To(BeEmpty())
			Expect(h.store.BindCallCount()).To(BeZero())
			Expect(reads()).To(HaveLen(1), "read once, then settled")
			Expect(h.logs.String()).To(ContainSubstring(`"level":"DEBUG","msg":"subject from a private fork not bound",` +
				`"thread":"github.com/octo/demo#GHSA-2c3m-9v4x-q7rw","reason":"` + reason + `"`))
			Expect(loudLines()).To(BeEmpty())
		},
		Entry("names another repository as its private fork",
			func(d *forge.Detection) { d.ForkRepoID = otherRepoID }, "it does not name the fork as its private fork"),
		Entry("names no private fork", func(d *forge.Detection) { d.ForkRepoID = "" },
			"it does not name the fork as its private fork"),
		Entry("is published", func(d *forge.Detection) { d.State = "PUBLISHED" }, "it is not open"),
		Entry("is closed", func(d *forge.Detection) { d.State = "CLOSED" }, "it is not open"),
		Entry("is withdrawn", func(d *forge.Detection) { d.State = "WITHDRAWN" }, "it is not open"),
		Entry("is a pull request in its repository", func(d *forge.Detection) {
			d.Ref, d.NodeID, d.Kind = forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Number: 7}, "PR_7", forge.Change
			d.State = "OPEN"
		}, "it is not in the space the fork names"),
		Entry("is another advisory", func(d *forge.Detection) {
			d.Ref.Ident, d.NodeID = "GHSA-cfgh-jmpq-rvwx", demoRepoID+"/GHSA-cfgh-jmpq-rvwx"
		}, "it is not in the space the fork names"),
	)

	It("binds nothing from a repository named as a fork whose advisory GitHub does not show, reading it once",
		func(ctx SpecContext) {
			h.mu.Lock()
			readable = map[string]forge.Detection{}
			h.mu.Unlock()

			h.cycle(ctx)
			round(ctx)

			Expect(onAdvisory()).To(BeEmpty())
			Expect(reads()).To(HaveLen(1))
			Expect(h.logs.String()).To(ContainSubstring(`"reason":"it was not found"`))
			Expect(loudLines()).To(BeEmpty())
		})

	It("reads an advisory whose read failed again on the backoff, binding nothing and warning once",
		func(ctx SpecContext) {
			h.mu.Lock()
			readErr[refName(advisoryThread())] = fmt.Errorf("resolving: %s: %w", secretText, context.DeadlineExceeded)
			h.mu.Unlock()

			h.cycle(ctx)
			Expect(reads()).To(HaveLen(1))
			round(ctx)
			Expect(reads()).To(HaveLen(2), "read again after one round")
			round(ctx)
			Expect(reads()).To(HaveLen(2), "then after two")
			round(ctx)
			Expect(reads()).To(HaveLen(3))

			Expect(onAdvisory()).To(BeEmpty())
			loud := loudLogs(h.logs.String())
			Expect(loud).To(HaveLen(1))
			Expect(loud[0]).To(HaveSuffix(`"level":"WARN","msg":"` + forkFailedMsg + `",` +
				`"thread":"github.com/octo/demo#GHSA-2c3m-9v4x-q7rw","reason":"timeout"}` + "\n"))
		})

	It("gives an advisory up at its fifth failed read, and warns once that it is not tried again until the "+
		"daemon restarts", func(ctx SpecContext) {
		failWith(fmt.Errorf("resolving: %w", errCanary))

		h.cycle(ctx)
		for range 20 {
			round(ctx)
		}

		Expect(reads()).To(HaveLen(5), "read after 1, 2, 4 and 8 rounds, then given up")
		Expect(onAdvisory()).To(BeEmpty())
		expectReason(h.logs.String(), forkGaveUpMsg, "other")
		Expect(strings.Count(h.logs.String(), `"msg":"`+forkGaveUpMsg+`"`)).To(Equal(1))
		loud := loudLogs(h.logs.String())
		Expect(loud).To(HaveLen(2), "the first failure's warning and the give-up's")
		Expect(loud[1]).To(HaveSuffix(`"level":"WARN","msg":"` + forkGaveUpMsg + `",` +
			`"thread":"github.com/octo/demo#GHSA-2c3m-9v4x-q7rw","failures":5,"reason":"other"}` + "\n"))
	})

	It("reads an advisory whose read was put off again the next round, as no failure, warning of nothing",
		func(ctx SpecContext) {
			failWith(fmt.Errorf("resolving: %w", forge.ErrDeferred))

			h.cycle(ctx)
			for range 8 {
				round(ctx)
			}
			Expect(reads()).To(HaveLen(9), "read every round, never given up")
			Expect(loudLines()).To(BeEmpty())

			failWith(nil)
			round(ctx)

			Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesB), fromFork(sesE)))
		})

	It("ends the round's reads of advisories on the host at a read that was put off, and reads it first the next "+
		"round, as no failure", func(ctx SpecContext) {
		refs := sixAdvisories()
		h.mu.Lock()
		readErr[refName(refs[0])] = fmt.Errorf("resolving: %w", forge.ErrDeferred)
		h.mu.Unlock()
		advisories := func() []registry.Binding {
			return slices.DeleteFunc(bindings(), func(b registry.Binding) bool { return b.Kind != forge.Advisory })
		}

		h.cycle(ctx)
		Expect(reads()).To(Equal([]string{refName(refs[0])}), "the hold covers every later read")
		Expect(advisories()).To(BeEmpty())

		h.mu.Lock()
		delete(readErr, refName(refs[0]))
		h.mu.Unlock()
		round(ctx)
		Expect(reads()).To(HaveLen(6), "five read the next round, the one put off first")
		Expect(reads()[1]).To(Equal(refName(refs[0])))
		round(ctx)

		Expect(reads()).To(HaveLen(7))
		Expect(advisories()).To(HaveLen(6))
		Expect(loudLines()).NotTo(ContainSubstring(`"level":"WARN"`), "no failure is told")
	})

	It("makes no more than the documents' requests a round when every answer is rate-limited and leaves no "+
		"lasting hold", func(ctx SpecContext) {
		refs := sixAdvisories()
		// Each read reaches GitHub, making its two requests, and is put off
		// by a rate-limited answer whose hold has already ended, as one with
		// Retry-After: 0 or a date already past is.
		h.mu.Lock()
		for _, r := range refs {
			readErr[refName(r)] = fmt.Errorf("resolving: %w", forge.ErrDeferred)
		}
		h.mu.Unlock()
		const requestsPerRead, documented = 2, 5 * 2

		h.cycle(ctx)
		for range 3 {
			Expect(len(reads()) * requestsPerRead).To(BeNumerically("<=", documented))
			before := len(reads())
			round(ctx)
			Expect((len(reads()) - before) * requestsPerRead).To(BeNumerically("<=", documented))
		}
		Expect(reads()).To(HaveLen(4), "one read a round, the first that was put off")
	})

	It("passes over a session whose opt-out is recorded only under the name the fork's path gives", func(ctx SpecContext) {
		renamed := demoAdvisory(forkRepoID)
		renamed.Ref.Repo = "octo/renamed"
		h.mu.Lock()
		readable[refName(advisoryThread())] = renamed
		h.dets[advisoryNode] = renamed
		optOuts = []registry.OptOut{{Thread: advisoryThread(), Session: sesB}}
		h.mu.Unlock()

		h.cycle(ctx)

		bound := func(s string) registry.Binding {
			b := fromFork(s)
			b.Thread = renamed.Ref
			return b
		}
		Expect(onAdvisory()).To(ConsistOf(bound(sesA), bound(sesE)))
	})

	It("gives a session whose binding to the pull request is muted the advisory unmuted", func(ctx SpecContext) {
		h.mu.Lock()
		h.bindings[0].Muted = true
		h.mu.Unlock()

		h.cycle(ctx)

		Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesB), fromFork(sesE)))
	})

	It("is refused nothing by a binding to the advisory another session made by command", func(ctx SpecContext) {
		hold(byCommand(sesD))

		h.cycle(ctx)

		Expect(onAdvisory()).To(ConsistOf(byCommand(sesD), fromFork(sesA), fromFork(sesB), fromFork(sesE)))
	})

	It("reads nothing for an issue in a repository named as an advisory's private fork", func(ctx SpecContext) {
		issue := forkPR(sesA, demoFork, forkRepoID, 6, registry.Subscriber)
		issue.Kind, issue.NodeID = forge.Issue, "I_fork_6"
		h.mu.Lock()
		h.bindings = []registry.Binding{issue}
		h.dets[issue.NodeID] = forge.Detection{
			Ref: issue.Thread, NodeID: issue.NodeID, RepoID: forkRepoID, Kind: forge.Issue, State: "OPEN",
			UpdatedAt: t0.Add(-time.Hour),
		}
		h.contents[issue.NodeID] = content()
		h.mu.Unlock()

		h.cycle(ctx)
		round(ctx)

		Expect(reads()).To(BeEmpty())
		Expect(onAdvisory()).To(BeEmpty())
	})

	It("records the private fork on a session's subscribe of the advisory, keeping its origin, and binds the rest",
		func(ctx SpecContext) {
			hold(byCommand(sesB))

			h.cycle(ctx)

			b := byCommand(sesB)
			b.Basis = registry.BasisFork
			Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), b, fromFork(sesE)))
			Expect(h.logs.String()).To(ContainSubstring(`"level":"INFO","msg":"` + forkRecordedMsg + `","session":"sb",` +
				`"thread":"github.com/octo/demo#GHSA-2c3m-9v4x-q7rw"}`))
		})

	It("passes over a session that unsubscribed from the advisory, and remembers it", func(ctx SpecContext) {
		optOuts = []registry.OptOut{{Thread: advisoryThread(), Session: sesB}}

		h.cycle(ctx)
		round(ctx)

		Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesE)))
		Expect(reads()).To(HaveLen(1), "every session bound or refused for good settles it")
		Expect(h.logs.String()).To(ContainSubstring(`"session":"sb","thread":"github.com/octo/demo#GHSA-2c3m-9v4x-q7rw",` +
			`"reason":"it was unsubscribed"`))
	})

	It("passes over a session that watches the advisory", func(ctx SpecContext) {
		w := byCommand(sesB)
		w.Role = registry.Watcher
		hold(w)

		h.cycle(ctx)

		Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), w, fromFork(sesE)))
	})

	It("is refused nothing by a binding the private fork made for a session that has since left it", func(ctx SpecContext) {
		hold(fromFork(sesD))

		h.cycle(ctx)

		Expect(onAdvisory()).To(ConsistOf(fromFork(sesD), fromFork(sesA), fromFork(sesB), fromFork(sesE)))
	})

	It("binds nobody, and settles, while a session outside the set holds an automatic binding to it without the basis",
		func(ctx SpecContext) {
			d := fromFork(sesD)
			d.Origin, d.Basis = registry.OriginUnknown, ""
			hold(d)

			h.cycle(ctx)
			round(ctx)

			Expect(onAdvisory()).To(ConsistOf(d))
			Expect(reads()).To(HaveLen(1))
		})

	It("leaves a session out of the set whose pull request is in another repository of the fork's name",
		func(ctx SpecContext) {
			hold(forkPR(sesD, demoFork, otherRepoID, 5, registry.Subscriber))

			h.cycle(ctx)

			Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesB), fromFork(sesE)))
		})

	It("reads it again the next round when a binding could not be stored", func(ctx SpecContext) {
		bindErr = errors.New("disk full: " + secretText)

		h.cycle(ctx)
		h.mu.Lock()
		bindErr = nil
		h.mu.Unlock()
		round(ctx)

		Expect(reads()).To(HaveLen(2))
		Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesB), fromFork(sesE)))
	})

	It("reads nothing for an advisory every session of whose candidate it can refuse without a read, and binds "+
		"nobody", func(ctx SpecContext) {
		const boundToIt = "another session is bound to it automatically, or the session has a binding to it"
		w := byCommand(sesB)
		w.Role = registry.Watcher
		hold(w)
		optOuts = []registry.OptOut{
			{Thread: advisoryThread(), Session: sesA}, {Thread: advisoryThread(), Session: sesE},
		}

		h.cycle(ctx)
		round(ctx)

		Expect(reads()).To(BeEmpty())
		Expect(onAdvisory()).To(ConsistOf(w))
		Expect(h.store.BindCallCount()).To(BeZero())
		for s, reason := range map[string]string{sesA: "it was unsubscribed", sesB: boundToIt, sesE: "it was unsubscribed"} {
			Expect(strings.Count(h.logs.String(), `"level":"DEBUG","msg":"subject from a private fork not bound",`+
				`"session":"`+s+`","thread":"github.com/octo/demo#GHSA-2c3m-9v4x-q7rw","reason":"`+reason+`"`)).
				To(Equal(1), "session %s refused once", s)
		}
	})

	Describe("a session subscribed to a pull request in the fork later in the run", func() {
		// later has sesD subscribe to the fork's pull request after the
		// advisory was bound to A, B and E with one read.
		later := func(ctx SpecContext) {
			GinkgoHelper()
			h.cycle(ctx)
			Expect(reads()).To(HaveLen(1))
			register(sesD)
			hold(forkPR(sesD, demoFork, forkRepoID, 4, registry.Subscriber))
		}

		It("is given the advisory with one more read, and the others are not bound again", func(ctx SpecContext) {
			later(ctx)

			round(ctx)
			round(ctx)

			Expect(reads()).To(HaveLen(2))
			Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesB), fromFork(sesE), fromFork(sesD)))
			Expect(h.store.BindCallCount()).To(Equal(4))
		})

		It("binds nothing when the advisory has since been published, and settles again", func(ctx SpecContext) {
			later(ctx)
			published := demoAdvisory(forkRepoID)
			published.State = "PUBLISHED"
			h.mu.Lock()
			readable[refName(advisoryThread())] = published
			h.mu.Unlock()

			round(ctx)
			round(ctx)

			Expect(reads()).To(HaveLen(2))
			Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesB), fromFork(sesE)))
			Expect(h.logs.String()).To(ContainSubstring(`"level":"DEBUG","msg":"subject from a private fork not bound",` +
				`"thread":"github.com/octo/demo#GHSA-2c3m-9v4x-q7rw","reason":"it is not open"`))
		})

		DescribeTable("causes no read when it",
			func(ctx SpecContext, arrange func()) {
				h.cycle(ctx)
				register(sesD)
				arrange()

				round(ctx)
				round(ctx)

				Expect(reads()).To(HaveLen(1))
				Expect(onAdvisory()).NotTo(ContainElement(fromFork(sesD)))
			},
			Entry("has opted out of the advisory", func() {
				hold(forkPR(sesD, demoFork, forkRepoID, 4, registry.Subscriber))
				h.mu.Lock()
				optOuts = []registry.OptOut{{Thread: advisoryThread(), Session: sesD}}
				h.mu.Unlock()
			}),
			Entry("watches the advisory", func() {
				w := byCommand(sesD)
				w.Role = registry.Watcher
				hold(forkPR(sesD, demoFork, forkRepoID, 4, registry.Subscriber), w)
			}),
			Entry("only watches the pull request", func() {
				hold(forkPR(sesD, demoFork, forkRepoID, 4, registry.Watcher))
			}),
		)

		It("is given every advisory in turn within the round's five reads, ten requests", func(ctx SpecContext) {
			refs := sixAdvisories()
			h.cycle(ctx)
			round(ctx)
			Expect(reads()).To(HaveLen(6))
			for i := range refs {
				hold(forkPR(sesB, "octo/demo-"+strings.ToLower(refs[i].Ident), fmt.Sprintf("R_kgDOfork%d", i), i+1,
					registry.Subscriber))
			}
			const requestsPerRead, documented = 2, 5 * 2

			before := len(reads())
			round(ctx)
			Expect(reads()).To(HaveLen(before + 5))
			Expect((len(reads()) - before) * requestsPerRead).To(BeNumerically("<=", documented))
			round(ctx)
			Expect(reads()).To(HaveLen(before + 6))
			round(ctx)
			Expect(reads()).To(HaveLen(before + 6))

			onB := slices.DeleteFunc(bindings(), func(b registry.Binding) bool {
				return b.Kind != forge.Advisory || b.Session != sesB
			})
			Expect(onB).To(HaveLen(6))
		})
	})

	It("reads at most five advisories a round, and the rest the next round", func(ctx SpecContext) {
		sixAdvisories()

		h.cycle(ctx)
		Expect(reads()).To(HaveLen(5))
		round(ctx)
		Expect(reads()).To(HaveLen(6))
		round(ctx)
		Expect(reads()).To(HaveLen(6))

		advisories := slices.DeleteFunc(bindings(), func(b registry.Binding) bool { return b.Kind != forge.Advisory })
		Expect(advisories).To(HaveLen(6))
	})

	It("reads nothing while github.com's budget is below the floor", func(ctx SpecContext) {
		h.mu.Lock()
		h.bindings = nil
		h.budget = forge.Budget{Remaining: 50, ResetAt: t0.Add(time.Hour)}
		h.mu.Unlock()
		h.bind(sesA, 1, registry.Subscriber)
		h.cycle(ctx)
		hold(forkPR(sesA, demoFork, forkRepoID, 4, registry.Subscriber))

		round(ctx)

		Expect(reads()).To(BeEmpty())
		Expect(onAdvisory()).To(BeEmpty())
	})

	It("binds a session at its cap, and does not count the binding toward it", func(ctx SpecContext) {
		h.cfg.MaxInferredPerSession = 1
		h.rebuild()
		hold(automatic(sesA, 1, registry.OriginTranscript))
		answer(detection(2))
		created[sesA] = []forge.ThreadRef{ref(2)}

		h.cycle(ctx)

		Expect(onAdvisory()).To(ContainElement(fromFork(sesA)))
		Expect(bindings()).NotTo(ContainElement(HaveField("Thread", ref(2))), "the cap still refuses a created one")
	})

	It("leaves a binding it made out of the count max-inferred-per-session caps", func(ctx SpecContext) {
		h.cfg.MaxInferredPerSession = 2
		h.rebuild()
		hold(automatic(sesA, 1, registry.OriginTranscript))
		h.cycle(ctx)
		Expect(onAdvisory()).To(ContainElement(fromFork(sesA)))

		answer(detection(2))
		h.mu.Lock()
		created[sesA] = []forge.ThreadRef{ref(2)}
		h.mu.Unlock()
		round(ctx)

		Expect(bindings()).To(ContainElement(inferred(sesA, 2)))
	})

	It("runs when the transcripts could not be read in time", func(ctx SpecContext) {
		h.cfg.LookupTimeout = 10 * time.Millisecond
		h.rebuild()
		h.lookup.LinkedStub = func(ctx context.Context) (map[string][]lookup.Reference, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}

		h.cycle(ctx)

		Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesB), fromFork(sesE)))
	})

	It("does not run with infer off", func(ctx SpecContext) {
		h.cfg.InferOff = true
		h.rebuild()

		h.cycle(ctx)
		round(ctx)

		Expect(reads()).To(BeEmpty())
		Expect(onAdvisory()).To(BeEmpty())
	})

	It("does not run without a lookup", func(ctx SpecContext) {
		deps := h.deps()
		deps.Lookup = nil
		d, err := daemon.New(deps, h.cfg)
		Expect(err).NotTo(HaveOccurred())
		h.d = d

		h.cycle(ctx)
		round(ctx)

		Expect(reads()).To(BeEmpty())
		Expect(onAdvisory()).To(BeEmpty())
	})

	Describe("a pull request a tool's output nominated", func() {
		nominate := func(ctx context.Context, repo string, n int) {
			GinkgoHelper()
			resp := h.d.Handle(ctx, nominateRequest(sesD, daemon.NominateBody{
				Threads: []daemon.ThreadBody{{Host: "github.com", Repo: repo, Number: n}},
			}))
			Expect(resp.OK).To(BeTrue())
			h.d.JudgeDue(ctx)
		}
		fresh := func(repo string, n int, repoID string) forge.Detection {
			return forge.Detection{
				Ref:    forge.ThreadRef{Host: "github.com", Repo: repo, Number: n},
				NodeID: fmt.Sprintf("PR_new_%d", n), RepoID: repoID, Kind: forge.Change, State: "OPEN",
				ViewerIsAuthor: true, CreatedAt: t0,
			}
		}

		BeforeEach(func(ctx SpecContext) {
			register(sesD)
			h.mu.Lock()
			h.bindings = nil
			h.mu.Unlock()
			h.cycle(ctx)
		})

		It("makes the next round due when it is bound in a private fork's path", func(ctx SpecContext) {
			answer(fresh(demoFork, 9, forkRepoID))
			nominate(ctx, demoFork, 9)
			Expect(bindings()).To(HaveLen(1))
			linked := h.lookup.LinkedCallCount()

			h.cycle(ctx)

			Expect(h.lookup.LinkedCallCount()).To(Equal(linked + 1))
			Expect(onAdvisory()).To(ConsistOf(fromFork(sesD)))
		})

		It("makes the next round give a settled advisory to its session, with one more read", func(ctx SpecContext) {
			register(sesA)
			hold(forkPR(sesA, demoFork, forkRepoID, 4, registry.Subscriber))
			round(ctx)
			Expect(onAdvisory()).To(ConsistOf(fromFork(sesA)))
			Expect(reads()).To(HaveLen(1))

			answer(fresh(demoFork, 9, forkRepoID))
			nominate(ctx, demoFork, 9)
			h.cycle(ctx)

			Expect(onAdvisory()).To(ConsistOf(fromFork(sesA), fromFork(sesD)))
			Expect(reads()).To(Equal([]string{
				refName(advisoryThread()), refName(forge.ThreadRef{Host: "github.com", Repo: demoFork, Number: 9}),
				refName(advisoryThread()),
			}), "the nomination's read of its pull request, then one more of the advisory")
		})

		It("does not when it is bound in any other path", func(ctx SpecContext) {
			answer(fresh("octo/repo", 9, "R_repo"))
			nominate(ctx, "octo/repo", 9)
			Expect(bindings()).To(HaveLen(1))
			linked := h.lookup.LinkedCallCount()

			h.cycle(ctx)

			Expect(h.lookup.LinkedCallCount()).To(Equal(linked))
		})
	})
})
