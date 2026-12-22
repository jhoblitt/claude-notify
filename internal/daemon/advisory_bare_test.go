package daemon_test

import (
	"encoding/json"
	"errors"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// The made-up repository ids of the advisory's private fork and of a
// repository that is not it.
const (
	forkRepoID  = "R_kgDOfork"
	otherRepoID = "R_kgDOother"
)

// noRepository is the one refusal a missing fork, a wrong id and a foreign
// one all get: fixed words, no body.
var noRepository = control.Response{Outcome: daemon.OutcomeNoRepository}

// bareBody is the body a binding command sends for an advisory named by
// its id alone.
func bareBody(ghsa string) daemon.ThreadBody {
	return daemon.ThreadBody{Host: "github.com", Space: github.AdvisorySpace, Ident: ghsa}
}

// forkPR is session's binding to pull request n of path, a repository
// whose id is repoID.
func forkPR(session, path, repoID string, n int, role registry.Role) registry.Binding {
	return registry.Binding{
		Thread: forge.ThreadRef{Host: "github.com", Repo: path, Number: n}, NodeID: fmt.Sprintf("PR_fork_%d", n),
		RepoID: repoID, Kind: forge.Change, Session: session, Role: role, Origin: registry.OriginCommand,
	}
}

// advisoryThread is the advisory on octo/demo, named as OWNER/REPO#GHSA-ID
// names it.
func advisoryThread() forge.ThreadRef {
	return forge.ThreadRef{Host: "github.com", Repo: "octo/demo", Space: github.AdvisorySpace, Ident: demoGHSA}
}

// demoAdvisory is the advisory on octo/demo as the reader resolves it, its
// private fork's repository id forkID.
func demoAdvisory(forkID string) forge.Detection {
	return forge.Detection{
		Ref:    advisoryThread(),
		NodeID: advisoryNode, RepoID: demoRepoID, Kind: forge.Advisory, State: "DRAFT", ForkRepoID: forkID,
	}
}

// panickyFork is GitHub's provider whose reading of a private fork panics
// with panicText.
type panickyFork struct{ *github.Provider }

func (panickyFork) ForkSubject(string, string) (forge.ThreadRef, bool) { panic(panicText) }

// bindResult decodes resp's body.
func bindResult(resp control.Response) daemon.BindResult {
	GinkgoHelper()
	var res daemon.BindResult
	Expect(json.Unmarshal(resp.Body, &res)).To(Succeed())
	return res
}

// readNothingButResolve checks the reader was asked for nothing but
// resolves: no list, search or other read.
func readNothingButResolve(f *daemonfakes.FakeForge) {
	GinkgoHelper()
	Expect(f.DetectCallCount()).To(BeZero())
	Expect(f.ContentCallCount()).To(BeZero())
	Expect(f.ChecksCallCount()).To(BeZero())
	Expect(f.DerivedCallCount()).To(BeZero())
	Expect(f.OriginalByCallCount()).To(BeZero())
	Expect(f.CommitsByCallCount()).To(BeZero())
	Expect(f.MemberCallCount()).To(BeZero())
}

var _ = Describe("a command naming a security advisory by its id alone", func() {
	const fork = "octo/demo-ghsa-2c3m-9v4x-q7rw"
	var h *harness

	BeforeEach(func() {
		h = newHarness()
		h.regs[s1] = session.Registration{ID: s1, PID: 1}
		h.regs[s2] = session.Registration{ID: s2, PID: 2}
		h.forge.ResolveReturns(demoAdvisory(forkRepoID), nil)
	})

	It("completes it from another session's pull request in its private fork, and binds it once the advisory names "+
		"that fork", func(ctx SpecContext) {
		h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}

		resp := h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))

		Expect(resp.OK).To(BeTrue())
		Expect(resp.Outcome).To(Equal(daemon.OutcomeOK))
		Expect(bindResult(resp)).To(Equal(daemon.BindResult{Repo: "octo/demo"}))
		Expect(h.forge.ResolveCallCount()).To(Equal(1))
		_, asked := h.forge.ResolveArgsForCall(0)
		Expect(asked).To(Equal(advisoryThread()))
		Expect(h.store.BindCallCount()).To(Equal(1))
		b := h.store.BindArgsForCall(0)
		Expect(b.Session).To(Equal(s2))
		Expect(b.Role).To(Equal(registry.Subscriber))
		Expect(b.Thread).To(Equal(advisoryThread()))
		readNothingButResolve(h.forge)
	})

	It("makes the binding the same as one naming OWNER/REPO#GHSA-ID makes: same node, name and kind",
		func(ctx SpecContext) {
			h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}

			Expect(h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA))).OK).To(BeTrue())
			Expect(h.d.Handle(ctx, request(control.OpBind, s2, advisoryBody())).OK).To(BeTrue())

			Expect(h.store.BindCallCount()).To(Equal(2))
			Expect(h.store.BindArgsForCall(0)).To(Equal(h.store.BindArgsForCall(1)))
			Expect(int(h.store.BindArgsForCall(0).Kind)).To(Equal(3))
			Expect(h.store.BindArgsForCall(0).NodeID).To(Equal(advisoryNode))
		})

	It("completes it from a watcher's binding in the fork as from a subscriber's", func(ctx SpecContext) {
		h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Watcher)}

		resp := h.d.Handle(ctx, request(control.OpWatch, s2, bareBody(demoGHSA)))

		Expect(resp.OK).To(BeTrue())
		Expect(bindResult(resp).Repo).To(Equal("octo/demo"))
		Expect(h.store.BindArgsForCall(0).Role).To(Equal(registry.Watcher))
	})

	It("completes it from bindings in the fork under names that differ only in case, as one repository",
		func(ctx SpecContext) {
			h.bindings = []registry.Binding{
				forkPR(s1, fork, forkRepoID, 1, registry.Subscriber),
				forkPR(s1, "Octo/Demo-GHSA-2c3m-9v4x-q7rw", forkRepoID, 2, registry.Subscriber),
			}

			resp := h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))

			Expect(resp.OK).To(BeTrue())
			Expect(bindResult(resp).Repo).To(Equal("octo/demo"))
		})

	It("refuses it with no thread bound in its fork, reading nothing", func(ctx SpecContext) {
		h.bindings = []registry.Binding{binding(s1, 1, registry.Subscriber)}

		Expect(h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))).To(Equal(noRepository))

		Expect(h.forge.ResolveCallCount()).To(BeZero())
		Expect(h.store.BindCallCount()).To(BeZero())
		readNothingButResolve(h.forge)
	})

	It("refuses an id whose fork holds no bound thread, though another advisory's does, as a missing fork, "+
		"reading nothing", func(ctx SpecContext) {
		h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}

		Expect(h.d.Handle(ctx, request(control.OpBind, s2, bareBody("GHSA-cfgh-jmpq-rvwx")))).To(Equal(noRepository))

		Expect(h.forge.ResolveCallCount()).To(BeZero())
		Expect(h.store.BindCallCount()).To(BeZero())
		readNothingButResolve(h.forge)
	})

	It("refuses it, binding nothing, when the advisory names another repository as its private fork",
		func(ctx SpecContext) {
			h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
			h.forge.ResolveReturns(demoAdvisory(otherRepoID), nil)

			Expect(h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))).To(Equal(noRepository))

			Expect(h.forge.ResolveCallCount()).To(Equal(1))
			Expect(h.store.BindCallCount()).To(BeZero())
			readNothingButResolve(h.forge)
		})

	It("refuses it, binding nothing, when the advisory names no private fork", func(ctx SpecContext) {
		h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
		h.forge.ResolveReturns(demoAdvisory(""), nil)

		Expect(h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))).To(Equal(noRepository))

		Expect(h.store.BindCallCount()).To(BeZero())
	})

	It("refuses as a missing fork an id GitHub does not show under the repository a fork's name gives",
		func(ctx SpecContext) {
			h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
			h.forge.ResolveReturns(forge.Detection{}, forge.ErrNotFound)

			Expect(h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))).To(Equal(noRepository))

			Expect(h.store.BindCallCount()).To(BeZero())
			readNothingButResolve(h.forge)
		})

	It("answers a read of the advisory that fails other than as not found as unresolved, binding nothing",
		func(ctx SpecContext) {
			h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
			h.forge.ResolveReturns(forge.Detection{}, errors.New("made-up transport failure"))

			Expect(h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))).
				To(Equal(control.Response{Outcome: daemon.OutcomeUnresolved}))

			Expect(h.forge.ResolveCallCount()).To(Equal(1))
			Expect(h.store.BindCallCount()).To(BeZero())
		})

	It("refuses it on a host the daemon does not know as the wrong host, reading nothing", func(ctx SpecContext) {
		h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
		body := bareBody(demoGHSA)
		body.Host = "unknown.example.test"

		Expect(h.d.Handle(ctx, request(control.OpBind, s2, body))).
			To(Equal(control.Response{Outcome: daemon.OutcomeWrongHost}))

		Expect(h.forge.ResolveCallCount()).To(BeZero())
		Expect(h.store.BindCallCount()).To(BeZero())
	})

	It("completes it with no host named over github.com, the legacy host, as with the host named",
		func(ctx SpecContext) {
			h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
			body := bareBody(demoGHSA)
			body.Host = ""

			resp := h.d.Handle(ctx, request(control.OpBind, s2, body))

			Expect(resp.OK).To(BeTrue())
			Expect(bindResult(resp)).To(Equal(daemon.BindResult{Repo: "octo/demo"}))
			_, asked := h.forge.ResolveArgsForCall(0)
			Expect(asked).To(Equal(advisoryThread()))
			Expect(h.store.BindCallCount()).To(Equal(1))
			Expect(h.store.BindArgsForCall(0).Thread).To(Equal(advisoryThread()))
		})

	It("refuses it, reading nothing, when bound threads are in forks named for two repositories",
		func(ctx SpecContext) {
			h.bindings = []registry.Binding{
				forkPR(s1, fork, forkRepoID, 1, registry.Subscriber),
				forkPR(s1, "octo/demo2-ghsa-2c3m-9v4x-q7rw", otherRepoID, 2, registry.Subscriber),
			}

			Expect(h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))).
				To(Equal(control.Response{Outcome: daemon.OutcomeAmbiguousRepository}))

			Expect(h.forge.ResolveCallCount()).To(BeZero())
			Expect(h.store.BindCallCount()).To(BeZero())
			readNothingButResolve(h.forge)
		})

	It("names no fork, repository or count in a refusal, nor in any log line", func(ctx SpecContext) {
		h.bindings = []registry.Binding{
			forkPR(s1, fork, forkRepoID, 1, registry.Subscriber),
			forkPR(s1, "octo/demo2-ghsa-2c3m-9v4x-q7rw", otherRepoID, 2, registry.Subscriber),
		}
		ambiguous := h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))
		h.bindings = h.bindings[:1]
		h.forge.ResolveReturns(demoAdvisory(otherRepoID), nil)
		unproved := h.d.Handle(ctx, request(control.OpBind, s2, bareBody(demoGHSA)))

		for _, resp := range []control.Response{ambiguous, unproved} {
			Expect(resp.Body).To(BeEmpty())
			Expect(resp.OK).To(BeFalse())
		}
		Expect(h.logs.String()).NotTo(ContainSubstring("-ghsa-"))
		Expect(h.logs.String()).NotTo(ContainSubstring(forkRepoID))
		Expect(h.logs.String()).NotTo(ContainSubstring("demo2"))
	})

	It("finds a binding stored under the completed name without a read, and carries the completed path",
		func(ctx SpecContext) {
			adv := registry.Binding{
				Thread: advisoryThread(), NodeID: advisoryNode, RepoID: demoRepoID, Kind: forge.Advisory,
				Session: s2, Role: registry.Subscriber, Origin: registry.OriginCommand,
			}
			h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber), adv}

			resp := h.d.Handle(ctx, request(control.OpUnbind, s2, bareBody(demoGHSA)))

			Expect(resp.OK).To(BeTrue())
			Expect(bindResult(resp)).To(Equal(daemon.BindResult{Repo: "octo/demo"}))
			Expect(h.forge.ResolveCallCount()).To(BeZero())
			Expect(h.store.UnbindCallCount()).To(Equal(1))
			unbound, thread := h.store.UnbindArgsForCall(0)
			Expect(unbound).To(Equal(s2))
			Expect(thread).To(Equal(adv.Thread))
		})

	It("mutes and assigns by the completed name too", func(ctx SpecContext) {
		adv := registry.Binding{
			Thread: advisoryThread(), NodeID: advisoryNode, RepoID: demoRepoID, Kind: forge.Advisory,
			Session: s2, Role: registry.Subscriber, Origin: registry.OriginCommand,
		}
		h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber), adv}

		muted := h.d.Handle(ctx, request(control.OpMute, s2, bareBody(demoGHSA)))
		body := bareBody(demoGHSA)
		body.Target = s1
		assigned := h.d.Handle(ctx, request(control.OpAssign, "", body))

		Expect(muted.OK).To(BeTrue())
		Expect(bindResult(muted).Repo).To(Equal("octo/demo"))
		Expect(assigned.OK).To(BeTrue())
		Expect(bindResult(assigned).Repo).To(Equal("octo/demo"))
		Expect(h.store.RebindCallCount()).To(Equal(1))
		Expect(h.forge.ResolveCallCount()).To(BeZero())
	})

	It("proves a name no binding holds before unsubscribing by it", func(ctx SpecContext) {
		h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
		h.forge.ResolveReturns(demoAdvisory(otherRepoID), nil)

		Expect(h.d.Handle(ctx, request(control.OpUnbind, s2, bareBody(demoGHSA)))).To(Equal(noRepository))

		Expect(h.forge.ResolveCallCount()).To(Equal(1))
		Expect(h.store.UnbindCallCount()).To(BeZero())
	})

	It("refuses a bare id on a host whose provider knows no private fork as a body it cannot read",
		func(ctx SpecContext) {
			toy := &daemonfakes.FakeForge{}
			h.addToy(toy, "toy-me")
			h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
			body := bareBody(demoGHSA)
			body.Host, body.Space = toyHost, ""

			Expect(h.d.Handle(ctx, request(control.OpBind, s2, body))).
				To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))

			Expect(toy.ResolveCallCount()).To(BeZero())
			Expect(h.forge.ResolveCallCount()).To(BeZero())
		})

	It("takes a reading of a fork that panics as no fork, and logs it without the panic's value", func(ctx SpecContext) {
		ghe := &daemonfakes.FakeForge{}
		h.extra = []daemon.Host{{Name: "ghe.example.com", Provider: panickyFork{github.New()}, Reader: ghe, Account: "ghe-me"}}
		h.rebuild()
		pr := forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)
		pr.Thread.Host = "ghe.example.com"
		h.bindings = []registry.Binding{pr}
		body := bareBody(demoGHSA)
		body.Host = "ghe.example.com"

		Expect(h.d.Handle(ctx, request(control.OpBind, s2, body))).To(Equal(noRepository))

		Expect(ghe.ResolveCallCount()).To(BeZero())
		Expect(loudLogs(h.logs.String())).To(ContainElement(SatisfyAll(
			ContainSubstring(`"level":"ERROR","msg":"a provider's call panicked; it failed"`),
			ContainSubstring(`"method":"ForkSubject"`))))
		Expect(h.logs.String()).NotTo(ContainSubstring("IGNORE"))
	})

	DescribeTable("refuses, reading nothing, a body with no repository that is not a bare id",
		func(ctx SpecContext, mutate func(*daemon.ThreadBody)) {
			h.bindings = []registry.Binding{forkPR(s1, fork, forkRepoID, 1, registry.Subscriber)}
			body := bareBody(demoGHSA)
			mutate(&body)

			Expect(h.d.Handle(ctx, request(control.OpBind, s2, body))).
				To(Equal(control.Response{Outcome: daemon.OutcomeBadBody}))

			Expect(h.forge.ResolveCallCount()).To(BeZero())
			Expect(h.store.BindCallCount()).To(BeZero())
		},
		Entry("no id", func(b *daemon.ThreadBody) { b.Ident = "" }),
		Entry("no id and a number", func(b *daemon.ThreadBody) { b.Ident, b.Number = "", 5 }),
		Entry("a number beside the id", func(b *daemon.ThreadBody) { b.Number = 5 }),
	)
})
