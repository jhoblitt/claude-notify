package digest_test

import (
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// gitLabBinding is session-1's subscriber binding of thread number of kind in
// space of project 1 on the GitLab host, at path.
func gitLabBinding(kind forge.ThreadKind, space, path string, number int) registry.Binding {
	segment := "merge_requests"
	if space == gitlab.IssueSpace {
		segment = "issues"
	}
	return registry.Binding{
		Thread:  forge.ThreadRef{Host: gitLabHost, Repo: path, Space: space, Number: number},
		NodeID:  "gid://gitlab/Project/1/" + segment + "/7",
		RepoID:  "gid://gitlab/Project/1",
		Kind:    kind,
		Session: "session-1",
		Role:    registry.Subscriber,
	}
}

var _ = Describe("Build with GitLab's words for an issue", func() {
	It("renders an issue beside the merge request of its number, each with its own sigil and link", func() {
		authors := speaks(roster{named: []string{"alice", "bob"}}.authors(), gitlab.Declaration(), gitLabWebOf)
		alice := forge.Actor{Login: "alice", Standing: "DEVELOPER"}
		bob := forge.Actor{Login: "bob", Standing: "MAINTAINER"}
		carol := forge.Actor{Login: "carol", Standing: "REPORTER"}
		issue := gitLabBinding(forge.Issue, gitlab.IssueSpace, "grp/sub/app", 7)
		mr := gitLabBinding(forge.Change, gitlab.Space, "grp/sub/app", 7)
		mr.Own = true
		entries := []digest.Entry{
			{Binding: issue, Trusted: true, Facts: []differ.Fact{
				{Kind: differ.LevelStated, Value: "opened"},
				{Kind: differ.ItemsAdded, ItemKind: forge.Comment, Count: 2, Actor: bob},
				{Kind: differ.LabelsAdded, Names: []string{"bug"}, Actor: carol},
				{Kind: differ.StateChanged, Value: "closed", Actor: bob},
			}},
			{Binding: mr, Trusted: true, Facts: []differ.Fact{
				{Kind: differ.LevelStated, Value: "opened", HeadOID: headOID, CI: differ.CIStatePending},
				{Kind: differ.ItemsAdded, ItemKind: forge.Comment, Count: 1, Actor: alice},
			}},
		}

		d := digest.Build(entries, authors, token, options())

		want, err := os.ReadFile("testdata/gitlab-issue.golden")
		Expect(err).NotTo(HaveOccurred())
		Expect(d.Text).To(Equal(string(want)))
	})

	It("keeps a github.com issue and a GitLab issue of one path and number apart, each with its own link", func() {
		authors := roster{named: []string{"bob"}}.authors()
		authors.WordingStub = func(h string) (forge.Declaration, string, bool) {
			switch h {
			case host:
				return github.Declaration(), "https://github.com", true
			case gitLabHost:
				return gitlab.Declaration(), gitLabWeb, true
			}
			return forge.Unconfigured(), "", false
		}
		authors.ProvidersReturns([]forge.Declaration{github.Declaration(), gitlab.Declaration()})
		gitHubIssue := registry.Binding{
			Thread: forge.ThreadRef{Host: host, Repo: "grp/app", Number: 7}, NodeID: "I_node", RepoID: "R_node",
			Kind: forge.Issue, Session: "session-1", Role: registry.Subscriber,
		}
		gitLabIssue := gitLabBinding(forge.Issue, gitlab.IssueSpace, "grp/app", 7)
		entries := []digest.Entry{
			{Binding: gitHubIssue, Trusted: true, Facts: []differ.Fact{
				{Kind: differ.ItemsAdded, ItemKind: forge.Comment, Count: 1, Actor: forge.Actor{Login: "bob", Standing: "MEMBER"}},
			}},
			{Binding: gitLabIssue, Trusted: true, Facts: []differ.Fact{
				{Kind: differ.StateChanged, Value: "closed", Actor: forge.Actor{Login: "bob", Standing: "MAINTAINER"}},
			}},
		}

		d := digest.Build(entries, authors, token, options())

		blocks := strings.Split(d.Text, "\n\n")
		Expect(blocks).To(HaveLen(4), "the preamble, two threads' blocks and the closing:\n%s", d.Text)
		Expect(blocks[1]).To(Equal("grp/app#7 (issue you did not open)\n" +
			"  https://github.com/grp/app/issues/7\n" +
			"- 1 new comment from @bob (member)."))
		Expect(blocks[2]).To(Equal("grp/app#7 (issue you did not open)\n" +
			"  https://gitlab.example.test/grp/app/-/issues/7\n" +
			"- Closed by @bob (maintainer)."))
		Expect(d.Text).To(HavePrefix("[claude-notify " + token + "] Automated GitHub and GitLab activity report,"))
	})
})
