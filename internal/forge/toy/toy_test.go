package toy_test

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

var _ = Describe("Provider", func() {
	var (
		p    *toy.Provider
		host forge.Host
	)

	BeforeEach(func() {
		p = toy.New()
		host = forge.Host{Name: "toy.test", Provider: "toy", Web: "https://toy.test"}
	})

	It("declares a valid vocabulary named toy", func() {
		d := p.Declaration()

		Expect(d.Validate()).To(Succeed())
		Expect([]string{d.Name, d.Title}).To(Equal([]string{"toy", "Toy"}))
	})

	Describe("Amend", func() {
		It("is needed for any part a forge unlike GitHub declares", func() {
			d := p.Declaration()

			Expect(d.Unmetered).To(BeFalse(), "Unmetered")
			Expect(d.Reread).To(BeZero(), "Reread")
			Expect(d.Lookup).To(BeNil(), "Lookup")
			Expect(d.Withdrawal).To(BeNil(), "Withdrawal")
			Expect(d.CI.NeutralRollups).To(BeNil(), "CI.NeutralRollups")
		})

		It("applies each amendment, in order, to every later declaration", func() {
			p.Amend(func(d *forge.Declaration) { d.Reread = time.Minute })
			p.Amend(func(d *forge.Declaration) { d.Reread *= 2; d.Unmetered = true })

			for range 2 {
				d := p.Declaration()
				Expect(d.Reread).To(Equal(2 * time.Minute))
				Expect(d.Unmetered).To(BeTrue())
			}
		})

		It("amends a fresh declaration each time, and no other provider's", func() {
			p.Amend(func(d *forge.Declaration) { d.CI.Rollups = append(d.CI.Rollups, "BECALMED") })

			first := p.Declaration()
			first.CI.Rollups[0] = "changed"

			Expect(p.Declaration().CI.Rollups).To(Equal([]string{"", "CALM", "STORM", "BECALMED"}))
			Expect(toy.New().Declaration().CI.Rollups).To(Equal([]string{"", "CALM", "STORM"}))
		})
	})

	DescribeTable("Recognize reads a deep path in either space",
		func(s string, want forge.ThreadRef) {
			got, ok := p.Recognize(s, []forge.Host{host})

			Expect(ok).To(Equal(want != forge.ThreadRef{}), "ref %q", s)
			Expect(got).To(Equal(want), "ref %q", s)
		},
		Entry("a ticket", "toy.test/a/b/c#4", forge.ThreadRef{Host: "toy.test", Repo: "a/b/c", Space: "issue", Number: 4}),
		Entry("a proposal", "toy.test/a/b!5", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "change", Number: 5}),
		Entry("a ticket's URL", "https://toy.test/a/b/c/-/tickets/6",
			forge.ThreadRef{Host: "toy.test", Repo: "a/b/c", Space: "issue", Number: 6}),
		Entry("a proposal's URL", "https://toy.test/a/b/-/proposals/7",
			forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "change", Number: 7}),
		Entry("a one-segment path", "toy.test/a#1", forge.ThreadRef{}),
		Entry("a path in upper case", "toy.test/A/b#1", forge.ThreadRef{}),
		Entry("another host", "toy2.test/a/b#1", forge.ThreadRef{}),
		Entry("another sigil", "toy.test/a/b~1", forge.ThreadRef{}),
		Entry("a number of zero", "toy.test/a/b#0", forge.ThreadRef{}),
		Entry("a URL of another kind", "https://toy.test/a/b/-/things/1", forge.ThreadRef{}),
	)

	It("recognizes a URL under a web base with a path prefix, and not the same URL without the prefix", func() {
		prefixed := []forge.Host{{Name: "toy.test", Provider: "toy", Web: "https://toy.test/sub"}}

		ref, ok := p.Recognize("https://toy.test/sub/a/b/-/proposals/3", prefixed)
		Expect(ok).To(BeTrue(), "with the prefix")
		Expect(ref).To(Equal(forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "change", Number: 3}))

		_, ok = p.Recognize("https://toy.test/a/b/-/proposals/3", prefixed)
		Expect(ok).To(BeFalse(), "without the prefix")
	})

	It("records the hosts each Recognize call was given", func() {
		other := forge.Host{Name: "toy2.test", Provider: "toy", Web: "https://toy2.test"}

		p.Recognize("x", []forge.Host{host})
		p.Recognize("y", []forge.Host{other, host})

		Expect(p.Recognized()).To(Equal([][]forge.Host{{host}, {other, host}}))
	})

	DescribeTable("ValidRef",
		func(ref forge.ThreadRef, want bool) {
			Expect(p.ValidRef(ref)).To(Equal(want), "ref %+v", ref)
		},
		Entry("a proposal", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "change", Number: 1}, true),
		Entry("a ticket on a deep path", forge.ThreadRef{Host: "toy.test", Repo: "a/b/c", Space: "issue", Number: 1}, true),
		Entry("a one-segment path", forge.ThreadRef{Host: "toy.test", Repo: "a", Space: "change", Number: 1}, false),
		Entry("an undeclared space", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "epic", Number: 1}, false),
		Entry("no space", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Number: 1}, false),
		Entry("a number of zero", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "change", Number: 0}, false),
	)

	Describe("once amended with a named space of sigil ~", func() {
		BeforeEach(func() {
			p.Amend(func(d *forge.Declaration) {
				d.Spaces = append(d.Spaces, forge.Space{Name: "notice", Sigil: "~", Named: true})
			})
		})

		DescribeTable("Recognize reads an identifier in it",
			func(s string, want forge.ThreadRef) {
				got, ok := p.Recognize(s, []forge.Host{host})

				Expect(ok).To(Equal(want != forge.ThreadRef{}), "ref %q", s)
				Expect(got).To(Equal(want), "ref %q", s)
			},
			Entry("an identifier", "toy.test/a/b/c~n-1",
				forge.ThreadRef{Host: "toy.test", Repo: "a/b/c", Space: "notice", Ident: "n-1"}),
			Entry("an identifier of digits alone", "toy.test/a/b~1",
				forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "1"}),
			Entry("a ticket, as before", "toy.test/a/b#4",
				forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "issue", Number: 4}),
			Entry("an identifier with an underscore", "toy.test/a/b~n_1", forge.ThreadRef{}),
			Entry("no identifier", "toy.test/a/b~", forge.ThreadRef{}),
			Entry("a one-segment path", "toy.test/a~n-1", forge.ThreadRef{}),
			Entry("another host", "toy2.test/a/b~n-1", forge.ThreadRef{}),
		)

		DescribeTable("ValidRef",
			func(ref forge.ThreadRef, want bool) {
				Expect(p.ValidRef(ref)).To(Equal(want), "ref %+v", ref)
			},
			Entry("an identifier in it", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "n-1"}, true),
			Entry("a number in it", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Number: 1}, false),
			Entry("both in it", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Number: 1, Ident: "n-1"}, false),
			Entry("an identifier of the wrong form", forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "a b"}, false),
			Entry("an identifier in a numbered space",
				forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "change", Number: 1, Ident: "n-1"}, false),
		)

		It("tells a detection put in it from another of the same path at Resolve", func(ctx SpecContext) {
			r := p.Reader("toy.test")
			one := forge.Detection{Ref: forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "n-1"}, NodeID: "N1"}
			two := one
			two.Ref.Ident, two.NodeID = "n-2", "N2"
			r.Put(one, forge.Content{})
			r.Put(two, forge.Content{})

			Expect(r.Resolve(ctx, two.Ref)).To(Equal(two))
			Expect(r.Resolve(ctx, one.Ref)).To(Equal(one))
		})

		It("writes an identifier in a call's reference", func(ctx SpecContext) {
			r := p.Reader("toy.test")

			_, err := r.OriginalBy(ctx, forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "n-1"}, "me")

			Expect(err).To(MatchError(forge.ErrNotFound))
			Expect(r.Calls()).To(ContainElement("OriginalBy:toy.test/a/b~n-1@me"))
		})
	})

	It("refuses an identifier while no amendment declares a named space", func() {
		Expect(p.ValidRef(forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "n-1"})).To(BeFalse())
		_, ok := p.Recognize("toy.test/a/b~n-1", []forge.Host{host})
		Expect(ok).To(BeFalse())
	})

	It("puts every path in one group, in order", func() {
		Expect(p.DerivedGroups([]string{"b/b", "a/a"})).To(Equal([][]string{{"b/b", "a/a"}}))
		Expect(p.DerivedGroups(nil)).To(BeEmpty())
	})

	It("returns one reader per host from Client and Reader", func() {
		c, err := p.Client(forge.HostConfig{Name: "toy.test"})
		Expect(err).NotTo(HaveOccurred())

		Expect(c).To(BeIdenticalTo(p.Reader("toy.test")))
		Expect(p.Reader("toy2.test")).NotTo(BeIdenticalTo(p.Reader("toy.test")))
	})

	It("records the configuration each Client call was given", func() {
		first := forge.HostConfig{Name: "toy.test", API: "https://api.toy.test", Web: "https://toy.test"}
		second := forge.HostConfig{Name: "toy2.test"}

		_, err := p.Client(first)
		Expect(err).NotTo(HaveOccurred())
		p.FailClient(errors.New("boom"))
		_, err = p.Client(second)
		Expect(err).To(HaveOccurred())

		Expect(p.Opened()).To(Equal([]forge.HostConfig{first, second}))
	})

	It("fails Client once told to", func() {
		boom := errors.New("boom")
		p.FailClient(boom)

		_, err := p.Client(forge.HostConfig{Name: "toy.test"})

		Expect(err).To(MatchError(boom))
	})

	It("takes the host's token source when it has one, else its own", func(ctx SpecContext) {
		given := &forgefakes.FakeTokenSource{}
		Expect(p.TokenSource(forge.HostConfig{Token: given})).To(BeIdenticalTo(given))

		own := p.TokenSource(forge.HostConfig{Name: "toy.test"})
		Expect(own.Token(ctx)).To(Equal("toy-token"))

		boom := errors.New("boom")
		p.FailToken(boom)
		_, err := own.Token(ctx)
		Expect(err).To(MatchError(boom))
	})
})

var _ = Describe("Reader", func() {
	var (
		r    *toy.Reader
		boom error
		refA forge.ThreadRef
		refB forge.ThreadRef
		detA forge.Detection
		detB forge.Detection
	)

	BeforeEach(func() {
		r = toy.New().Reader("toy.test")
		boom = errors.New("boom")
		refA = forge.ThreadRef{Host: "toy.test", Repo: "a/a", Space: "change", Number: 1}
		refB = forge.ThreadRef{Host: "toy.test", Repo: "b/b", Space: "issue", Number: 2}
		detA = forge.Detection{Ref: refA, NodeID: "A", Kind: forge.Change, State: "active"}
		detB = forge.Detection{Ref: refB, NodeID: "B", Kind: forge.Issue, State: "done"}
	})

	It("returns what was put, in call order", func(ctx SpecContext) {
		content := forge.Content{Items: []forge.Item{{ID: "n1", Kind: forge.Comment}}}
		r.Put(detA, content)
		r.Put(detB, forge.Content{})

		ds, budget, err := r.Detect(ctx, []string{"B", "A", "C"})
		Expect(err).NotTo(HaveOccurred())
		Expect(ds).To(Equal([]forge.Detection{detB, detA, {NodeID: "C", Err: forge.ErrNotFound}}))
		Expect(budget).To(Equal(forge.Budget{Remaining: 5000}))

		Expect(r.Content(ctx, detA, 10)).To(Equal(content))
		_, err = r.Content(ctx, forge.Detection{NodeID: "C"}, 10)
		Expect(err).To(MatchError(forge.ErrNotFound))

		Expect(r.Calls()).To(Equal([]string{"Detect:B,A,C", "Content", "Content"}))
	})

	It("reports the budget it was given and fails Detect once told to", func(ctx SpecContext) {
		r.SetBudget(forge.Budget{Remaining: 7})
		_, budget, err := r.Detect(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(budget).To(Equal(forge.Budget{Remaining: 7}))

		r.FailDetect(boom)
		_, _, err = r.Detect(ctx, []string{"A"})
		Expect(err).To(MatchError(boom))
	})

	It("returns the checks put for the node ids asked", func(ctx SpecContext) {
		checks := forge.HeadChecks{HeadOID: "abc", Checks: []forge.Check{{Name: "sail", Status: "SAILING"}}}
		r.PutChecks("A", checks)
		r.PutChecks("Z", forge.HeadChecks{HeadOID: "zzz"})

		got, err := r.Checks(ctx, []forge.Detection{detA, detB})

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(map[string]forge.HeadChecks{"A": checks}))
		Expect(r.Calls()).To(Equal([]string{"Checks:A,B"}))
	})

	Describe("stated answers", func() {
		It("Detect answers exactly what was stated, whatever it is asked", func(ctx SpecContext) {
			r.Put(detA, forge.Content{})
			stray := forge.Detection{NodeID: "unasked"}
			r.AnswerDetect([]forge.Detection{stray, detA})

			ds, budget, err := r.Detect(ctx, []string{"A"})

			Expect(err).NotTo(HaveOccurred())
			Expect(ds).To(Equal([]forge.Detection{stray, detA}))
			Expect(budget).To(Equal(forge.Budget{Remaining: 5000}))
			Expect(r.Calls()).To(Equal([]string{"Detect:A"}))
		})

		It("Checks answers exactly what was stated, whatever it is asked", func(ctx SpecContext) {
			r.PutChecks("A", forge.HeadChecks{HeadOID: "abc"})
			stated := map[string]forge.HeadChecks{"unasked": {HeadOID: "zzz"}}
			r.AnswerChecks(stated)

			Expect(r.Checks(ctx, []forge.Detection{detA})).To(Equal(stated))
			Expect(r.Calls()).To(Equal([]string{"Checks:A"}))
		})

		It("Derived answers exactly what was stated, whatever paths and account it is asked with", func(ctx SpecContext) {
			stated := forge.DerivedSearch{
				Found:  []forge.Derived{{Ref: forge.ThreadRef{Host: "x.test", Repo: "not/asked", Number: 1}, Assigned: true, Of: 1}},
				Failed: []string{"not/asked"},
			}
			r.AnswerDerived(stated)

			Expect(r.Derived(ctx, [][]string{{"a/a"}}, "", time.Second)).To(Equal(stated))
			Expect(r.Calls()).To(Equal([]string{"Derived:a/a@"}))
		})

		It("CommitsBy answers exactly what was stated, whatever refs it is asked", func(ctx SpecContext) {
			stated := []forge.Commits{{Ref: refB, OIDs: []string{"not-an-id"}}, {Ref: refB}}
			r.AnswerCommits(stated)

			Expect(r.CommitsBy(ctx, []forge.ThreadRef{refA}, "sailor")).To(Equal(stated))
			Expect(r.Calls()).To(Equal([]string{"CommitsBy:toy.test/a/a!1@sailor"}))
		})
	})

	Describe("Resolve", func() {
		It("finds a put subject by the host, path, space and number asked", func(ctx SpecContext) {
			r.Put(detA, forge.Content{})
			r.Put(detB, forge.Content{})

			Expect(r.Resolve(ctx, refB)).To(Equal(detB))
			Expect(r.Calls()).To(Equal([]string{"Resolve"}))
		})

		It("refuses a reference that differs in space alone", func(ctx SpecContext) {
			r.Put(detA, forge.Content{})
			ref := refA
			ref.Space = "issue"

			_, err := r.Resolve(ctx, ref)

			Expect(err).To(MatchError(forge.ErrNotFound))
		})

		It("returns a stated detection exactly as it was stated", func(ctx SpecContext) {
			stated := forge.Detection{Ref: forge.ThreadRef{Host: "elsewhere.test", Repo: "x/y", Number: 9}, NodeID: "unasked"}
			r.Put(detA, forge.Content{})
			r.PutResolve(refA, stated)

			Expect(r.Resolve(ctx, refA)).To(Equal(stated))
		})

		It("answers forge.ErrNotFound for an unknown reference", func(ctx SpecContext) {
			_, err := r.Resolve(ctx, refA)

			Expect(err).To(MatchError(forge.ErrNotFound))
		})
	})

	Describe("Account", func() {
		It("returns every field of the account it was given", func(ctx SpecContext) {
			want := forge.Account{Login: "sailor", Scopes: []string{"read", "write"}, ScopesKnown: true, WriteScopes: []string{"write"}}
			r.PutAccount(want, nil)

			Expect(r.Account(ctx)).To(Equal(want))
			Expect(r.Calls()).To(Equal([]string{"Account"}))
		})

		It("fails with the error it was given", func(ctx SpecContext) {
			r.SetAccount("", boom)

			_, err := r.Account(ctx)

			Expect(err).To(MatchError(boom))
		})

		It("returns the login it was given", func(ctx SpecContext) {
			r.SetAccount("sailor", nil)

			Expect(r.Account(ctx)).To(Equal(forge.Account{Login: "sailor"}))
		})

		It("blocks until released", func(ctx SpecContext) {
			r.SetAccount("sailor", nil)
			release := r.BlockAccount()
			type result struct {
				a   forge.Account
				err error
			}
			done := make(chan result, 1)
			go func() {
				a, err := r.Account(ctx)
				done <- result{a, err}
			}()

			Eventually(r.Calls).WithTimeout(time.Second).WithPolling(10 * time.Millisecond).Should(Equal([]string{"Account"}))
			Consistently(done).WithTimeout(50 * time.Millisecond).WithPolling(10 * time.Millisecond).ShouldNot(Receive())
			release()
			release()
			Eventually(done).WithTimeout(time.Second).WithPolling(10 * time.Millisecond).
				Should(Receive(Equal(result{a: forge.Account{Login: "sailor"}})))
			Expect(r.Account(ctx)).To(Equal(forge.Account{Login: "sailor"}))
		})

		It("stops waiting when the call's context ends", func(ctx SpecContext) {
			r.SetAccount("sailor", nil)
			release := r.BlockAccount()
			DeferCleanup(release)
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
			defer cancel()

			_, err := r.Account(callCtx)

			Expect(err).To(MatchError(context.DeadlineExceeded))
		})
	})

	Describe("Derived", func() {
		var assigned, onB, onC forge.Derived

		BeforeEach(func() {
			onB = forge.Derived{Ref: forge.ThreadRef{Host: "toy.test", Repo: "b/b", Space: "change", Number: 11}, NodeID: "D1", Of: 2}
			assigned = forge.Derived{
				Ref: forge.ThreadRef{Host: "toy.test", Repo: "c/c", Space: "change", Number: 12}, NodeID: "D2", Assigned: true, Of: 3,
			}
			onC = forge.Derived{Ref: forge.ThreadRef{Host: "toy.test", Repo: "c/c", Space: "change", Number: 13}, NodeID: "D3", Of: 3}
			r.PutDerived(onB)
			r.PutDerived(assigned)
			r.PutDerived(onC)
		})

		It("returns the follow-ups put on the paths asked, and only those", func(ctx SpecContext) {
			got, err := r.Derived(ctx, [][]string{{"b/b"}}, "", time.Second)

			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(forge.DerivedSearch{Found: []forge.Derived{onB}}))
		})

		It("with an account also returns those put as assigned on any path, in put order", func(ctx SpecContext) {
			got, err := r.Derived(ctx, [][]string{{"b/b"}}, "sailor", time.Second)

			Expect(err).NotTo(HaveOccurred())
			Expect(got.Found).To(Equal([]forge.Derived{onB, assigned}))
		})

		It("with no account marks nothing assigned", func(ctx SpecContext) {
			got, err := r.Derived(ctx, [][]string{{"a/a"}, {"c/c"}}, "", time.Second)

			Expect(err).NotTo(HaveOccurred())
			unassigned := assigned
			unassigned.Assigned = false
			Expect(got.Found).To(Equal([]forge.Derived{unassigned, onC}))
		})

		It("lists what it was told was left out, for this call and later ones", func(ctx SpecContext) {
			r.SetDerivedLeftOut([]string{"a/a"}, nil, []string{}, true)

			for range 2 {
				got, err := r.Derived(ctx, [][]string{{"a/a"}}, "sailor", time.Second)
				Expect(err).NotTo(HaveOccurred())
				Expect(got).To(Equal(forge.DerivedSearch{
					Found:  []forge.Derived{assigned},
					Failed: []string{"a/a"}, Unread: []string{},
					AssignedFailed: true, AssignedUnread: true,
				}))
			}
		})
	})

	Describe("Member", func() {
		It("returns the membership put for the path and login, and forge.ErrNotFound for any other", func(ctx SpecContext) {
			m := forge.Membership{Standing: "deckhand", Bot: true}
			r.PutMember("a/a", "ben", m)

			Expect(r.Member(ctx, "a/a", "ben")).To(Equal(m))
			_, err := r.Member(ctx, "b/b", "ben")
			Expect(err).To(MatchError(forge.ErrNotFound))
			_, err = r.Member(ctx, "a/a", "ann")
			Expect(err).To(MatchError(forge.ErrNotFound))
		})

		It("fails with the error it was given, for every path and login", func(ctx SpecContext) {
			r.PutMember("a/a", "ben", forge.Membership{Standing: "deckhand"})
			r.FailMember(boom)

			_, err := r.Member(ctx, "a/a", "ben")
			Expect(err).To(MatchError(boom))
			_, err = r.Member(ctx, "b/b", "ann")
			Expect(err).To(MatchError(boom))
		})

		It("records the path and login of each call", func(ctx SpecContext) {
			_, err := r.Member(ctx, "a/a", "ben")
			Expect(err).To(MatchError(forge.ErrNotFound))
			r.FailMember(boom)
			_, err = r.Member(ctx, "b/b/c", "ann")
			Expect(err).To(MatchError(boom))

			Expect(r.Calls()).To(Equal([]string{"Member:a/a@ben", "Member:b/b/c@ann"}))
		})
	})

	It("OriginalBy returns what was put for the ref and ErrNotFound otherwise", func(ctx SpecContext) {
		o := forge.Original{Detection: detA, MergedByAccount: true}
		r.PutOriginal(refA, o)

		Expect(r.OriginalBy(ctx, refA, "sailor")).To(Equal(o))
		_, err := r.OriginalBy(ctx, refB, "sailor")
		Expect(err).To(MatchError(forge.ErrNotFound))
	})

	It("CommitsBy answers every ref asked, in order", func(ctx SpecContext) {
		c := forge.Commits{Ref: refA, Detection: detA, OIDs: []string{"0123456789abcdef0123456789abcdef01234567"}}
		r.PutCommits(c)

		got, err := r.CommitsBy(ctx, []forge.ThreadRef{refB, refA}, "sailor")

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(HaveLen(2))
		Expect(got[0].Ref).To(Equal(refB))
		Expect(got[0].Err).To(MatchError(forge.ErrNotFound))
		Expect(got[1]).To(Equal(c))
	})

	It("Calls records the account each account-scoped read was given", func(ctx SpecContext) {
		_, err := r.Derived(ctx, [][]string{{"a/a", "b/b"}, {"c/c"}}, "sailor", time.Second)
		Expect(err).NotTo(HaveOccurred())
		_, err = r.Derived(ctx, nil, "", time.Second)
		Expect(err).NotTo(HaveOccurred())
		_, err = r.CommitsBy(ctx, []forge.ThreadRef{refA, refB}, "sailor")
		Expect(err).NotTo(HaveOccurred())
		_, err = r.OriginalBy(ctx, refA, "deckhand")
		Expect(err).To(MatchError(forge.ErrNotFound))

		Expect(r.Calls()).To(Equal([]string{
			"Derived:a/a,b/b,c/c@sailor",
			"Derived:@",
			"CommitsBy:toy.test/a/a!1,toy.test/b/b#2@sailor",
			"OriginalBy:toy.test/a/a!1@deckhand",
		}))
	})

	Describe("Gate", func() {
		type passed struct{ method, nodeID string }

		It("is passed by every later read, with its method and the thread's node id, after the call is recorded",
			func(ctx SpecContext) {
				r.Put(detA, forge.Content{})
				var got []passed
				r.Gate(func(gctx context.Context, method, nodeID string) error {
					Expect(gctx).To(Equal(context.Context(ctx)), "the read's own context")
					Expect(r.Calls()).NotTo(BeEmpty(), "recorded first")
					got = append(got, passed{method, nodeID})
					return nil
				})

				_, err := r.Account(ctx)
				Expect(err).NotTo(HaveOccurred())
				_, err = r.Resolve(ctx, refA)
				Expect(err).NotTo(HaveOccurred())
				_, _, err = r.Detect(ctx, []string{"A"})
				Expect(err).NotTo(HaveOccurred())
				Expect(r.Content(ctx, detA, 10)).To(Equal(forge.Content{}))
				_, err = r.Checks(ctx, []forge.Detection{detA})
				Expect(err).NotTo(HaveOccurred())
				_, err = r.Derived(ctx, nil, "", time.Second)
				Expect(err).NotTo(HaveOccurred())
				_, err = r.CommitsBy(ctx, nil, "")
				Expect(err).NotTo(HaveOccurred())
				_, err = r.OriginalBy(ctx, refA, "")
				Expect(err).To(MatchError(forge.ErrNotFound))
				_, err = r.Member(ctx, "a/a", "ann")
				Expect(err).To(MatchError(forge.ErrNotFound))

				Expect(got).To(Equal([]passed{
					{"Account", ""},
					{"Resolve", ""},
					{"Detect", ""},
					{"Content", "A"},
					{"Checks", ""},
					{"Derived", ""},
					{"CommitsBy", ""},
					{"OriginalBy", ""},
					{"Member", ""},
				}))
			})

		It("fails a read with the error it answers, and records the read", func(ctx SpecContext) {
			r.Put(detA, forge.Content{})
			r.Gate(func(_ context.Context, method, _ string) error {
				if method == "Content" {
					return boom
				}
				return nil
			})

			_, err := r.Content(ctx, detA, 10)
			Expect(err).To(MatchError(boom))
			_, _, err = r.Detect(ctx, []string{"A"})
			Expect(err).NotTo(HaveOccurred())
			Expect(r.Calls()).To(Equal([]string{"Content", "Detect:A"}))
		})
	})
})
