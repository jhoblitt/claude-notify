package gitlab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// ErrNoToken reports that no GitLab token could be found.
var ErrNoToken = forge.Mark(errors.New("no gitlab token: set token-env or token-file in the host's settings, or log in with glab"),
	forge.ErrNoToken)

// glabOptional are the variables glab is given when they are set: where it
// finds its configuration and a keyring.
var glabOptional = []string{"XDG_CONFIG_HOME", "GLAB_CONFIG_DIR", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"}

// GlabToken returns a source that runs, through run,
//
//	env -i PATH=… HOME=… [the variables of glabOptional that are set]
//	GLAB_SEND_TELEMETRY=false GLAB_CHECK_UPDATE=false
//	glab config get token --host <host>
//
// and yields what glab prints, trimmed. env -i keeps every other variable
// from glab, GITLAB_TOKEN and GITLAB_HOST among them; the two switches keep
// it from contacting anything but the host. host is a web base's host, with
// its port when it has one, as glab's configuration names it. It asks glab
// on every call.
func GlabToken(run forge.CommandRunner, host string) forge.TokenSource {
	return glabToken{run: run, host: host}
}

type glabToken struct {
	run  forge.CommandRunner
	host string
}

// Token returns the token glab prints for the host. When glab fails, or
// prints nothing or something that is not a token, the error matches
// ErrNoToken and quotes nothing glab printed.
func (g glabToken) Token(ctx context.Context) (string, error) {
	args := []string{"-i", "PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	for _, name := range glabOptional {
		if v, ok := os.LookupEnv(name); ok {
			args = append(args, name+"="+v)
		}
	}
	args = append(args, "GLAB_SEND_TELEMETRY=false", "GLAB_CHECK_UPDATE=false",
		"glab", "config", "get", "token", "--host", g.host)
	out, err := g.run.Output(ctx, "env", args...)
	if err != nil {
		return "", fmt.Errorf("%w: running glab: %w", ErrNoToken, err)
	}
	tok := strings.TrimSpace(string(out))
	if !forge.ValidToken(tok) {
		return "", ErrNoToken
	}
	return tok, nil
}
