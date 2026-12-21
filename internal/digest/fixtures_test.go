package digest_test

import (
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/digest/digestfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	host  = "github.com"
	token = "prr-3f9a-0042"
)

var asOf = time.Date(2026, 12, 9, 18, 41, 7, 0, time.UTC)

// roster is what a fake Authors knows: the developer's wake-logins and
// listed bots, and the logins the policy names besides them (in a
// trusted repository, those with standing there).
type roster struct {
	wakeLogins, listedBots, named []string
}

// authors answers as the policy would for r: the account is the actor
// flagged as it; a wake-login or a listed bot is named anywhere, and so is
// a login in r.named.
func (r roster) authors() *digestfakes.FakeAuthors {
	a := &digestfakes.FakeAuthors{}
	a.IsViewerStub = func(actor forge.Actor, _ string) bool { return actor.IsViewer }
	a.WakeLoginStub = func(_, login string) bool { return slices.Contains(r.wakeLogins, login) }
	a.ListedBotStub = func(_, login string) bool { return slices.Contains(r.listedBots, login) }
	a.NamedStub = func(actor forge.Actor, _, _ string) bool {
		return slices.Contains(r.wakeLogins, actor.Login) || slices.Contains(r.listedBots, actor.Login) ||
			slices.Contains(r.named, actor.Login)
	}
	return speaks(a, github.Declaration(), hostWeb)
}

// nobodyNamed is authors that name nobody and list nobody.
func nobodyNamed() *digestfakes.FakeAuthors { return roster{}.authors() }

// speaks makes every host configured for a, with decl's words and the web
// base webOf gives it, and decl its one provider.
func speaks(a *digestfakes.FakeAuthors, decl forge.Declaration, webOf func(host string) string) *digestfakes.FakeAuthors {
	a.WordingStub = func(h string) (forge.Declaration, string, bool) { return decl, webOf(h), true }
	a.ProvidersReturns([]forge.Declaration{decl})
	return a
}

// gitHubWeb is github.com's web base, whatever the host.
func gitHubWeb(string) string { return "https://github.com" }

// hostWeb is the web base a link had before hosts carried one: https://
// and the host, reduced as a path, so https://github.com for github.com.
func hostWeb(h string) string { return "https://" + digest.ReducePath(h, 100) }

func ownPR(repo string, number int) registry.Binding {
	return registry.Binding{
		Thread:  forge.ThreadRef{Host: host, Repo: repo, Number: number},
		NodeID:  "PR_node",
		RepoID:  "R_node",
		Kind:    forge.Change,
		Own:     true,
		Session: "session-1",
		Role:    registry.Subscriber,
	}
}

func options() digest.Options {
	return digest.Options{AsOf: asOf}
}
