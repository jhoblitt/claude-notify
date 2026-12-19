package cli

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// notThisSession is the daemon's live listing check for a session the
// daemon doctor reached does not list, while doctor's own listing does.
const notThisSession = "the daemon this command reached does not see this session; the usual cause is that it " +
	"runs under another Claude configuration directory: this session's hooks and commands reach another " +
	"account's daemon (set CLAUDE_NOTIFY_CONFIG to this account's configuration file), or the daemon runs " +
	"without this account's CLAUDE_CONFIG_DIR"

// checkDirectories names the configuration file, the runtime directory and
// the state directory this invocation uses, each reduced as a name: what
// tells one daemon's configuration from another's.
func checkDirectories(v *viper.Viper) check {
	file, runtime, state := "no config file", "no runtime directory", "no state directory"
	if name, err := configFile(v); err == nil && name != "" {
		file = "config file " + reduced(name)
	}
	if dir, err := runtimeDir(v); err == nil {
		runtime = "runtime directory " + reduced(dir)
	}
	if dir, err := stateDir(v); err == nil {
		state = "state directory " + reduced(dir)
	}
	return check{"directories", checkOK, file + ", " + runtime + ", " + state}
}

// checkShared reports a directory a daemon holds that this invocation does
// not expect, and whether it found one. A daemon that answered at this
// runtime directory while holding another state directory is another
// configuration's, or this one's started with another state directory;
// with none answering and no socket there, a daemon holding this state
// directory shares it, or runs with another runtime directory.
func checkShared(ctx context.Context, v *viper.Viper, st daemon.StatusResult, reached bool) (check, bool) {
	runtime, err := runtimeDir(v)
	if err != nil {
		return check{}, false
	}
	state, err := stateDir(v)
	if err != nil {
		return check{}, false
	}
	if reached {
		if st.StateDir == "" || sameDirectory(st.StateDir, state) {
			return check{}, false
		}
		return check{"state directory", checkFail, "the daemon at runtime directory " + reduced(runtime) +
			" was started with the state directory " + reduced(st.StateDir) + ", not " + reduced(state) +
			", the one this invocation resolves; either another configuration shares this runtime directory, so give " +
			"each daemon's configuration file its own runtime-dir, or this configuration's daemon was started with " +
			"another XDG_STATE_HOME, CLAUDE_NOTIFY_STATE_DIR, --state-dir or working directory than this invocation " +
			"has, so set state-dir in its configuration file as an absolute path and leave CLAUDE_NOTIFY_STATE_DIR " +
			"and the daemon's --state-dir unset"}, true
	}
	const name = "shared directory"
	if _, statErr := os.Lstat(control.SocketPath(runtime)); !errors.Is(statErr, fs.ErrNotExist) {
		// A daemon may be there, only not answering.
		return check{}, false
	}
	held, err := registry.InUse(state)
	if err != nil {
		slog.DebugContext(ctx, "testing the state directory's lock", slog.Any("error", err))
		return check{}, false
	}
	if !held {
		return check{}, false
	}
	return check{name, checkFail, "a daemon holds the state directory " + reduced(state) + ", but not at this " +
		"configuration's runtime directory " + reduced(runtime) + "; another configuration shares this state directory, " +
		"or its daemon runs with another runtime directory: give each daemon's configuration file its own state-dir " +
		"and runtime-dir"}, true
}

// sameDirectory reports whether a and b name one directory: the same file
// when both exist, else the same absolute path.
func sameDirectory(a, b string) bool {
	ai, aErr := os.Stat(a)
	bi, bErr := os.Stat(b)
	if aErr == nil && bErr == nil {
		return os.SameFile(ai, bi)
	}
	return absolute(a) == absolute(b)
}

// absolute is dir made absolute against the working directory, or dir
// cleaned when it cannot be.
func absolute(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return filepath.Clean(dir)
}

// ownSession is the id of the session doctor runs in, when it runs in one
// whose id is valid; else empty.
func ownSession() string {
	if id := os.Getenv(envSessionID); session.ValidID(id) {
		return id
	}
	return ""
}

// unseen reports whether doctor runs in the session own, which its own
// live listing shows and the daemon's listing, l, does not.
func unseen(l daemon.LiveStatus, own string, ownLive []session.Live) bool {
	if own == "" || !l.Asked || l.Listed {
		return false
	}
	return slices.ContainsFunc(ownLive, func(s session.Live) bool { return s.SessionID == own })
}
