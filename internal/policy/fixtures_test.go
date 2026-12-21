package policy_test

import (
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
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
	self     = forge.Actor{Login: viewer, IsViewer: true, Standing: "OWNER"}
	member   = forge.Actor{Login: "maint", Standing: "MEMBER"}
	listed   = forge.Actor{Login: "friend", Standing: "NONE"}
	stranger = forge.Actor{Login: "rando", Standing: "NONE"}
	typedBot = forge.Actor{Login: "dependabot[bot]", IsBot: true, Standing: "NONE"}
	nobody   = forge.Actor{}
)

func testConfig() policy.Config {
	return policy.Config{
		TrustedRepos:     []string{"trusted-org", "solo/listed"},
		WakeLogins:       []string{"friend"},
		BotLogins:        []string{"ci-helper"},
		WakeAssociations: github.Declaration().DefaultWake,
	}
}

func thread(repo string) forge.ThreadRef {
	return forge.ThreadRef{Host: "github.com", Repo: repo, Number: 7}
}

func subscriberBinding(repo string, own bool) registry.Binding {
	return registry.Binding{
		Thread:  thread(repo),
		Kind:    forge.Change,
		Own:     own,
		Session: "sess-1",
		Role:    registry.Subscriber,
	}
}

func fact(kind differ.FactKind, repo string, actor forge.Actor) differ.Fact {
	return differ.Fact{Kind: kind, Thread: thread(repo), Actor: actor}
}

// githubPolicy is a policy whose one host is github.com, configured by cfg
// as the top-level keys configure it, for the account login.
func githubPolicy(cfg policy.Config, login string, finder policy.CommitFinder) *policy.Policy {
	p := policy.New([]policy.Host{policy.HostFromConfig("github.com", "https://github.com", github.Declaration(), cfg)},
		cfg.Budgets, finder)
	p.SetViewer("github.com", login)
	return p
}

func newPolicy(finder *policyfakes.FakeCommitFinder) *policy.Policy {
	return githubPolicy(testConfig(), viewer, finder)
}
