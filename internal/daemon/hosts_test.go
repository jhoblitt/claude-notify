package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/daemon/daemonfakes"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// plainToy is the toy provider declaring neither derived subjects nor
// commit reports.
type plainToy struct{ *toy.Provider }

func (p plainToy) Declaration() forge.Declaration {
	d := p.Provider.Declaration()
	d.Derived, d.Commits = nil, nil
	return d
}

// strayingToy is the toy provider whose grouping adds, to the paths it is
// given, a group of a path it was not given, an empty group, and a group
// mixing both.
type strayingToy struct{ *toy.Provider }

func (p strayingToy) DerivedGroups(paths []string) [][]string {
	return append(p.Provider.DerivedGroups(paths), []string{"not/given"}, nil, append(slices.Clone(paths), "not/given"))
}

// toyRef is the toy proposal n on octo/repo.
func toyRef(n int) forge.ThreadRef { return onToy(ref(n), "change") }

func toyNode(n int) string { return fmt.Sprintf("T_%d", n) }

// toyDetection is toy proposal n, open, the account's, with a head.
func toyDetection(n int) forge.Detection {
	return forge.Detection{
		Ref: toyRef(n), NodeID: toyNode(n), RepoID: "R_toy", Kind: forge.Change, State: "active",
		UpdatedAt: t0.Add(-2 * time.Hour), HeadOID: head2, Rollup: "CALM", ViewerIsAuthor: true,
	}
}

// toySubscriber is the binding of session as subscriber to toy proposal n.
func toySubscriber(session string, n int) registry.Binding {
	return registry.Binding{
		Thread: toyRef(n), NodeID: toyNode(n), RepoID: "R_toy", Kind: forge.Change,
		Own: true, Session: session, Role: registry.Subscriber, Origin: registry.OriginCommand,
	}
}

// factKinds lists the kinds of every fact offered to session.
func factKinds(h *harness, session string) []differ.FactKind {
	var out []differ.FactKind
	for _, decided := range h.offered(session) {
		for _, d := range decided {
			out = append(out, d.Fact.Kind)
		}
	}
	return out
}

// boundArgs returns every binding the daemon asked the store to make.
func boundArgs(h *harness) []registry.Binding {
	out := make([]registry.Binding, h.store.BindCallCount())
	for i := range out {
		out[i] = h.store.BindArgsForCall(i)
	}
	return out
}

var _ = Describe("a daemon reading two hosts", func() {
	var (
		h  *harness
		tr *toy.Reader
	)

	// bindToy binds session as subscriber to toy proposal n, put on tr with no
	// items and its one check arrived.
	bindToy := func(session string, n int) {
		h.mu.Lock()
		h.bindings = append(h.bindings, toySubscriber(session, n))
		h.mu.Unlock()
		tr.Put(toyDetection(n), content())
		tr.PutChecks(toyNode(n), forge.HeadChecks{
			HeadOID: head2, Checks: []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}},
		})
	}

	register := func(id string, at time.Time) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.regs[id] = session.Registration{ID: id, Cwd: "/work/" + id, RegisteredAt: at}
	}

	round := func(ctx context.Context) {
		GinkgoHelper()
		h.advance(h.cfg.InferEvery)
		h.cycle(ctx)
	}

	BeforeEach(func() {
		h = newHarness()
		h.account = "me"
		tr = toy.New().Reader(toyHost)
		h.addToy(tr, "toy-me")
	})

	Describe("the sweep", func() {
		It("detects each host's threads through that host's reader only", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			bindToy(s1, 1)

			h.cycle(ctx)

			Expect(h.forge.DetectCallCount()).To(Equal(1))
			_, ids := h.forge.DetectArgsForCall(0)
			Expect(ids).To(Equal([]string{node(1)}))
			Expect(slices.DeleteFunc(tr.Calls(), func(c string) bool { return !strings.HasPrefix(c, "Detect") })).
				To(Equal([]string{"Detect:" + toyNode(1)}))
		})

		It("keeps the CI cadence and content memory of a node id shared by two hosts apart", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			b := toySubscriber(s1, 1)
			b.NodeID = node(1)
			h.bindings = append(h.bindings, b)
			det := toyDetection(1)
			det.NodeID = node(1)
			tr.Put(det, content())
			tr.PutChecks(node(1), forge.HeadChecks{
				HeadOID: head2, Checks: []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}},
			})

			h.cycle(ctx)
			Expect(h.forge.ContentCallCount()).To(Equal(1), "github.com's baseline")
			Expect(count(tr.Calls(), "Content")).To(Equal(1), "toy.test's baseline")
			ghChecks, toyChecks := h.forge.ChecksCallCount(), count(tr.Calls(), "Checks")

			h.advance(h.cfg.Interval)
			h.cycle(ctx)

			Expect(h.forge.ContentCallCount()).To(Equal(1), "github.com's thread is unchanged")
			Expect(count(tr.Calls(), "Content")).To(Equal(1), "toy.test's thread is unchanged")
			Expect(count(tr.Calls(), "Checks")).To(Equal(toyChecks), "toy.test's head did not move")
			Expect(h.forge.ChecksCallCount()).To(BeNumerically(">=", ghChecks))
		})

		It("reads the other host's threads when one host's detection fails, and reports the sweep detect_failed",
			func(ctx SpecContext) {
				h.bind(s1, 1, registry.Subscriber)
				bindToy(s1, 1)
				tr.FailDetect(errors.New("toy down"))

				Expect(h.d.Cycle(ctx)).To(MatchError("detecting bound threads: toy down"))

				Expect(h.deliverer.SweptCallCount()).To(Equal(1))
				host, _ := h.deliverer.SweptArgsForCall(0)
				Expect(host).To(Equal("github.com"))
				h.mu.Lock()
				_, ghStored := h.records[recordKey{s1, ref(1)}]
				_, toyStored := h.records[recordKey{s1, toyRef(1)}]
				h.mu.Unlock()
				Expect([]bool{ghStored, toyStored}).To(Equal([]bool{true, false}), "github.com baselined, toy.test left alone")
				st := statusOf(ctx, h.d)
				Expect(st.Sweep.Outcome).To(Equal(daemon.SweepDetectFailed))
				Expect(st.Hosts).To(HaveExactElements(
					HaveField("Outcome", daemon.SweepOK), HaveField("Outcome", daemon.SweepDetectFailed)))
			})

		It("ignores a detection answering an id not asked for, and counts a miss for the thread it left out",
			func(ctx SpecContext) {
				h.cfg.UnreadableAfter = 2
				h.rebuild()
				h.bind(s1, 1, registry.Subscriber)
				h.forge.DetectStub = func(context.Context, []string) ([]forge.Detection, forge.Budget, error) {
					return []forge.Detection{detection(99)}, h.budget, nil
				}

				h.cycle(ctx)
				Expect(h.offered(s1)).To(BeEmpty(), "one miss")
				h.cycle(ctx)

				Expect(factKinds(h, s1)).To(Equal([]differ.FactKind{differ.ThreadUnreadable}))
				Expect(h.forge.ContentCallCount()).To(BeZero(), "the stray detection is not read")
			})

		It("makes no content or CI read on a host below its floor while another, above its floor, does",
			func(ctx SpecContext) {
				h.budget = forge.Budget{Remaining: h.cfg.BudgetFloor - 1, ResetAt: t0.Add(time.Hour)}
				h.bind(s1, 1, registry.Subscriber)
				bindToy(s1, 1)

				h.cycle(ctx)

				Expect(h.forge.ContentCallCount() + h.forge.ChecksCallCount()).To(BeZero())
				Expect(tr.Calls()).To(ContainElements("Content", "Checks:"+toyNode(1)))
				Expect(loudLogs(h.logs.String())).To(ContainElement(SatisfyAll(
					ContainSubstring("github budget below the floor; no content or ci reads this sweep"),
					ContainSubstring(`"host":"github.com"`))))
				st := statusOf(ctx, h.d)
				Expect(st.Sweep.Outcome).To(Equal(daemon.SweepBudgetFloor))
				Expect(st.Hosts).To(HaveExactElements(
					HaveField("Outcome", daemon.SweepBudgetFloor), HaveField("Outcome", daemon.SweepOK)))
			})

		It("tells a binding on a host not in the table unreadable after exactly UnreadableAfter sweeps", func(ctx SpecContext) {
			h.cfg.UnreadableAfter = 3
			h.rebuild()
			b := binding(s1, 1, registry.Subscriber)
			b.Thread.Host = "gitlab.example.com"
			h.bindings = append(h.bindings, b)

			for range 2 {
				h.cycle(ctx)
				Expect(h.offered(s1)).To(BeEmpty())
			}
			h.cycle(ctx)
			h.cycle(ctx)

			Expect(factKinds(h, s1)).To(Equal([]differ.FactKind{differ.ThreadUnreadable}), "told once")
			Expect(h.forge.DetectCallCount()).To(BeZero())
			Expect(statusOf(ctx, h.d).Sweep.Outcome).To(Equal(daemon.SweepPartial))
			warned := slices.DeleteFunc(loudLogs(h.logs.String()), func(l string) bool {
				return !strings.Contains(l, "bound threads on a host that is not configured are not read")
			})
			Expect(warned).To(HaveLen(1))
		})

		It("never asks for the checks of a toy ticket, whose kind declares no head, and does of a toy proposal",
			func(ctx SpecContext) {
				bindToy(s1, 1)
				ticket := toySubscriber(s1, 2)
				ticket.Thread.Space, ticket.Kind = "issue", forge.Issue
				h.bindings = append(h.bindings, ticket)
				det := toyDetection(2)
				det.Ref, det.Kind = ticket.Thread, forge.Issue
				tr.Put(det, content())

				h.cycle(ctx)

				Expect(slices.DeleteFunc(tr.Calls(), func(c string) bool { return !strings.HasPrefix(c, "Checks") })).
					To(Equal([]string{"Checks:" + toyNode(1)}))
			})
	})

	Describe("control requests", func() {
		BeforeEach(func() {
			h.regs[s1] = session.Registration{ID: s1, PID: 1}
			h.forge.ResolveReturns(detection(1), nil)
		})

		It("binds a body naming no host on the first host", func(ctx SpecContext) {
			resp := h.d.Handle(ctx, request(control.OpBind, s1, daemon.ThreadBody{Repo: "octo/repo", Number: 1}))

			Expect(resp.Outcome).To(Equal(daemon.OutcomeOK))
			Expect(h.forge.ResolveCallCount()).To(Equal(1))
			Expect(tr.Calls()).To(BeEmpty())
		})

		DescribeTable("refuses a body before reading anything",
			func(ctx SpecContext, body daemon.ThreadBody, outcome string) {
				Expect(h.d.Handle(ctx, request(control.OpBind, s1, body))).To(Equal(control.Response{Outcome: outcome}))

				Expect(h.forge.ResolveCallCount()).To(BeZero())
				Expect(tr.Calls()).To(BeEmpty())
			},
			Entry("one naming a host not in the table",
				daemon.ThreadBody{Host: "gitlab.example.com", Repo: "octo/repo", Number: 1}, daemon.OutcomeWrongHost),
			Entry("one naming a space the host does not declare",
				daemon.ThreadBody{Host: toyHost, Repo: "octo/repo", Space: "nope", Number: 1}, daemon.OutcomeBadBody),
			Entry("one naming a space on a host that declares only the empty one",
				daemon.ThreadBody{Host: "github.com", Repo: "octo/repo", Space: "change", Number: 1}, daemon.OutcomeBadBody),
		)

		It("binds nothing when a body naming no host resolves, on the first host, to a thread on another host",
			func(ctx SpecContext) {
				elsewhere := detection(1)
				elsewhere.Ref.Host = toyHost
				h.forge.ResolveReturns(elsewhere, nil)

				resp := h.d.Handle(ctx, request(control.OpBind, s1, daemon.ThreadBody{Repo: "octo/repo", Number: 1}))

				Expect(resp).To(Equal(control.Response{Outcome: daemon.OutcomeWrongHost}))
				Expect(h.forge.ResolveCallCount()).To(Equal(1))
				Expect(h.store.BindCallCount()).To(BeZero())
			})

		It("resolves a body through its own host", func(ctx SpecContext) {
			tr.Put(toyDetection(1), content())

			resp := h.d.Handle(ctx, request(control.OpBind, s1,
				daemon.ThreadBody{Host: toyHost, Repo: "octo/repo", Space: "change", Number: 1}))

			Expect(resp.Outcome).To(Equal(daemon.OutcomeOK))
			Expect(h.forge.ResolveCallCount()).To(BeZero())
			Expect(h.store.BindArgsForCall(0)).To(HaveField("Thread", toyRef(1)))
		})
	})

	Describe("status", func() {
		It("lists both hosts, and takes its sweep budget and wake list from the legacy host, even when it is not first",
			func(ctx SpecContext) {
				tr.SetBudget(forge.Budget{Remaining: 1234, ResetAt: t0.Add(2 * time.Hour)})
				deps := h.deps()
				deps.Hosts = []daemon.Host{deps.Hosts[1], deps.Hosts[0]}
				d, err := daemon.New(deps, h.cfg)
				Expect(err).NotTo(HaveOccurred())
				h.policy.WakeAssociationsReturns([]string{"OWNER"})
				h.bind(s1, 1, registry.Subscriber)
				bindToy(s1, 1)

				Expect(d.Cycle(ctx)).To(Succeed())
				st := statusOf(ctx, d)

				Expect(st.Hosts).To(Equal([]daemon.HostStatus{
					{
						Host: toyHost, Provider: "toy", Account: "toy-me", Available: true, Outcome: daemon.SweepOK,
						BudgetRemaining: 1234, BudgetResetAt: t0.Add(2 * time.Hour),
					},
					{
						Host: "github.com", Provider: "github", Account: "me", Available: true, Outcome: daemon.SweepOK,
						BudgetRemaining: 5000, BudgetResetAt: t0.Add(time.Hour),
					},
				}))
				Expect(st.Sweep.BudgetRemaining).To(Equal(5000))
				Expect(st.Sweep.BudgetResetAt).To(BeTemporally("==", t0.Add(time.Hour)))
				Expect(st.WakeAssociations).To(Equal([]string{"OWNER"}))
			})

		It("has no sweep budget or wake list without a legacy host", func(ctx SpecContext) {
			deps := h.deps()
			deps.Hosts = deps.Hosts[1:]
			d, err := daemon.New(deps, h.cfg)
			Expect(err).NotTo(HaveOccurred())
			h.policy.WakeAssociationsReturns([]string{"OWNER"})
			bindToy(s1, 1)

			Expect(d.Cycle(ctx)).To(Succeed())
			st := statusOf(ctx, d)

			Expect(st.Sweep.BudgetRemaining).To(BeZero())
			Expect(st.WakeAssociations).To(BeEmpty())
			Expect(st.Hosts).To(HaveExactElements(HaveField("BudgetRemaining", 5000)))
		})

		It("gives a binding on the toy host its host and sigil, and one on the legacy host no host", func(ctx SpecContext) {
			h.bind(s1, 1, registry.Subscriber)
			bindToy(s1, 1)

			st := statusOf(ctx, h.d)

			Expect(st.Sessions).To(HaveExactElements(HaveField("Bindings", ConsistOf(
				SatisfyAll(HaveField("Host", ""), HaveField("Thread", "github.com/octo/repo#1")),
				SatisfyAll(HaveField("Host", toyHost), HaveField("Thread", "toy.test/octo/repo!1")),
			))))
		})
	})

	DescribeTable("New refuses hosts it cannot read",
		func(hosts func(daemon.Host) []daemon.Host) {
			deps := h.deps()
			deps.Hosts = hosts(deps.Hosts[0])

			_, err := daemon.New(deps, h.cfg)

			Expect(err).To(MatchError(daemon.ErrInvalidDeps))
		},
		Entry("none", func(daemon.Host) []daemon.Host { return nil }),
		Entry("a host name repeated in another case", func(gh daemon.Host) []daemon.Host {
			again := gh
			again.Name, again.Legacy = "GitHub.com", false
			return []daemon.Host{gh, again}
		}),
		Entry("two legacy hosts", func(gh daemon.Host) []daemon.Host {
			other := gh
			other.Name = "ghe.example.com"
			return []daemon.Host{gh, other}
		}),
		Entry("a host without a reader", func(gh daemon.Host) []daemon.Host {
			gh.Reader = nil
			return []daemon.Host{gh}
		}),
	)

	Describe("inference", func() {
		var links map[string][]lookup.Reference

		BeforeEach(func() {
			links = map[string][]lookup.Reference{}
			h.lookup.LinkedStub = func(context.Context) (map[string][]lookup.Reference, error) { return links, nil }
			register(s1, t0.Add(-time.Hour))
		})

		It("reads a created reference through its own host, and counts one on a host not in the table invalid",
			func(ctx SpecContext) {
				tr.Put(toyDetection(3), content())
				h.forge.ResolveReturns(detection(4), nil)
				unknown := ref(5)
				unknown.Host = "gitlab.example.com"
				links[s1] = []lookup.Reference{{Ref: toyRef(3), Created: true}, {Ref: ref(4), Created: true}, {Ref: unknown, Created: true}}

				h.cycle(ctx)

				Expect(count(tr.Calls(), "Resolve")).To(Equal(1))
				Expect(h.forge.ResolveCallCount()).To(Equal(1))
				_, asked := h.forge.ResolveArgsForCall(0)
				Expect(asked).To(Equal(ref(4)))
				Expect(boundArgs(h)).To(ConsistOf(HaveField("Thread", toyRef(3)), HaveField("Thread", ref(4))))
				Expect(h.logs.String()).To(MatchRegexp(
					`"msg":"invalid pull request references in session transcripts skipped","count":1`))
			})

		Describe("of derived subjects", func() {
			It("searches each host for its own originals through its own reader and grouping", func(ctx SpecContext) {
				h.bind(s1, 1, registry.Subscriber)
				orig := toySubscriber(s1, 1)
				orig.Thread.Repo = "fleet/east/harbor"
				h.bindings = append(h.bindings, orig)

				h.cycle(ctx)

				Expect(h.forge.DerivedCallCount()).To(Equal(1))
				_, groups, account, _ := h.forge.DerivedArgsForCall(0)
				Expect([]any{groups, account}).To(Equal([]any{[][]string{{"octo/repo"}}, "me"}))
				Expect(tr.Calls()).To(ContainElement("Derived:fleet/east/harbor@toy-me"))
			})

			It("passes the search only the groups made of paths the daemon gave", func(ctx SpecContext) {
				strayed := &daemonfakes.FakeForge{}
				strayed.DetectReturns(nil, forge.Budget{Remaining: 5000}, nil)
				h.extra = []daemon.Host{{Name: toyHost, Provider: strayingToy{toy.New()}, Reader: strayed, Account: "toy-me"}}
				h.rebuild()
				h.bindings = append(h.bindings, toySubscriber(s1, 1))

				h.cycle(ctx)

				Expect(strayed.DerivedCallCount()).To(Equal(1))
				_, groups, account, _ := strayed.DerivedArgsForCall(0)
				Expect([]any{groups, account}).To(Equal([]any{[][]string{{"octo/repo"}}, "toy-me"}))
			})

			It("never searches a host whose declaration has no derived subjects, nor reads its originals",
				func(ctx SpecContext) {
					plain := toy.New().Reader(toyHost)
					h.extra = []daemon.Host{{Name: toyHost, Provider: plainToy{toy.New()}, Reader: plain, Account: "toy-me"}}
					h.rebuild()
					h.bindings = append(h.bindings, toySubscriber(s1, 1))
					plain.Put(toyDetection(1), content())
					links[s1] = []lookup.Reference{{Ref: toyRef(12)}}

					round(ctx)
					round(ctx)

					Expect(plain.Calls()).NotTo(ContainElement(HavePrefix("Derived")))
					Expect(plain.Calls()).NotTo(ContainElement(HavePrefix("OriginalBy")))
				})

			It("binds each host's derived subject to the session subscribed to its original on that host", func(ctx SpecContext) {
				toyOrig := toySubscriber(s2, 1)
				toyOrig.RepoID = "R_repo"
				h.bindings = append(h.bindings, toyOrig)
				h.bind(s1, 1, registry.Subscriber)
				tr.PutDerived(forge.Derived{Ref: toyRef(2), NodeID: toyNode(2), RepoID: "R_repo", Of: 1})
				h.forge.DerivedReturns(forge.DerivedSearch{Found: []forge.Derived{
					{Ref: ref(3), NodeID: node(3), RepoID: "R_repo", Of: 1},
				}}, nil)

				h.cycle(ctx)

				Expect(boundArgs(h)).To(ConsistOf(
					SatisfyAll(HaveField("Thread", toyRef(2)), HaveField("Session", s2), HaveField("BackportOf", 1)),
					SatisfyAll(HaveField("Thread", ref(3)), HaveField("Session", s1), HaveField("BackportOf", 1)),
				))
			})

			DescribeTable("never binds a derived subject to an original on another host with its path and number",
				func(ctx SpecContext, setup func()) {
					setup()

					h.cycle(ctx)

					Expect(boundArgs(h)).To(BeEmpty())
				},
				Entry("a toy follow-up, to a github.com binding", func() {
					h.bind(s1, 1, registry.Subscriber)
					tr.PutDerived(forge.Derived{Ref: toyRef(2), NodeID: toyNode(2), RepoID: "R_repo", Of: 1})
				}),
				Entry("a GitHub backport, to a toy binding", func() {
					toyOrig := toySubscriber(s2, 1)
					toyOrig.RepoID = "R_repo"
					h.bindings = append(h.bindings, toyOrig)
					h.forge.DerivedReturns(forge.DerivedSearch{Found: []forge.Derived{
						{Ref: ref(3), NodeID: node(3), RepoID: "R_repo", Of: 1},
					}}, nil)
				}),
				Entry("a subject assigned to the account that a host's search returns on another host", func() {
					toyOrig := toySubscriber(s2, 1)
					toyOrig.Own = false
					h.bindings = append(h.bindings, toyOrig)
					h.forge.DerivedReturns(forge.DerivedSearch{Found: []forge.Derived{
						{Ref: toyRef(3), NodeID: toyNode(3), RepoID: "R_toy", Assigned: true, Of: 1},
					}}, nil)
				}),
			)

			It("sends each host's whole-host search that host's account, and none from a host without one",
				func(ctx SpecContext) {
					h.bind(s1, 1, registry.Subscriber)

					h.cycle(ctx)

					_, _, account, _ := h.forge.DerivedArgsForCall(0)
					Expect(account).To(Equal("me"))
					Expect(tr.Calls()).To(ContainElement("Derived:@toy-me"))

					bare := toy.New().Reader(toyHost)
					h.extra = []daemon.Host{{Name: toyHost, Provider: toy.New(), Reader: bare}}
					h.rebuild()
					h.bindings = append(h.bindings, toySubscriber(s1, 1))
					h.cycle(ctx)
					Expect(bare.Calls()).To(ContainElement("Derived:octo/repo@"), "its originals' paths, and no account")
				})

			It("binds a follow-up assigned to the toy account to the session linking its original on toy.test, "+
				"after the toy reports the account approved it", func(ctx SpecContext) {
				register(s2, t0)
				links[s1] = []lookup.Reference{{Ref: toyRef(12)}}
				links[s2] = []lookup.Reference{{Ref: ref(12)}}
				tr.PutDerived(forge.Derived{Ref: toyRef(20), NodeID: toyNode(20), RepoID: "R_toy", Assigned: true, Of: 12})
				tr.PutOriginal(toyRef(12), forge.Original{
					Detection: forge.Detection{
						Ref: toyRef(12), NodeID: toyNode(12), RepoID: "R_toy", Kind: forge.Change, State: "active",
					},
					ApprovedByAccount: true,
				})

				h.cycle(ctx)

				Expect(boundArgs(h)).To(ConsistOf(SatisfyAll(
					HaveField("Thread", toyRef(20)), HaveField("Session", s1),
					HaveField("BackportOf", 12), HaveField("Basis", registry.BasisAssigned))))
				Expect(tr.Calls()).To(ContainElement("OriginalBy:toy.test/octo/repo!12@toy-me"))
				Expect(h.forge.OriginalByCallCount()).To(BeZero())
			})

			It("does not search a host below its floor while it searches another, above its floor", func(ctx SpecContext) {
				h.budget = forge.Budget{Remaining: h.cfg.BudgetFloor - 1, ResetAt: t0.Add(time.Hour)}
				h.bind(s1, 1, registry.Subscriber)
				bindToy(s1, 1)
				h.cycle(ctx)

				round(ctx)

				Expect(h.forge.DerivedCallCount()).To(Equal(1), "only the first round, before the budget was known")
				Expect(count(tr.Calls(), "Derived")).To(Equal(2))
				Expect(h.logs.String()).To(MatchRegexp(
					`"msg":"github budget below the floor; no backport search this round".*"host":"github.com"`))
			})
		})

		Describe("of commit reports", func() {
			const (
				toyOID = "1234567890abcdef1234567890abcdef12345678"
				ghOID  = "abcdef1234567890abcdef1234567890abcdef12"
			)

			It("reads each host's linked subjects through its reader, with its account, in its batch size",
				func(ctx SpecContext) {
					for n := 1; n <= 7; n++ {
						links[s1] = append(links[s1], lookup.Reference{Ref: toyRef(n)})
					}
					links[s1] = append(links[s1], lookup.Reference{Ref: ref(1)})

					h.cycle(ctx)

					Expect(h.forge.CommitsByCallCount()).To(Equal(1))
					_, refs, account := h.forge.CommitsByArgsForCall(0)
					Expect([]any{refs, account}).To(Equal([]any{[]forge.ThreadRef{ref(1)}, "me"}))
					Expect(slices.DeleteFunc(tr.Calls(), func(c string) bool { return !strings.HasPrefix(c, "CommitsBy") })).To(Equal([]string{
						"CommitsBy:toy.test/octo/repo!1,toy.test/octo/repo!2,toy.test/octo/repo!3,toy.test/octo/repo!4," +
							"toy.test/octo/repo!5@toy-me",
						"CommitsBy:toy.test/octo/repo!6,toy.test/octo/repo!7@toy-me",
					}))
				})

			It("reads a linked subject only through its own host, beside another host of the same provider",
				func(ctx SpecContext) {
					ghe := &daemonfakes.FakeForge{}
					h.extra = []daemon.Host{{Name: "ghe.example.com", Provider: github.New(), Reader: ghe, Account: "ghe-me"}}
					h.rebuild()
					links[s1] = []lookup.Reference{{Ref: ref(1)}}

					h.cycle(ctx)

					Expect(h.forge.CommitsByCallCount()).To(Equal(1))
					Expect(ghe.CommitsByCallCount()).To(BeZero())
				})

			DescribeTable("never reads a host",
				func(ctx SpecContext, host func(r *toy.Reader) daemon.Host) {
					other := toy.New().Reader(toyHost)
					h.extra = []daemon.Host{host(other)}
					h.rebuild()
					links[s1] = []lookup.Reference{{Ref: toyRef(1)}}

					h.cycle(ctx)

					Expect(other.Calls()).NotTo(ContainElement(HavePrefix("CommitsBy")))
				},
				Entry("whose declaration has no commit reports", func(r *toy.Reader) daemon.Host {
					return daemon.Host{Name: toyHost, Provider: plainToy{toy.New()}, Reader: r, Account: "toy-me"}
				}),
				Entry("which has no account", func(r *toy.Reader) daemon.Host {
					return daemon.Host{Name: toyHost, Provider: toy.New(), Reader: r}
				}),
			)

			It("binds the toy proposal a session links whose commit the toy reports made in its directory, "+
				"giving the reflog check only the toy's ids for it, and never the github.com pull request it links",
				func(ctx SpecContext) {
					links[s1] = []lookup.Reference{{Ref: toyRef(1)}, {Ref: ref(1)}}
					det := toyDetection(1)
					det.ViewerIsAuthor = false
					tr.PutCommits(forge.Commits{Ref: toyRef(1), Detection: det, OIDs: []string{toyOID}})
					ghDet := detection(1)
					ghDet.ViewerIsAuthor = false
					h.forge.CommitsByReturns([]forge.Commits{{Ref: ref(1), Detection: ghDet, OIDs: []string{ghOID}}}, nil)
					h.reflog.MadeHereStub = func(_ context.Context, _ string, oids []string) (bool, error) {
						return slices.Contains(oids, toyOID), nil
					}

					h.cycle(ctx)

					Expect(boundArgs(h)).To(ConsistOf(SatisfyAll(
						HaveField("Thread", toyRef(1)), HaveField("Session", s1), HaveField("Committed", true))))
					var given [][]string
					for i := range h.reflog.MadeHereCallCount() {
						_, dir, oids := h.reflog.MadeHereArgsForCall(i)
						Expect(dir).To(Equal("/work/" + s1))
						given = append(given, oids)
					}
					Expect(given).To(ConsistOf([]string{ghOID}, []string{toyOID}))
					for _, l := range loudLogs(h.logs.String()) {
						Expect(l).NotTo(Or(ContainSubstring(toyOID), ContainSubstring(ghOID), ContainSubstring("toy-me")))
					}
				})
		})

		Describe("the requests of one round", func() {
			// notFound makes every created reference on either host unknown to
			// its host.
			notFound := func() {
				h.forge.ResolveReturns(forge.Detection{}, forge.ErrNotFound)
			}

			It("stops created-subject and original reads together at MaxInferReads across hosts, "+
				"and still lets each host make its two commit requests", func(ctx SpecContext) {
				h.cfg.MaxInferReads = 4
				h.rebuild()
				notFound()
				for n := 1; n <= 30; n++ {
					links[s1] = append(links[s1],
						lookup.Reference{Ref: ref(n), Created: n <= 3}, lookup.Reference{Ref: toyRef(n), Created: n <= 3})
				}
				for n := 31; n <= 50; n++ {
					links[s1] = append(links[s1], lookup.Reference{Ref: ref(n)})
				}
				tr.PutDerived(forge.Derived{Ref: toyRef(90), NodeID: toyNode(90), RepoID: "R_toy", Assigned: true, Of: 30})

				h.cycle(ctx)

				Expect(h.forge.ResolveCallCount() + count(tr.Calls(), "Resolve")).To(Equal(4))
				Expect(count(tr.Calls(), "OriginalBy")).To(BeZero(), "the round's reads are spent")
				Expect(h.forge.CommitsByCallCount()).To(Equal(2))
				Expect(count(tr.Calls(), "CommitsBy")).To(Equal(2))
				Expect([]int{h.forge.DerivedCallCount(), count(tr.Calls(), "Derived")}).To(Equal([]int{1, 1}))
			})

			It("makes no read on a host below its floor while the other host reads", func(ctx SpecContext) {
				h.budget = forge.Budget{Remaining: h.cfg.BudgetFloor - 1, ResetAt: t0.Add(time.Hour)}
				h.bind(s1, 1, registry.Subscriber)
				bindToy(s1, 1)
				h.cycle(ctx)
				notFound()
				links[s1] = []lookup.Reference{
					{Ref: ref(2), Created: true}, {Ref: toyRef(2), Created: true}, {Ref: ref(3)}, {Ref: toyRef(3)},
				}
				before := []int{h.forge.ResolveCallCount(), h.forge.CommitsByCallCount(), h.forge.DerivedCallCount()}

				round(ctx)

				Expect([]int{h.forge.ResolveCallCount(), h.forge.CommitsByCallCount(), h.forge.DerivedCallCount()}).
					To(Equal(before), "github.com is below its floor")
				Expect(tr.Calls()).To(ContainElements("Resolve", HavePrefix("CommitsBy"), HavePrefix("Derived")))
				Expect(loudLogs(h.logs.String())).To(ContainElement(SatisfyAll(
					ContainSubstring("github budget below the floor; no inference reads this round"),
					ContainSubstring(`"host":"github.com"`))))
			})

			It("makes at most 20 + 2 + 5 requests on github.com alone", func(ctx SpecContext) {
				h.extra = nil
				h.rebuild()
				notFound()
				for n := 1; n <= 60; n++ {
					links[s1] = append(links[s1], lookup.Reference{Ref: ref(n), Created: n <= 25})
				}
				h.forge.DerivedReturns(forge.DerivedSearch{Found: []forge.Derived{
					{Ref: ref(90), NodeID: node(90), RepoID: "R_repo", Assigned: true, Of: 30},
				}}, nil)

				h.cycle(ctx)

				Expect(h.forge.ResolveCallCount() + h.forge.OriginalByCallCount()).To(Equal(20))
				Expect(h.forge.CommitsByCallCount()).To(Equal(2))
				Expect(h.forge.DerivedCallCount()).To(Equal(1), "one search, of at most "+
					strconv.Itoa(github.MaxBackportRequests)+" requests")
			})
		})

		It("reads and sweeps a host with no account as any host, and makes no account-scoped read on it",
			func(ctx SpecContext) {
				bare := toy.New().Reader(toyHost)
				tr = bare
				h.extra = []daemon.Host{{Name: toyHost, Provider: toy.New(), Reader: bare}}
				h.rebuild()
				bindToy(s1, 1)
				links[s1] = []lookup.Reference{{Ref: toyRef(12)}, {Ref: toyRef(1)}}
				bare.PutDerived(forge.Derived{Ref: toyRef(20), NodeID: toyNode(20), RepoID: "R_toy", Assigned: true, Of: 12})
				bare.PutOriginal(toyRef(12), forge.Original{
					Detection:         forge.Detection{Ref: toyRef(12), NodeID: toyNode(12), RepoID: "R_toy", Kind: forge.Change},
					ApprovedByAccount: true,
				})

				h.cycle(ctx)

				Expect(bare.Calls()).To(ContainElements("Detect:"+toyNode(1), "Content", "Checks:"+toyNode(1)))
				Expect(bare.Calls()).To(ContainElement(HaveSuffix("@")), "the search names no account")
				Expect(bare.Calls()).NotTo(ContainElement(Or(HavePrefix("CommitsBy"), HavePrefix("OriginalBy"))))
				Expect(kinds(h.offered(s1)[0])).NotTo(BeEmpty())
				Expect(kinds(h.offered(s1)[0])).To(ContainElement(kd(differ.LevelStated, policy.Hold)))
			})
	})
})
