package daemon_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
)

var _ = Describe("GitReflog", func() {
	var (
		other, here string
		// base is the commit both repositories start from; fetched and
		// fetched2 are commits made in the other repository and fetched here.
		base, fetched, fetched2 string
	)

	git := func(ctx context.Context, dir string, env []string, args ...string) string {
		GinkgoHelper()
		cmd := exec.CommandContext(ctx, "git", append([]string{
			"-C", dir,
			"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
			"-c", "init.defaultBranch=main",
		}, args...)...)
		cmd.Env = append(os.Environ(), append([]string{
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true",
		}, env...)...)
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	// at dates a commit, so the same message made here at another time is
	// another commit.
	at := func(date string) []string {
		return []string{"GIT_COMMITTER_DATE=" + date, "GIT_AUTHOR_DATE=" + date}
	}
	head := func(ctx context.Context) string {
		GinkgoHelper()
		return git(ctx, here, nil, "rev-parse", "HEAD")
	}
	madeHere := func(ctx context.Context, oids ...string) bool {
		GinkgoHelper()
		made, err := daemon.GitReflog{}.MadeHere(ctx, here, oids)
		Expect(err).NotTo(HaveOccurred())
		return made
	}

	BeforeEach(func(ctx SpecContext) {
		root := GinkgoT().TempDir()
		other, here = filepath.Join(root, "other"), filepath.Join(root, "here")
		git(ctx, root, nil, "init", "-q", other)
		git(ctx, other, at("2020-01-01T00:00:00Z"), "commit", "-q", "--allow-empty", "-m", "base")
		base = git(ctx, other, nil, "rev-parse", "HEAD")
		git(ctx, root, nil, "clone", "-q", other, here)
		git(ctx, other, at("2020-01-02T00:00:00Z"), "commit", "-q", "--allow-empty", "-m", "fetched")
		fetched = git(ctx, other, nil, "rev-parse", "HEAD")
		git(ctx, other, at("2020-01-03T00:00:00Z"), "commit", "-q", "--allow-empty", "-m", "fetched two")
		fetched2 = git(ctx, other, nil, "rev-parse", "HEAD")
		git(ctx, here, nil, "fetch", "-q", "origin")
	})

	It("passes a commit made here, and not one fetched from another repository", func(ctx SpecContext) {
		git(ctx, here, nil, "commit", "-q", "--allow-empty", "-m", "made here")
		made := head(ctx)

		Expect(madeHere(ctx, made)).To(BeTrue())
		Expect(madeHere(ctx, fetched)).To(BeFalse(), "fetched, never checked out")
		Expect(madeHere(ctx, base)).To(BeFalse(), "cloned")
		Expect(madeHere(ctx, fetched, made)).To(BeTrue(), "any of the ids")
	})

	It("does not pass a fetched commit HEAD was moved to by a checkout, a fast-forward or a reset", func(ctx SpecContext) {
		git(ctx, here, nil, "merge", "-q", "--ff-only", "origin/main~1")
		git(ctx, here, nil, "checkout", "-q", "-b", "review", "origin/main")
		git(ctx, here, nil, "reset", "-q", "--hard", base)

		Expect(madeHere(ctx, fetched, fetched2, base)).To(BeFalse())
	})

	It("passes an amended commit, and the commit it replaced", func(ctx SpecContext) {
		git(ctx, here, nil, "commit", "-q", "--allow-empty", "-m", "first")
		first := head(ctx)
		git(ctx, here, nil, "commit", "-q", "--amend", "--allow-empty", "-m", "amended")

		Expect(madeHere(ctx, head(ctx))).To(BeTrue())
		Expect(madeHere(ctx, first)).To(BeTrue())
	})

	It("passes an amend of a fetched commit, and not the fetched commit", func(ctx SpecContext) {
		git(ctx, here, nil, "checkout", "-q", "-b", "review", fetched)
		git(ctx, here, nil, "commit", "-q", "--amend", "--allow-empty", "-m", "fetched, amended here")

		Expect(madeHere(ctx, head(ctx))).To(BeTrue())
		Expect(madeHere(ctx, fetched)).To(BeFalse())
	})

	It("passes a cherry-pick, and not a cherry-pick that fast-forwarded to the fetched commit", func(ctx SpecContext) {
		git(ctx, here, nil, "cherry-pick", "--allow-empty", fetched2)
		picked := head(ctx)
		git(ctx, here, nil, "reset", "-q", "--hard", base)
		git(ctx, here, nil, "cherry-pick", "--ff", fetched)

		Expect(head(ctx)).To(Equal(fetched), "the second cherry-pick fast-forwarded")
		Expect(madeHere(ctx, picked)).To(BeTrue())
		Expect(madeHere(ctx, fetched, fetched2)).To(BeFalse())
	})

	It("passes a commit a rebase rewrote, and not fetched commits a rebase only fast-forwarded over", func(ctx SpecContext) {
		git(ctx, here, nil, "commit", "-q", "--allow-empty", "-m", "local")
		git(ctx, here, nil, "rebase", "-q", "origin/main")
		rebased := head(ctx)
		script := filepath.Join(GinkgoT().TempDir(), "todo.sh")
		Expect(os.WriteFile(script, []byte("#!/bin/sh\n"+
			"grep -v '^#' \"$1\" | grep -v '^$' > \"$1.picks\"\n"+
			"{ echo 'exec true'; cat \"$1.picks\"; } > \"$1\"\n"), 0o700)).To(Succeed())
		git(ctx, here, nil, "checkout", "-q", "-b", "review", fetched2)
		git(ctx, here, []string{"GIT_SEQUENCE_EDITOR=" + script}, "rebase", "-q", "-i", base)

		Expect(head(ctx)).To(Equal(fetched2), "every pick fast-forwarded")
		Expect(madeHere(ctx, rebased)).To(BeTrue())
		Expect(madeHere(ctx, fetched, fetched2)).To(BeFalse())
	})

	It("passes a commit a plain git pull that rebases picked, and not the fetched commits it rebased onto",
		func(ctx SpecContext) {
			git(ctx, here, nil, "commit", "-q", "--allow-empty", "-m", "local")
			git(ctx, here, nil, "config", "pull.rebase", "true")
			git(ctx, here, nil, "pull")

			Expect(git(ctx, here, nil, "reflog", "show", "-1", "--format=%gs", "HEAD@{1}")).To(Equal("pull (pick): local"))
			Expect(madeHere(ctx, head(ctx))).To(BeTrue())
			Expect(madeHere(ctx, fetched, fetched2)).To(BeFalse())
		})

	It("passes a merge commit a clean merge or pull made, and not a merge or pull that fast-forwarded",
		func(ctx SpecContext) {
			git(ctx, here, nil, "commit", "-q", "--allow-empty", "-m", "local")
			git(ctx, here, nil, "merge", "--no-edit", "origin/main~1")
			merged := head(ctx)
			git(ctx, here, nil, "config", "pull.rebase", "false")
			git(ctx, here, nil, "pull", "--no-edit")
			pulled := head(ctx)
			git(ctx, here, nil, "checkout", "-q", "-b", "ff", base)
			git(ctx, here, nil, "pull", "--ff-only", "origin", "main")
			git(ctx, here, nil, "checkout", "-q", "-b", "ff2", base)
			git(ctx, here, nil, "merge", "--ff-only", "origin/main~1")

			Expect(madeHere(ctx, merged)).To(BeTrue(), "merge <name>: Merge made by ...")
			Expect(madeHere(ctx, pulled)).To(BeTrue(), "pull <args>: Merge made by ...")
			Expect(madeHere(ctx, fetched, fetched2)).To(BeFalse(), "fast-forwards")
		})

	It("passes a commit made in a linked worktree there, and not in the main worktree", func(ctx SpecContext) {
		wt := filepath.Join(GinkgoT().TempDir(), "wt")
		git(ctx, here, nil, "worktree", "add", "-q", "-b", "work", wt, base)
		git(ctx, wt, nil, "commit", "-q", "--allow-empty", "-m", "in the worktree")
		made := git(ctx, wt, nil, "rev-parse", "HEAD")

		Expect(daemon.GitReflog{}.MadeHere(ctx, wt, []string{made})).To(BeTrue())
		Expect(madeHere(ctx, made)).To(BeFalse(), "each worktree has its own HEAD reflog")
	})

	It("passes nothing from a bare repository a cloned repository carries as tracked files", func(ctx SpecContext) {
		bare := filepath.Join(here, "fixtures", "repo.git")
		git(ctx, here, nil, "init", "-q", "--bare", bare)
		planted := git(ctx, bare, nil, "commit-tree", "4b825dc642cb6eb9a060e54bf8d69288fbee4904", "-m", "planted")
		Expect(os.WriteFile(filepath.Join(bare, "refs", "heads", "main"), []byte(planted+"\n"), 0o600)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(bare, "logs"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(bare, "logs", "HEAD"), []byte(strings.Repeat("0", 40)+" "+planted+
			" t <t@example.com> 1700000000 +0000\tcommit: forged\n"), 0o600)).To(Succeed())
		git(ctx, here, nil, "add", "-A")
		git(ctx, here, nil, "commit", "-q", "-m", "with a fixture")
		clone := filepath.Join(GinkgoT().TempDir(), "clone")
		git(ctx, filepath.Dir(clone), nil, "clone", "-q", here, clone)

		made, err := daemon.GitReflog{}.MadeHere(ctx, filepath.Join(clone, "fixtures", "repo.git"), []string{planted})
		Expect(err).NotTo(HaveOccurred())
		Expect(made).To(BeFalse())
	})

	It("passes a commit an applied patch made", func(ctx SpecContext) {
		Expect(os.WriteFile(filepath.Join(here, "f"), []byte("x\n"), 0o600)).To(Succeed())
		git(ctx, here, nil, "add", "f")
		git(ctx, here, nil, "commit", "-q", "-m", "patch")
		original := head(ctx)
		patches := GinkgoT().TempDir()
		git(ctx, here, nil, "format-patch", "-q", "-1", "-o", patches)
		git(ctx, here, nil, "reset", "-q", "--hard", base)
		files, err := filepath.Glob(filepath.Join(patches, "*.patch"))
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(HaveLen(1))
		git(ctx, here, at("2021-01-01T00:00:00Z"), "am", "-q", files[0])

		Expect(head(ctx)).NotTo(Equal(original))
		Expect(madeHere(ctx, head(ctx))).To(BeTrue())
	})

	It("does not pass a fetched commit whose id a commit made here quotes as if it were an entry", func(ctx SpecContext) {
		git(ctx, here, nil, "commit", "-q", "--allow-empty", "-m", fetched+" commit: forged")
		git(ctx, here, nil, "commit", "-q", "--allow-empty", "-m", "x\n"+fetched+" commit: forged\n\x01"+fetched+" am: y")

		Expect(madeHere(ctx, fetched)).To(BeFalse())
	})

	It("passes nothing in a directory that is not a repository", func(ctx SpecContext) {
		made, err := daemon.GitReflog{}.MadeHere(ctx, GinkgoT().TempDir(), []string{fetched})
		Expect(err).NotTo(HaveOccurred())
		Expect(made).To(BeFalse())
	})

	DescribeTable("refuses, running nothing, a relative directory and an id that is not a full commit id",
		func(ctx SpecContext, relative bool, oid string) {
			dir := here
			if relative {
				dir = filepath.Base(here)
			}
			_, err := daemon.GitReflog{}.MadeHere(ctx, dir, []string{base, oid})
			Expect(err).To(MatchError(daemon.ErrBadLookup))
		},
		Entry("a relative directory", true, strings.Repeat("a", 40)),
		Entry("an option", false, "--output=x"),
		Entry("a revision expression", false, "HEAD"),
		Entry("an abbreviated id", false, strings.Repeat("a", 12)),
		Entry("an id with a newline", false, strings.Repeat("a", 39)+"\n"),
		Entry("an id that is not hexadecimal", false, strings.Repeat("g", 40)),
	)
})
