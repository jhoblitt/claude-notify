package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// MaxOutput bounds the standard output ExecRunner keeps.
const MaxOutput = 4 << 20

// waitDelay bounds how long a command's pipes may outlive it once it has
// exited or been killed.
const waitDelay = time.Second

var (
	// ErrOutputTooLarge reports a command whose output passed MaxOutput.
	ErrOutputTooLarge = errors.New("command output over size limit")
	// ErrBadLookup reports a commit lookup in a relative directory or for
	// an id git could take for an option.
	ErrBadLookup = errors.New("refused commit lookup")
)

// Default time bounds for a command, when the context has none sooner.
const (
	DefaultExecTimeout = 30 * time.Second
	DefaultGitTimeout  = 5 * time.Second
)

// ExecRunner runs a program directly, with no shell, killed when the
// context ends or Timeout passes (DefaultExecTimeout when zero). Its
// standard error is discarded, so nothing the program writes there reaches
// an error.
type ExecRunner struct {
	Timeout time.Duration
}

// Output runs name with args and returns its standard output.
func (r ExecRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(r.Timeout, DefaultExecTimeout))
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // running the program the caller names, with no shell, is this type's job
	out := &capped{limit: MaxOutput}
	cmd.Stdout = out
	cmd.WaitDelay = waitDelay
	err := cmd.Run()
	if out.over {
		return nil, fmt.Errorf("running %s: %w", name, ErrOutputTooLarge)
	}
	if err != nil {
		return nil, fmt.Errorf("running %s: %w", name, err)
	}
	return out.buf, nil
}

// capped keeps the first limit bytes written to it and fails the write that
// passes them, which stops the copy from the program.
type capped struct {
	buf   []byte
	limit int
	over  bool
}

func (c *capped) Write(p []byte) (int, error) {
	if len(c.buf)+len(p) > c.limit {
		c.over = true
		return 0, ErrOutputTooLarge
	}
	c.buf = append(c.buf, p...)
	return len(p), nil
}

// GitCommitFinder looks for a commit with
// `git -C <dir> cat-file -e <oid>^{commit}`, killed when the context ends or
// Timeout passes (DefaultGitTimeout when zero). It looks only in the local
// object store and never fetches.
type GitCommitFinder struct {
	Timeout time.Duration
}

// HasCommit reports whether the repository at dir has commit oid. A
// repository that does not have it, a dir that is not a repository, and a
// dir inside a bare repository are false with no error; a git that could
// not run is an error.
func (f GitCommitFinder) HasCommit(ctx context.Context, dir, oid string) (bool, error) {
	if !filepath.IsAbs(dir) || oid == "" || strings.HasPrefix(oid, "-") {
		return false, fmt.Errorf("looking for commit %q in %q: %w", oid, dir, ErrBadLookup)
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(f.Timeout, DefaultGitTimeout))
	defer cancel()
	err := gitIn(ctx, dir, "cat-file", "-e", oid+"^{commit}").Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && ctx.Err() == nil:
		return false, nil
	}
	return false, fmt.Errorf("looking for commit %s in %s: %w", oid, dir, err)
}

// gitIn returns git run in dir, which the caller has checked is absolute,
// with args, in gitEnv, killed with ctx. A bare repository git would find by
// looking up from dir is refused: a repository can carry one as ordinary
// tracked files, with a reflog and objects its author wrote, and
// safe.bareRepository given on the command line is a setting no
// repository's own configuration can override.
func gitIn(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "safe.bareRepository=explicit", "-C", dir}, args...)...) //nolint:gosec // dir is absolute, checked by every caller; the arguments are the caller's fixed ones and checked ids
	cmd.Env = gitEnv()
	cmd.WaitDelay = waitDelay
	return cmd
}

// gitEnv is the daemon's environment without git's own variables, so a
// GIT_DIR or GIT_WORK_TREE the daemon inherited cannot point the lookup
// at another repository, plus two of its own: in a partial clone git would
// otherwise fetch a missing commit from the remote, finding another
// person's push and taking it for the session's own, and no lookup may
// stop to ask for credentials.
func gitEnv() []string {
	env := os.Environ()
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "GIT_") {
			out = append(out, kv)
		}
	}
	return append(out, "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
}

// SystemClock reads the system clock.
type SystemClock struct{}

// Now returns the current time.
func (SystemClock) Now() time.Time { return time.Now() }

var (
	_ forge.CommandRunner   = ExecRunner{}
	_ session.CommandRunner = ExecRunner{}
	_ policy.CommitFinder   = GitCommitFinder{}
)
