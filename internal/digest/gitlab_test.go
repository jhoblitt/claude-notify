package digest_test

import (
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

const (
	gitLabHost = "gitlab.example.test"
	gitLabWeb  = "https://gitlab.example.test"
)

// gitLabWebOf is the GitLab host's web base, whatever the host.
func gitLabWebOf(string) string { return gitLabWeb }

var _ = Describe("Build with GitLab's words", func() {
	It("renders a merge request's facts in GitLab's words", func() {
		authors := speaks(roster{named: []string{"alice", "bob"}}.authors(), gitlab.Declaration(), gitLabWebOf)
		alice := forge.Actor{Login: "alice", Standing: "DEVELOPER"}
		bob := forge.Actor{Login: "bob", Standing: "MAINTAINER"}
		carol := forge.Actor{Login: "carol", Standing: "REPORTER"}
		b := registry.Binding{
			Thread:  forge.ThreadRef{Host: gitLabHost, Repo: "grp/sub/app", Space: gitlab.Space, Number: 7},
			NodeID:  "gid://gitlab/Project/1/merge_requests/7",
			RepoID:  "gid://gitlab/Project/1",
			Kind:    forge.Change,
			Own:     true,
			Session: "session-1",
			Role:    registry.Subscriber,
		}
		e := digest.Entry{Binding: b, Trusted: true, Facts: []differ.Fact{
			{Kind: differ.LevelStated, Value: "opened", HeadOID: headOID, CI: differ.CIStatePending},
			{Kind: differ.ItemsAdded, ItemKind: forge.Comment, Count: 2, Actor: alice},
			{Kind: differ.ItemsAdded, ItemKind: forge.InlineComment, Count: 3, Actor: carol},
			{Kind: differ.ReviewStateChanged, Value: "approved", Actor: alice},
			{Kind: differ.ReviewStateChanged, Value: "withdrawn", Actor: bob},
			{Kind: differ.CIFailing, HeadOID: headOID, Names: []string{"unit", "lint"}},
			{Kind: differ.CIPassed, HeadOID: headOID, Count: 1},
			{Kind: differ.HeadChanged, Value: differ.ValuePushed, HeadOID: headOID},
			// GitLab reports no actor of a draft change.
			{Kind: differ.DraftChanged, Value: differ.ValueDraft},
			{Kind: differ.LabelsAdded, Names: []string{"bug", "backend"}, Actor: carol},
			{Kind: differ.StateChanged, Value: "merged", Actor: bob},
		}}

		d := digest.Build([]digest.Entry{e}, authors, token, options())

		want, err := os.ReadFile("testdata/gitlab.golden")
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Text).To(Equal(string(want)))
	})
})
