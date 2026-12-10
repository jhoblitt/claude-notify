package policy_test

import (
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/policy/policyfakes"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	viewer      = "me"
	trustedRepo = "trusted-org/widget"
	listedRepo  = "solo/listed"
	strangeRepo = "stranger/gadget"
	accountRepo = "Me/tool"
	sessionDir  = "/home/dev/src/widget"
	headOID     = "0123456789abcdef0123456789abcdef01234567"
)

// Actors are values; specs copy them and never mutate the originals.
var (
	self     = forge.Actor{Login: viewer, IsViewer: true, Association: "OWNER"}
	member   = forge.Actor{Login: "maint", Association: "MEMBER"}
	listed   = forge.Actor{Login: "friend", Association: "NONE"}
	stranger = forge.Actor{Login: "rando", Association: "NONE"}
	typedBot = forge.Actor{Login: "dependabot[bot]", IsBot: true, Association: "NONE"}
	nobody   = forge.Actor{}
)

func testConfig() policy.Config {
	return policy.Config{
		TrustedRepos:     []string{"trusted-org", "solo/listed"},
		WakeLogins:       []string{"friend"},
		BotLogins:        []string{"ci-helper"},
		WakeAssociations: policy.DefaultWakeAssociations(),
	}
}

func thread(repo string) forge.ThreadRef {
	return forge.ThreadRef{Host: "github.com", Repo: repo, Number: 7}
}

func ownerBinding(repo string, own bool) registry.Binding {
	return registry.Binding{
		Thread:  thread(repo),
		Kind:    forge.PullRequest,
		Own:     own,
		Session: "sess-1",
		Role:    registry.Owner,
	}
}

func fact(kind differ.FactKind, repo string, actor forge.Actor) differ.Fact {
	return differ.Fact{Kind: kind, Thread: thread(repo), Actor: actor}
}

func newPolicy(finder *policyfakes.FakeCommitFinder) *policy.Policy {
	return policy.New(testConfig(), viewer, finder)
}
