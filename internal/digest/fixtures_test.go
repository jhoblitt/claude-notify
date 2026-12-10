package digest_test

import (
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/digest/digestfakes"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	host  = "github.com"
	token = "prr-3f9a-0042"
)

var asOf = time.Date(2026, 12, 9, 18, 41, 7, 0, time.UTC)

// classes returns authors that know the viewer, the given logins and the
// listed bots, and put everyone else in the other class.
func classes(known map[string]policy.AuthorClass, listedBots ...string) *digestfakes.FakeAuthors {
	a := &digestfakes.FakeAuthors{}
	a.ClassStub = func(actor forge.Actor, _ string) policy.AuthorClass {
		if actor.IsViewer {
			return policy.Self
		}
		if c, ok := known[actor.Login]; ok {
			return c
		}
		return policy.Other
	}
	a.ListedBotStub = func(login string) bool {
		return slices.Contains(listedBots, login)
	}
	return a
}

func ownPR(repo string, number int) registry.Binding {
	return registry.Binding{
		Thread:  forge.ThreadRef{Host: host, Repo: repo, Number: number},
		NodeID:  "PR_node",
		RepoID:  "R_node",
		Kind:    forge.PullRequest,
		Own:     true,
		Session: "session-1",
		Role:    registry.Owner,
	}
}

func options() digest.Options {
	return digest.Options{AsOf: asOf}
}
