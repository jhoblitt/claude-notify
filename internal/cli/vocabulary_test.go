package cli_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// ownerWord is a word of the role a thread once had, which no document a
// user reads names any more.
var ownerWord = regexp.MustCompile(`(?i)\b(owner|owners|owns|owned|owning|ownership|unowned)\b`)

// ownerPhrases are the only places a document may hold such a word, each in
// its file: a forge's word for an association or a role, the placeholder
// of a GitHub path, the owner of a repository, and the stored role an
// earlier release wrote, which this one reads. Each must still be there.
var ownerPhrases = []struct{ file, phrase string }{
	{"README.md", "OWNER/REPO"},
	{"README.md", "OWNER, MEMBER, COLLABORATOR"},
	{"README.md", "owners or owner/name"},
	{"README.md", "the repository's owner, its"},
	{"docs/demo.md", "OWNER/REPO"},
	{"docs/reference/advisories.md", "OWNER/REPO"},
	{"docs/reference/advisories.md", "that owns the repository has the association"},
	{"docs/reference/advisories.md", "as it names an owner, member or collaborator"},
	{"docs/reference/binding.md", "OWNER/REPO"},
	{"docs/reference/binding.md", "the owner of a repository"},
	{"docs/reference/commands.md", "OWNER/REPO"},
	{"docs/reference/commands.md", "OWNER, MEMBER, COLLABORATOR"},
	{"docs/reference/configuration.md", "OWNER/REPO"},
	{"docs/reference/configuration.md", "OWNER, MEMBER, COLLABORATOR"},
	{"docs/reference/configuration.md", "`OWNER`, `MEMBER`, `COLLABORATOR`"},
	{"docs/reference/configuration.md", "OWNER, MAINTAINER, DEVELOPER"},
	{"docs/reference/configuration.md", "owners or owner/name"},
	{"docs/reference/configuration.md", "an owner or `owner/name`"},
	{"docs/reference/configuration.md", "an owner or owner/name"},
	{"docs/reference/configuration.md", "a repository's owner, the members of the"},
	{"docs/reference/configuration.md", "that owns it, and its collaborators"},
	{"docs/reference/daemon.md", "`role: owner`"},
	{"docs/reference/daemon.md", "a role other than `owner` or `watcher`"},
	{"docs/reference/daemon.md", "a second `owner` of a thread"},
	{"docs/reference/gitlab.md", "OWNER/REPO"},
	{"docs/reference/gitlab.md", "`OWNER`, `MAINTAINER`"},
	{"docs/reference/gitlab.md", "OWNER, MAINTAINER, DEVELOPER"},
	{"docs/reference/gitlab.md", "whose role is owner"},
	{"docs/reference/waking.md", "`OWNER` owns it"},
	{"docs/reference/waking.md", "that owns it (every member"},
	{"docs/reference/waking.md", "as owner, member or collaborator"},
	{"docs/reference/waking.md", "(owner, member, collaborator"},
	{"plugins/thread-notify/skills/claude-notify/commands.md", "OWNER/REPO"},
}

// userDocuments are the files, relative to the repository, whose words a
// user or a session reads: README.md, AGENTS.md, every document under
// docs, the skill's two files and the plugin's manifests. marketplace.json
// is not among them: its owner key is the marketplace's, and required.
func userDocuments() []string {
	GinkgoHelper()
	files := []string{
		"README.md",
		"AGENTS.md",
		"plugins/thread-notify/skills/claude-notify/SKILL.md",
		"plugins/thread-notify/skills/claude-notify/commands.md",
		"plugins/thread-notify/hooks/hooks.json",
		"plugins/thread-notify/.claude-plugin/plugin.json",
	}
	err := filepath.WalkDir(filepath.Join(repoRoot, "docs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		rel, err := filepath.Rel(repoRoot, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	Expect(err).NotTo(HaveOccurred())
	return files
}

var _ = Describe("the documents a user reads", func() {
	It("name no owner of a thread, keeping only a forge's words and the stored role an earlier release wrote", func() {
		files := userDocuments()
		Expect(files).To(ContainElements("docs/reference/binding.md", "docs/demo.md"))
		var found []string
		for _, file := range files {
			raw, err := os.ReadFile(filepath.Join(repoRoot, file))
			Expect(err).NotTo(HaveOccurred())
			text := flat(string(raw))
			for _, p := range ownerPhrases {
				if p.file != file {
					continue
				}
				Expect(text).To(ContainSubstring(p.phrase), "%s no longer holds the allowed phrase %q", file, p.phrase)
				text = strings.ReplaceAll(text, p.phrase, " ")
			}
			for _, at := range ownerWord.FindAllStringIndex(text, -1) {
				found = append(found, file+": ..."+text[max(0, at[0]-40):min(len(text), at[1]+40)]+"...")
			}
		}
		Expect(found).To(BeEmpty())
	})

	It("are each listed for the phrases allowed in them", func() {
		files := userDocuments()
		for _, p := range ownerPhrases {
			Expect(files).To(ContainElement(p.file))
		}
	})
})
