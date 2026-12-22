package policy_test

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/policy/policyfakes"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// authorWords are the reasons that speak of a fact's author, which a fact
// with none must never be given.
var authorWords = []policy.Reason{
	policy.ReasonAuthorNotListed, policy.ReasonUntrustedAuthor, policy.ReasonAuthorListed, policy.ReasonByAccount,
	policy.ReasonStandingWakes,
}

var _ = Describe("Explain", func() {
	var (
		p      *policy.Policy
		finder *policyfakes.FakeCommitFinder
		ctx    context.Context
	)

	BeforeEach(func() {
		finder = &policyfakes.FakeCommitFinder{}
		p = newPolicy(finder)
		ctx = context.Background()
	})

	// explain decides facts for b and returns the words of each decision's
	// reason, in order.
	explain := func(b registry.Binding, facts ...differ.Fact) []string {
		GinkgoHelper()
		decided := p.DecideAll(ctx, facts, b, sessionDir)
		reasons := p.Explain(decided, b)
		Expect(reasons).To(HaveLen(len(facts)))
		out := make([]string, len(reasons))
		for i, r := range reasons {
			out[i] = r.String()
		}
		return out
	}
	value := func(f differ.Fact, v string) differ.Fact {
		f.Value = v
		return f
	}
	items := func(f differ.Fact) differ.Fact {
		f.ItemKind, f.Count = forge.Comment, 1
		return f
	}
	push := func(repo, value string, a forge.Actor) differ.Fact {
		f := fact(differ.HeadChanged, repo, a)
		f.Value, f.HeadOID = value, headOID
		return f
	}

	DescribeTable("words each decision's reason",
		func(b registry.Binding, f differ.Fact, want string) {
			Expect(explain(b, f)).To(Equal([]string{want}))
		},
		Entry("a CI failure on the account's own thread wakes", subscriberBinding(trustedRepo, true),
			fact(differ.CIFailing, trustedRepo, nobody), "the account's own thread"),
		Entry("a comment by a member wakes", subscriberBinding(trustedRepo, true),
			items(fact(differ.ItemsAdded, trustedRepo, member)), "its author is in the wake list"),
		Entry("a comment by a stranger holds", subscriberBinding(trustedRepo, true),
			items(fact(differ.ItemsAdded, trustedRepo, stranger)), "its author is not in the wake list"),
		Entry("the account's own comment holds", subscriberBinding(trustedRepo, true),
			items(fact(differ.ItemsAdded, trustedRepo, self)), "by the account itself"),
		Entry("labels the account added are dropped", subscriberBinding(trustedRepo, true),
			fact(differ.LabelsAdded, trustedRepo, self), "the account's own change coming back"),
		Entry("a force-push by the account is dropped", subscriberBinding(trustedRepo, true),
			push(trustedRepo, differ.ValueForcePushed, self), "the session's own push"),
		Entry("a muted thread holds", func() registry.Binding {
			b := subscriberBinding(trustedRepo, true)
			b.Muted = true
			return b
		}(), fact(differ.CIFailing, trustedRepo, nobody), "muted thread"),
		Entry("a watcher's copy holds", func() registry.Binding {
			b := subscriberBinding(trustedRepo, true)
			b.Role = registry.Watcher
			return b
		}(), fact(differ.CIFailing, trustedRepo, nobody), "watched, not subscribed"),
		Entry("a dismissed review holds", subscriberBinding(trustedRepo, true),
			value(fact(differ.ReviewStateChanged, trustedRepo, member), "DISMISSED"), "a dismissed review"),
		Entry("a stranger closing a foreign thread in an untrusted repository holds", subscriberBinding(strangeRepo, false),
			value(fact(differ.StateChanged, strangeRepo, stranger), "CLOSED"),
			"untrusted repository, and its author is not in the wake list"),
		Entry("CI on a foreign thread holds", subscriberBinding(trustedRepo, false),
			fact(differ.CIFailing, trustedRepo, nobody), "not the account's own thread"),
		Entry("a push outside the session to an untrusted repository holds", subscriberBinding(strangeRepo, true),
			push(strangeRepo, differ.ValuePushed, nobody), "untrusted repository"),
		Entry("a review decision on a foreign thread with nothing beside it holds", subscriberBinding(trustedRepo, false),
			value(fact(differ.ReviewDecisionChanged, trustedRepo, nobody), "APPROVED"),
			"no review by an author in the wake list beside it"),
		Entry("a review decision on the account's own thread wakes", subscriberBinding(trustedRepo, true),
			value(fact(differ.ReviewDecisionChanged, trustedRepo, nobody), "APPROVED"), "the account's own thread"),
		Entry("labels added by a member hold", subscriberBinding(trustedRepo, true),
			fact(differ.LabelsAdded, trustedRepo, member), "this kind of change never wakes"),
		Entry("a foreign thread in an untrusted repository merged with no recorded actor holds", subscriberBinding(strangeRepo, false),
			value(fact(differ.StateChanged, strangeRepo, nobody), "MERGED"),
			"untrusted repository, and no author is recorded for it"),
		Entry("a foreign thread in a trusted repository merged with no recorded actor holds", subscriberBinding(trustedRepo, false),
			value(fact(differ.StateChanged, trustedRepo, nobody), "MERGED"),
			"no author is recorded for it, and the thread is not the account's own"),
	)

	It("words a review decision beside a member's review, and beside the account's own", func() {
		decision := value(fact(differ.ReviewDecisionChanged, trustedRepo, nobody), "APPROVED")
		Expect(explain(subscriberBinding(trustedRepo, false), value(fact(differ.ReviewStateChanged, trustedRepo, member), "APPROVED"),
			decision)).To(Equal([]string{"its author is in the wake list", "beside a review by an author in the wake list"}))
		Expect(explain(subscriberBinding(trustedRepo, true), value(fact(differ.ReviewStateChanged, trustedRepo, self), "APPROVED"),
			decision)).To(Equal([]string{"by the account itself", "the account's own push or review caused it"}))
	})

	It("takes a plain push as the session's own from its decision, without asking git again", func() {
		finder.HasCommitReturns(true, nil)
		b := subscriberBinding(trustedRepo, true)
		facts := []differ.Fact{push(trustedRepo, differ.ValuePushed, nobody), value(fact(differ.ReviewDecisionChanged, trustedRepo, nobody), "REVIEW_REQUIRED")}
		decided := p.DecideAll(ctx, facts, b, sessionDir)
		asked := finder.HasCommitCallCount()

		reasons := p.Explain(decided, b)

		Expect(finder.HasCommitCallCount()).To(Equal(asked))
		Expect([]string{reasons[0].String(), reasons[1].String()}).
			To(Equal([]string{"the session's own push", "the account's own push or review caused it"}))
	})

	It("words every fact on a host the policy lacks", func() {
		b := subscriberBinding(trustedRepo, true)
		b.Thread.Host = "unknown.test"
		Expect(explain(b, fact(differ.CIFailing, trustedRepo, nobody))).To(Equal([]string{"its host is not configured"}))
	})

	It("gives no reason for a decision its rules would not make", func() {
		b := subscriberBinding(trustedRepo, true)
		f := fact(differ.CIFailing, trustedRepo, nobody)
		reasons := p.Explain([]policy.Decision{{Fact: f, Disposition: policy.Suppress}}, b)
		Expect(reasons).To(Equal([]policy.Reason{policy.ReasonNone}))
		Expect(reasons[0].String()).To(BeEmpty())
	})

	DescribeTable("explains every decision of the wake and hold table with a reason of its own disposition, "+
		"true of its author",
		func(flagged bool) {
			actors := []forge.Actor{
				self, member, listed, stranger, typedBot, nobody,
				{Login: "ci-helper", Standing: "COLLABORATOR"},
				reporter,
				{Standing: "ADVISORY_COLLABORATOR"},
			}
			if !flagged {
				for i := range actors {
					actors[i].IsViewer = false
				}
			}
			kinds := []differ.FactKind{
				differ.StateChanged, differ.DraftChanged, differ.ReviewDecisionChanged, differ.ReviewStateChanged,
				differ.ItemsAdded, differ.ItemsEdited, differ.ItemsDeleted, differ.LabelsAdded, differ.LabelsRemoved,
				differ.HeadChanged, differ.CIFailing, differ.CIPassed, differ.ThreadUnreadable, differ.ActivityUnexamined,
				differ.LevelStated, differ.BindingChanged, differ.FactKind(0),
			}
			for _, repo := range []string{trustedRepo, strangeRepo, accountRepo} {
				for _, own := range []bool{true, false} {
					for _, kind := range []forge.ThreadKind{forge.Change, forge.Advisory} {
						b := subscriberBinding(repo, own)
						b.Kind = kind
						var facts []differ.Fact
						for _, k := range kinds {
							for _, a := range actors {
								f := fact(k, repo, a)
								if k == differ.HeadChanged {
									f.Value, f.HeadOID = differ.ValueForcePushed, headOID
								}
								facts = append(facts, f)
							}
						}
						decided := p.DecideAll(ctx, facts, b, sessionDir)
						for i, r := range p.Explain(decided, b) {
							at := fmt.Sprintf("%s own=%t kind %d fact %d", repo, own, kind, i)
							Expect(r).NotTo(Equal(policy.ReasonNone), at)
							Expect(r.Disposition()).To(Equal(decided[i].Disposition), "%s: %s", at, r)
							if a := facts[i].Actor; a.Login == "" && !a.IsViewer {
								Expect(authorWords).NotTo(ContainElement(r), "%s has no author: %s", at, r)
							}
						}
					}
				}
			}
		},
		Entry("with the account's flag on its own actors", true),
		Entry("with no actor flagged as the account, which the policy knows by its login", false),
	)
})
