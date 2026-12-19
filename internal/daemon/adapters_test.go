package daemon_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/session"
)

var _ = Describe("ExecRunner", func() {
	It("returns a command's standard output", func(ctx SpecContext) {
		out, err := daemon.ExecRunner{}.Output(ctx, "echo", "hello")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(out)).To(Equal("hello\n"))
	})

	It("runs no shell, so its arguments are not interpreted", func(ctx SpecContext) {
		out, err := daemon.ExecRunner{}.Output(ctx, "echo", "$HOME;", "`id`")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(out)).To(Equal("$HOME; `id`\n"))
	})

	It("fails a command that exits non-zero", func(ctx SpecContext) {
		_, err := daemon.ExecRunner{}.Output(ctx, "false")
		Expect(err).To(HaveOccurred())
	})

	It("refuses output over the limit", func(ctx SpecContext) {
		_, err := daemon.ExecRunner{}.Output(ctx, "head", "-c", "5000000", "/dev/zero")
		Expect(err).To(MatchError(daemon.ErrOutputTooLarge))
		Expect(session.ListingFailure(err)).To(Equal(session.ListingTooLarge), "a listing's read words it so")
	})

	It("stops a command at its own time bound when the context has none", func() {
		start := time.Now()
		_, err := daemon.ExecRunner{Timeout: 100 * time.Millisecond}.Output(context.Background(), "sleep", "10")
		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
	})

	It("stops a command when the context's deadline passes", func(ctx SpecContext) {
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := daemon.ExecRunner{}.Output(short, "sleep", "10")
		Expect(err).To(HaveOccurred())
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second))
	})
})

var _ = Describe("GitCommitFinder", func() {
	var dir, oid string

	git := func(ctx context.Context, args ...string) string {
		GinkgoHelper()
		cmd := exec.CommandContext(ctx, "git", append([]string{
			"-C", dir,
			"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.Output()
		Expect(err).NotTo(HaveOccurred(), "git %v", args)
		return strings.TrimSpace(string(out))
	}

	BeforeEach(func(ctx SpecContext) {
		dir = GinkgoT().TempDir()
		git(ctx, "init", "-q")
		git(ctx, "commit", "-q", "--allow-empty", "-m", "one")
		oid = git(ctx, "rev-parse", "HEAD")
	})

	It("finds a commit the repository has", func(ctx SpecContext) {
		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, dir, oid)).To(BeTrue())
	})

	It("does not find a commit the repository lacks", func(ctx SpecContext) {
		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, dir, strings.Repeat("e", 40))).To(BeFalse())
	})

	It("does not find a tree as a commit", func(ctx SpecContext) {
		tree := git(ctx, "rev-parse", "HEAD^{tree}")
		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, dir, tree)).To(BeFalse())
	})

	It("finds nothing in a directory that is not a repository", func(ctx SpecContext) {
		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, GinkgoT().TempDir(), oid)).To(BeFalse())
	})

	It("does not fetch a commit a partial clone lacks, and reports it missing", func(ctx SpecContext) {
		git(ctx, "config", "uploadpack.allowFilter", "true")
		git(ctx, "config", "uploadpack.allowAnySHA1InWant", "true")
		clone := filepath.Join(GinkgoT().TempDir(), "clone")
		git(ctx, "clone", "-q", "--filter=blob:none", "file://"+dir, clone)
		git(ctx, "commit", "-q", "--allow-empty", "-m", "someone else's push")
		foreign := git(ctx, "rev-parse", "HEAD")

		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, clone, foreign)).To(BeFalse())

		has := exec.CommandContext(ctx, "git", "-C", clone, "cat-file", "-e", foreign+"^{commit}")
		has.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
		Expect(has.Run()).To(HaveOccurred(), "the clone's object store gained the commit")
		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, clone, oid)).To(BeTrue(), "a commit the clone has")
	})

	It("finds a commit from a linked worktree", func(ctx SpecContext) {
		wt := filepath.Join(GinkgoT().TempDir(), "wt")
		git(ctx, "worktree", "add", "-q", "--detach", wt)

		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, wt, oid)).To(BeTrue())
	})

	It("finds a commit from a worktree of a bare clone, and nothing in the bare clone itself", func(ctx SpecContext) {
		bare := filepath.Join(GinkgoT().TempDir(), "repo.git")
		git(ctx, "clone", "-q", "--bare", dir, bare)
		wt := filepath.Join(GinkgoT().TempDir(), "wt")
		addWorktree := exec.CommandContext(ctx, "git", "-C", bare, "worktree", "add", "-q", "--detach", wt)
		addWorktree.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		Expect(addWorktree.Run()).To(Succeed())

		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, wt, oid)).To(BeTrue())
		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, bare, oid)).To(BeFalse(),
			"a session whose directory is the bare repository itself is not read")
	})

	It("finds nothing in a bare repository a cloned repository carries as tracked files", func(ctx SpecContext) {
		bare := filepath.Join(dir, "fixtures", "repo.git")
		git(ctx, "init", "-q", "--bare", bare)
		inner := exec.CommandContext(ctx, "git", "-C", bare, "-c", "user.name=t", "-c", "user.email=t@example.com",
			"commit-tree", "4b825dc642cb6eb9a060e54bf8d69288fbee4904", "-m", "planted")
		inner.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := inner.Output()
		Expect(err).NotTo(HaveOccurred())
		planted := strings.TrimSpace(string(out))
		Expect(os.WriteFile(filepath.Join(bare, "refs", "heads", "main"), []byte(planted+"\n"), 0o600)).To(Succeed(),
			"a tracked ref, without which git does not take the directory for a repository")
		git(ctx, "add", "-A")
		git(ctx, "commit", "-q", "-m", "with a fixture")
		clone := filepath.Join(GinkgoT().TempDir(), "clone")
		git(ctx, "clone", "-q", dir, clone)

		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, filepath.Join(clone, "fixtures", "repo.git"), planted)).
			To(BeFalse())
		Expect(daemon.GitCommitFinder{}.HasCommit(ctx, clone, oid)).To(BeTrue(), "the clone itself is still read")
	})

	It("refuses a relative directory and an id git could read as an option", func(ctx SpecContext) {
		_, err := daemon.GitCommitFinder{}.HasCommit(ctx, filepath.Base(dir), oid)
		Expect(err).To(MatchError(daemon.ErrBadLookup))
		_, err = daemon.GitCommitFinder{}.HasCommit(ctx, dir, "--output=x")
		Expect(err).To(MatchError(daemon.ErrBadLookup))
	})
})
