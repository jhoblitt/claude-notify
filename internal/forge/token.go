package forge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

//go:generate go tool counterfeiter -generate

// TokenEnv names the environment variable holding a GitHub token; when set
// it wins over the gh login.
const TokenEnv = "CLAUDE_NOTIFY_GITHUB_TOKEN"

// ErrNoToken reports that no GitHub token could be found.
var ErrNoToken = errors.New("no github token: log in with `gh auth login` or set " + TokenEnv)

// TokenSource supplies the token each request is sent with.
//
//counterfeiter:generate . TokenSource
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// CommandRunner runs a program and returns its standard output.
//
//counterfeiter:generate . CommandRunner
type CommandRunner interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

// GHToken is a TokenSource that reads TokenEnv and, when it is unset or
// empty, the output of `gh auth token`. It looks again on every call, so a
// token rotated under it is picked up.
type GHToken struct {
	run CommandRunner
}

var _ TokenSource = (*GHToken)(nil)

// GHTokenSource returns a GHToken that runs gh through run.
func GHTokenSource(run CommandRunner) *GHToken {
	return &GHToken{run: run}
}

// Token returns the token from TokenEnv, else from `gh auth token`. When
// neither gives one, the error matches ErrNoToken.
func (s *GHToken) Token(ctx context.Context) (string, error) {
	if tok := strings.TrimSpace(os.Getenv(TokenEnv)); tok != "" {
		return tok, nil
	}
	out, err := s.run.Output(ctx, "gh", "auth", "token")
	if err != nil {
		return "", fmt.Errorf("%w: running gh auth token: %w", ErrNoToken, err)
	}
	tok := strings.TrimSpace(string(out))
	if tok == "" {
		return "", ErrNoToken
	}
	return tok, nil
}
