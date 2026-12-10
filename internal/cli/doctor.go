package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Check results doctor reports.
const (
	checkOK   = "ok"
	checkWarn = "warn"
	checkFail = "fail"
)

var errChecksFailed = errors.New("doctor: some checks failed")

// checkTimeout bounds each check that reaches outside the process.
const checkTimeout = 10 * time.Second

// check is one line of doctor's report.
type check struct {
	name, result, detail string
}

// harnessEvents pairs each hook's name in a settings file with the hook
// subcommand it must run.
var harnessEvents = []struct{ name, sub string }{
	{"SessionStart", deliver.EventSessionStart},
	{"UserPromptSubmit", deliver.EventPrompt},
	{"Stop", deliver.EventStop},
}

func newDoctorCmd(v *viper.Viper, e edges) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check the token, the budget, the daemon, the hooks and the live listing",
		Long: "Check the token, the budget, the daemon, the hooks and the live listing, both as this shell " +
			"and as the daemon reads it. " +
			"Each check prints one line, ok, warn or fail; doctor exits non-zero if any failed. " +
			"It makes only reads and never edits the settings file.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			checks := runDoctor(cmd.Context(), v, e)
			failed := false
			for _, c := range checks {
				fmt.Fprintf(cmd.OutOrStdout(), "%-4s %s: %s\n", c.result, c.name, c.detail)
				failed = failed || c.result == checkFail
			}
			if failed {
				return errChecksFailed
			}
			return nil
		},
	}
	cmd.Flags().String("settings", "", "Claude Code settings file to check for the hooks "+
		"(default settings.json in $CLAUDE_CONFIG_DIR, else in ~/.claude)")
	return cmd
}

func runDoctor(ctx context.Context, v *viper.Viper, e edges) []check {
	cfg, err := loadConfig(v)
	cfgCheck := check{"config", checkOK, "loaded"}
	if err != nil {
		cfgCheck = check{"config", checkFail, err.Error()}
		cfg = defaultConfig()
	}
	tokenCheck, scopeCheck := checkToken(ctx, e)
	socketCheck, budgetCheck, st, reached := checkDaemon(ctx, v, cfg.Daemon.BudgetFloor)
	listingCheck, own, listed := checkListing(ctx, e)
	daemonListing := check{"daemon's live listing", checkWarn, "not available: the daemon was not reached"}
	if reached {
		daemonListing = checkDaemonListing(st.Live, own, listed)
	}
	return []check{
		cfgCheck,
		tokenCheck,
		scopeCheck,
		socketCheck,
		budgetCheck,
		checkHooks(v),
		listingCheck,
		daemonListing,
	}
}

// staticToken is a token already found.
type staticToken string

func (t staticToken) Token(context.Context) (string, error) { return string(t), nil }

// checkToken finds the token once and reads the account with it, which
// also gives the token's scopes; both within checkTimeout.
func checkToken(ctx context.Context, e edges) (token, scopes check) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	tok, err := forge.GHTokenSource(e.run).Token(ctx)
	if err != nil {
		return check{"token", checkFail, err.Error()},
			check{"token scopes", checkFail, "no token to check"}
	}
	fc := forge.NewClient(&http.Client{Timeout: checkTimeout}, e.githubAPI, staticToken(tok))
	viewer, err := fc.Viewer(ctx)
	if err != nil {
		return check{"token", checkFail, "found, but " + err.Error()},
			check{"token scopes", checkFail, "no account read"}
	}
	token = check{"token", checkOK, "reads as " + reduced(viewer.Login)}
	switch writes := writeScopes(viewer.Scopes); {
	case !viewer.ScopesKnown:
		scopes = check{"token scopes", checkWarn, "not available: GitHub reported no scopes (a fine-grained token?)"}
	case len(writes) > 0:
		scopes = check{
			"token scopes", checkWarn,
			"can write (" + strings.Join(writes, ", ") + "); claude-notify only reads, a read-only token is enough",
		}
	default:
		scopes = check{"token scopes", checkOK, "read-only"}
	}
	return token, scopes
}

// writeScopes returns, reduced, the scopes that grant more than reading.
func writeScopes(scopes []string) []string {
	var out []string
	for _, s := range scopes {
		if !strings.HasPrefix(s, "read:") && s != "user:email" {
			out = append(out, reduced(s))
		}
	}
	return out
}

// checkDaemon asks the daemon for its status, which also carries the
// GraphQL budget GitHub last reported to it, and returns the status and
// whether the daemon answered.
func checkDaemon(ctx context.Context, v *viper.Viper, floor int,
) (socket, budget check, st daemon.StatusResult, reached bool) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	st, err := fetchStatus(ctx, v, daemon.StatusBody{})
	if err != nil {
		return check{"control socket", checkFail, err.Error()},
			check{"budget", checkWarn, "not available: the daemon was not reached"}, st, false
	}
	socket = check{"control socket", checkOK, "the daemon answered"}
	sw := st.Sweep
	switch {
	case sw.BudgetResetAt.IsZero():
		budget = check{"budget", checkWarn, "not read yet: no sweep has read a bound thread"}
	case sw.BudgetRemaining < floor:
		budget = check{"budget", checkWarn, fmt.Sprintf("%d remaining, below the floor of %d, until %s",
			sw.BudgetRemaining, floor, when(sw.BudgetResetAt))}
	default:
		budget = check{"budget", checkOK, fmt.Sprintf("%d remaining, resets %s", sw.BudgetRemaining, when(sw.BudgetResetAt))}
	}
	return socket, budget, st, true
}

// settingsDoc is the part of a Claude Code settings file doctor reads.
type settingsDoc struct {
	Hooks map[string][]hookMatcher `json:"hooks"`
}

type hookMatcher struct {
	Hooks []hookEntry `json:"hooks"`
}

type hookEntry struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

// checkHooks reports which of the three hook commands the settings file
// lacks. It only reads the file.
func checkHooks(v *viper.Viper) check {
	name, err := settingsFile(v)
	if err != nil {
		return check{"hooks", checkFail, err.Error()}
	}
	data, err := os.ReadFile(name) //nolint:gosec // the settings file the person pointed doctor at
	if err != nil {
		return check{"hooks", checkFail, "cannot read " + name + ": " + err.Error()}
	}
	var doc settingsDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return check{"hooks", checkFail, name + " is not a settings file: " + err.Error()}
	}
	var missing []string
	for _, ev := range harnessEvents {
		found := slices.ContainsFunc(doc.Hooks[ev.name], func(m hookMatcher) bool {
			return slices.ContainsFunc(m.Hooks, func(h hookEntry) bool {
				return h.Type == "command" && runsHook(h.Command, ev.sub)
			})
		})
		if !found {
			missing = append(missing, ev.name)
		}
	}
	if len(missing) > 0 {
		return check{"hooks", checkFail, "missing from " + name + ": " + strings.Join(missing, ", ")}
	}
	return check{"hooks", checkOK, "all three present in " + name}
}

// runsHook reports whether command runs `claude-notify hook <sub>`: a
// word naming the program by any path, followed by hook and sub, whatever
// comes before or after.
func runsHook(command, sub string) bool {
	f := strings.Fields(command)
	for i := 0; i+2 < len(f); i++ {
		if filepath.Base(f[i]) == "claude-notify" && f[i+1] == "hook" && f[i+2] == sub {
			return true
		}
	}
	return false
}

// checkListing reads the live listing as the deliverer does, in doctor's
// own environment, and returns how many sessions it shows and whether it
// could be read.
func checkListing(ctx context.Context, e edges) (c check, sessions int, read bool) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	live, err := deliver.LiveLister{Run: e.run}.Live(ctx)
	if err != nil {
		return check{"live listing", checkFail, err.Error()}, 0, false
	}
	return check{"live listing", checkOK, fmt.Sprintf("parsed, %d live sessions", len(live))}, len(live), true
}

// sameEnvironment is the remedy for a daemon whose live listing differs
// from the sessions'.
const sameEnvironment = "run the daemon with the CLAUDE_CONFIG_DIR your sessions use and with claude on its PATH"

// checkDaemonListing compares the daemon's own live listing with doctor's:
// a daemon that sees no session while doctor sees some writes no socket
// digest at all.
func checkDaemonListing(l daemon.LiveStatus, own int, ownRead bool) check {
	const name = "daemon's live listing"
	switch {
	case ownRead && own > 0 && (!l.Read || l.Interactive == 0):
		seen := "sees no live sessions"
		if !l.Read {
			seen = "could not read its live listing"
		}
		return check{name, checkFail, fmt.Sprintf("the daemon %s while this shell sees %d; %s", seen, own, sameEnvironment)}
	case !l.Read:
		return check{name, checkWarn, "the daemon could not read its live listing; " + sameEnvironment}
	case len(l.Missing) > 0:
		names := make([]string, len(l.Missing))
		for i, id := range l.Missing {
			names[i] = reduced(id)
		}
		return check{name, checkWarn, fmt.Sprintf("%d registered sessions with bindings are not in it, "+
			"so no socket digest reaches them: %s", len(l.Missing), strings.Join(names, ", "))}
	}
	return check{name, checkOK, fmt.Sprintf("the daemon sees %d interactive sessions", l.Interactive)}
}
