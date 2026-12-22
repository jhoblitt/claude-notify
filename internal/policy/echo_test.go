package policy_test

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/policy/policyfakes"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

type ctxKey struct{}

// specContext is a context the finder's caller must pass through.
func specContext() context.Context {
	return context.WithValue(context.Background(), ctxKey{}, "spec")
}

var _ = Describe("self-echo", func() {
	var (
		p      *policy.Policy
		finder *policyfakes.FakeCommitFinder
		b      registry.Binding
	)

	BeforeEach(func() {
		finder = &policyfakes.FakeCommitFinder{}
		p = newPolicy(finder)
		b = subscriberBinding(trustedRepo, true)
	})

	decide := func(f differ.Fact, dir string) policy.Disposition {
		got := p.DecideAll(specContext(), []differ.Fact{f}, b, dir)
		Expect(got).To(HaveLen(1))
		return got[0].Disposition
	}

	push := func(oid string) differ.Fact {
		f := fact(differ.HeadChanged, trustedRepo, nobody)
		f.Value, f.HeadOID = differ.ValuePushed, oid
		return f
	}

	DescribeTable("the account's own label, ready and draft changes",
		func(kind differ.FactKind, value string) {
			f := fact(kind, trustedRepo, self)
			f.Value = value
			Expect(decide(f, sessionDir)).To(Equal(policy.Suppress))
		},
		Entry("labels added", differ.LabelsAdded, ""),
		Entry("labels removed", differ.LabelsRemoved, ""),
		Entry("marked ready", differ.DraftChanged, differ.ValueReady),
		Entry("marked draft", differ.DraftChanged, differ.ValueDraft),
	)

	It("suppresses the account's own label change on a watcher copy too", func() {
		b.Role = registry.Watcher
		Expect(decide(fact(differ.LabelsAdded, trustedRepo, self), sessionDir)).To(Equal(policy.Suppress))
	})

	It("suppresses the account's own label change on a foreign thread in an untrusted repository", func() {
		b = subscriberBinding(strangeRepo, false)
		Expect(decide(fact(differ.LabelsAdded, strangeRepo, self), sessionDir)).To(Equal(policy.Suppress))
	})

	It("delivers a close by the account as a wake on an own thread", func() {
		f := fact(differ.StateChanged, trustedRepo, self)
		f.Value = "CLOSED"
		Expect(decide(f, sessionDir)).To(Equal(policy.Wake))
	})

	Describe("a force-push", func() {
		forcePush := func(a forge.Actor) differ.Fact {
			f := fact(differ.HeadChanged, trustedRepo, a)
			f.Value, f.HeadOID = differ.ValueForcePushed, headOID
			return f
		}

		It("is silent when the account pushed", func() {
			Expect(decide(forcePush(self), sessionDir)).To(Equal(policy.Suppress))
		})

		It("wakes when another account pushed, without asking the repository", func() {
			finder.HasCommitReturns(true, nil)
			Expect(decide(forcePush(member), sessionDir)).To(Equal(policy.Wake))
			Expect(finder.HasCommitCallCount()).To(BeZero())
		})
	})

	Describe("an ordinary push", func() {
		It("is silent when the session's repository has the new head", func() {
			finder.HasCommitReturns(true, nil)
			Expect(decide(push(headOID), sessionDir)).To(Equal(policy.Suppress))
			Expect(finder.HasCommitCallCount()).To(Equal(1))
			gotCtx, dir, oid := finder.HasCommitArgsForCall(0)
			Expect(gotCtx.Value(ctxKey{})).To(Equal("spec"))
			Expect(dir).To(Equal(sessionDir))
			Expect(oid).To(Equal(headOID))
		})

		It("wakes when the session's repository lacks the new head", func() {
			finder.HasCommitReturns(false, nil)
			Expect(decide(push(headOID), sessionDir)).To(Equal(policy.Wake))
		})

		It("wakes when the check fails", func() {
			finder.HasCommitReturns(true, errors.New("git: not a repository"))
			Expect(decide(push(headOID), sessionDir)).To(Equal(policy.Wake))
		})

		It("wakes without a check when the session's directory is unknown", func() {
			finder.HasCommitReturns(true, nil)
			Expect(decide(push(headOID), "")).To(Equal(policy.Wake))
			Expect(finder.HasCommitCallCount()).To(BeZero())
		})

		DescribeTable("a head that is not a commit id never reaches the repository",
			func(oid string) {
				finder.HasCommitReturns(true, nil)
				Expect(decide(push(oid), sessionDir)).To(Equal(policy.Wake))
				Expect(finder.HasCommitCallCount()).To(BeZero(), "oid %q", oid)
			},
			Entry("empty", ""),
			Entry("an option", "--output=/home/dev/.bashrc"),
			Entry("a revision expression", "HEAD~1"),
			Entry("too short", "0123456"),
			Entry("non-hex characters", "0123456789abcdef0123456789abcdef0123456z"),
		)

		It("accepts a SHA-256 commit id", func() {
			finder.HasCommitReturns(true, nil)
			oid := headOID + "0123456789abcdef0123456789abcdef01234567"[:24]
			Expect(decide(push(oid), sessionDir)).To(Equal(policy.Suppress))
		})

		It("holds on a foreign thread when the session's repository lacks the new head", func() {
			b = subscriberBinding(trustedRepo, false)
			Expect(decide(push(headOID), sessionDir)).To(Equal(policy.Hold))
		})
	})
})
