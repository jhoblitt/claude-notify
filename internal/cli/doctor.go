package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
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
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/session"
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
	cfg, err := loadConfig(v, e.providerRegistry())
	cfgCheck := check{"config", checkOK, "loaded"}
	hostsKnown := true
	if err != nil {
		cfgCheck = check{"config", checkFail, err.Error()}
		cfg = defaultConfig()
		// The hosts' checks still run when only another key is wrong.
		var hostsErr error
		if cfg.Hosts, hostsErr = loadHosts(v, e.providerRegistry()); hostsErr != nil {
			hostsKnown = false
		}
	}
	reg, hosts := e.hosts(cfg.Hosts)
	if hostsKnown && len(hosts) == 0 {
		cfgCheck = check{"config", checkFail, errors.Join(err, noHost(v)).Error()}
	}
	checks := []check{cfgCheck}
	// hinted is set once a check's detail has said where a failure's cause
	// is, so it is said once.
	hinted := false
	hint := func(c *check, failed bool) {
		if failed && !hinted {
			c.detail += debugHint
			hinted = true
		}
	}
	// The daemon is asked first: the advisories it reads bound on github.com
	// change what that host's token scopes line says.
	own := ownSession()
	socketCheck, budgetCheck, st, reached := checkDaemon(ctx, v, cfg.Daemon.BudgetFloor, own)
	advisories, advisoriesBound := boundAdvisories(st.Hosts)
	for i, h := range hosts {
		token, scopes, failed := checkToken(ctx, e, reg, h, cfg, i == 0, advisoriesBound && isLegacy(h.Name))
		hint(&token, failed)
		checks = append(checks, token, scopes)
	}
	checks = append(checks, socketCheck, checkDirectories(v))
	if shared, ok := checkShared(ctx, v, st, reached); ok {
		checks = append(checks, shared)
	}
	// The budget is the legacy host's: kept when the daemon reads it, or,
	// with no daemon to ask, when the configuration has it read.
	legacy := slices.ContainsFunc(hosts, func(h forge.Host) bool { return isLegacy(h.Name) })
	if reached {
		legacy = readsLegacy(st.Hosts)
	}
	if legacy {
		checks = append(checks, budgetCheck)
	}
	if advisoriesBound {
		checks = append(checks, checkAdvisories(advisories)...)
	}
	for i := range st.Hosts {
		switch h := &st.Hosts[i]; {
		case !h.Available:
			checks = append(checks, check{
				"host " + reduced(h.Host), checkWarn,
				"the daemon has not read its account since " + when(h.Since) + "; its threads are not read",
			})
		case h.Pace > 0:
			checks = append(checks, checkPace(h))
		}
	}
	listingCheck, ownLive, listed := checkListing(ctx, e)
	hint(&listingCheck, !listed)
	daemonListing := check{"daemon's live listing", checkWarn, "not available: the daemon was not reached"}
	switch {
	case reached && unseen(st.Live, own, ownLive):
		daemonListing = check{"daemon's live listing", checkFail, notThisSession}
	case reached:
		daemonListing = checkDaemonListing(st.Live, len(ownLive), listed)
	}
	checks = append(checks, checkHooks(v)...)
	return append(checks, listingCheck, daemonListing)
}

// staticToken is a token already found.
type staticToken string

func (t staticToken) Token(context.Context) (string, error) { return string(t), nil }

// checkToken finds h's token once, from the source cfg configures, and
// reads the account with it, which also gives the token's scopes; both
// within checkTimeout, and both through the boundary. The first host's
// checks are named token and token scopes, any other's after its host. For
// a host other than the legacy host, the token line also names where the
// token came from, never the token, and when the host reports no scopes the
// scopes line guesses at no cause. With advisories set, the scopes line
// judges the scopes a host reports by whether they read security
// advisories. A failed lookup or read is given by its reason, its error
// logged at debug level, and reported as failed.
func checkToken(ctx context.Context, e edges, reg *forge.Registry, h forge.Host, cfg config, first, advisories bool) (
	token, scopes check, failed bool,
) {
	token.name, scopes.name = "token", "token scopes"
	if !first {
		suffix := " (" + reduced(h.Name) + ")"
		token.name, scopes.name = token.name+suffix, scopes.name+suffix
	}
	fail := func(tokenDetail, scopesDetail string) (check, check, bool) {
		token.result, token.detail = checkFail, tokenDetail
		scopes.result, scopes.detail = checkFail, scopesDetail
		return token, scopes, true
	}
	p, err := hostProvider(reg, h)
	if err != nil {
		token.result, token.detail = checkFail, err.Error()
		scopes.result, scopes.detail = checkFail, "no token to check"
		return token, scopes, false
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	conn := newHostConn(e, p, h, settingsOf(cfg.Hosts, h.Name), cfg.Daemon.Interval, checkTimeout, cfg.Daemon.BudgetFloor, time.Now)
	host := slog.String("host", h.Name)
	tok, err := boundary.Token(ctx, p, conn.config, slog.Default())
	if err != nil {
		slog.DebugContext(ctx, "looking up a host's token", host, slog.Any("error", err))
		// Not conn.source: a token pasted as token-env's name would be
		// printed as the variable's name.
		return fail("not found ("+forge.Classify(err).String()+")", "no token to check")
	}
	accountFailed := func(err error) (check, check, bool) {
		slog.DebugContext(ctx, "reading a host's account", host, slog.Any("error", err))
		return fail("found, but the account could not be read ("+forge.Classify(err).String()+")", "no account read")
	}
	hc, err := conn.hostConfig()
	if err != nil {
		return accountFailed(err)
	}
	hc.Token = staticToken(tok)
	client, err := boundary.Open(ctx, p, hc, slog.Default())
	if err != nil {
		return accountFailed(err)
	}
	account, err := client.Account(ctx)
	if err != nil {
		return accountFailed(err)
	}
	legacy := isLegacy(h.Name)
	token.result, token.detail = checkOK, "reads as "+reduced(account.Login)
	if !legacy {
		token.detail += "; token from " + conn.source
	}
	writes := make([]string, len(account.WriteScopes))
	for i, s := range account.WriteScopes {
		writes[i] = reduced(s)
	}
	switch {
	case !account.ScopesKnown:
		scopes.result, scopes.detail = checkWarn, "not available: "+p.Declaration().Title+" reported no scopes"
		if legacy {
			scopes.detail += " (a fine-grained token?)"
		}
	case advisories:
		scopes.result, scopes.detail = advisoryScopes(writes, readsAdvisories(account.Scopes))
	case len(writes) > 0:
		scopes.result, scopes.detail = checkWarn,
			"can write ("+strings.Join(writes, ", ")+"); claude-notify only reads, a read-only token is enough"
	default:
		scopes.result, scopes.detail = checkOK, "read-only"
	}
	return token, scopes, false
}

// checkPace reports the pace of h, a paced host the daemon reads, or the
// hold a 429 set on it while it lasts.
func checkPace(h *daemon.HostStatus) check {
	name := "pace (" + reduced(h.Host) + ")"
	if !h.HeldUntil.IsZero() {
		return check{name, checkWarn, "held back by the host until " + when(h.HeldUntil)}
	}
	return check{name, checkOK, fmt.Sprintf("%d requests a minute", h.Pace)}
}

// checkDaemon asks the daemon for its status, which also carries the
// budget github.com's last detection read reported to it, and whether its
// live listing shows the session own, when own is set; and returns the
// status and whether the daemon answered.
func checkDaemon(ctx context.Context, v *viper.Viper, floor int, own string,
) (socket, budget check, st daemon.StatusResult, reached bool) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	st, err := fetchStatus(ctx, v, daemon.StatusBody{InListing: own})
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
	// EnabledPlugins is where a user-scope plugin install is recorded, as
	// "<plugin>@<marketplace>": true. Its values are left undecoded, so an
	// entry whose value is not a boolean is only not an enabled plugin;
	// enabledPlugins itself being other than an object makes the file not a
	// settings file.
	EnabledPlugins map[string]any `json:"enabledPlugins"`
}

type hookMatcher struct {
	// Matcher names the tools a tool event's hooks run for. It is left
	// undecoded, so one that is not a string makes the file no less a
	// settings file; such a matcher names no tool doctor can vouch for.
	Matcher json.RawMessage `json:"matcher"`
	Hooks   []hookEntry     `json:"hooks"`
}

// everyTool reports whether m's hooks run for every tool: it has no
// matcher, or one of "", "*" and ".*".
func (m hookMatcher) everyTool() bool {
	if len(m.Matcher) == 0 || string(m.Matcher) == "null" {
		return true
	}
	var s string
	return json.Unmarshal(m.Matcher, &s) == nil && (s == "" || s == "*" || s == ".*")
}

type hookEntry struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

// pluginName is the plugin's name in plugins/notify's plugin.json.
// doctor accepts it only from marketplaceName: the name is generic, so the
// same name from another marketplace may be another program's plugin.
const pluginName = "notify"

// marketplaceName is the name in .claude-plugin/marketplace.json, which a
// fork or a mirror that keeps the file keeps too.
const marketplaceName = "claude-notify"

// oldPluginName is the name the plugin had until 0.4.0. doctor still
// recognizes it, to point to how to move to the new name.
const oldPluginName = "thread-notify"

// seeOldName ends a line about the plugin's old name: the reference's
// section on moving to the new name.
const seeOldName = ` (see "The plugin's old name" in the reference)`

// foreignPlugin is the line for a settings file that enables a plugin named
// pluginName from another marketplace than marketplaceName, and not from
// that one. It names no marketplace: whoever owns one chooses its name.
const foreignPlugin = `a plugin named "` + pluginName + `" is enabled in %s from a marketplace other than "` +
	marketplaceName + `"; doctor cannot tell whether it is this program's plugin`

// enabledPlugins reports what plugins, a settings file's enabledPlugins,
// enables: the plugin from marketplaceName (current), a plugin of its name
// from any other marketplace (foreign), and the plugin under its old name
// from any marketplace (old).
func enabledPlugins(plugins map[string]any) (current, foreign, old bool) {
	for key, on := range plugins {
		name, marketplace, ok := strings.Cut(key, "@")
		switch {
		case !ok || on != true:
		case name == oldPluginName:
			old = true
		case name == pluginName && marketplace == marketplaceName:
			current = true
		case name == pluginName:
			foreign = true
		}
	}
	return current, foreign, old
}

// postToolUseEvent is the optional fourth hook's name in a settings file.
const postToolUseEvent = "PostToolUse"

// addPostToolUse ends the warning for a settings file with the three context
// hooks and not the fourth.
const addPostToolUse = ", but not PostToolUse: without it, a pull request is bound to the session that created " +
	"it only when that session's own `gh pr create` printed it, and a merge request never is; add " +
	"`" + postToolUseCommand + "` under PostToolUse, with no matcher and \"async\": true"

// postToolUseCommand is the fourth hook's command, its output discarded, so
// a binary that predates the subcommand prints its help to no one.
const postToolUseCommand = "claude-notify hook post-tool-use >/dev/null 2>&1 || exit 0"

// narrowPostToolUse ends the warning for a settings file whose PostToolUse
// hook runs only for the tools a matcher names.
const narrowPostToolUse = ", but PostToolUse runs `claude-notify hook post-tool-use` only for the tools its " +
	"matcher names, so a thread another tool creates is missed; remove the matcher"

// readsOneFile ends a warning about what the settings file lacks: doctor
// reads only that file.
const readsOneFile = "doctor reads only this file, so hooks from a plugin enabled elsewhere " +
	"or from another settings file are not seen"

// checkHooks reports whether the settings file runs the three hook
// commands, and the optional fourth, enables the plugin that runs them,
// under its name or its old one, or both; and, on a line of its own, a
// plugin of the same name from another marketplace, which counts as none
// when the plugin itself is not enabled there. It only reads the file, and
// claims nothing about any other.
func checkHooks(v *viper.Viper) []check {
	name, err := settingsFile(v)
	if err != nil {
		return []check{{"hooks", checkFail, err.Error()}}
	}
	data, err := os.ReadFile(name) //nolint:gosec // the settings file the person pointed doctor at
	switch {
	case errors.Is(err, fs.ErrNotExist) && v.GetString("settings") == "":
		return []check{{"hooks", checkWarn, "no file " + name + "; " + readsOneFile}}
	case err != nil:
		return []check{{"hooks", checkFail, "cannot read " + name + ": " + err.Error()}}
	}
	var doc settingsDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return []check{{"hooks", checkFail, name + " is not a settings file: " + err.Error()}}
	}
	current, foreign, old := enabledPlugins(doc.EnabledPlugins)
	checks := []check{hooksInFile(name, doc, current, old)}
	if foreign && !current {
		checks = append(checks, check{"hooks", checkWarn, fmt.Sprintf(foreignPlugin, name)})
	}
	return checks
}

// hooksInFile is the hooks line for doc, the settings file at name, with
// the plugin enabled there under its name when current and its old one
// when old.
func hooksInFile(name string, doc settingsDoc, current, old bool) check {
	runs := func(event, sub string, everyTool bool) bool {
		return slices.ContainsFunc(doc.Hooks[event], func(m hookMatcher) bool {
			return (!everyTool || m.everyTool()) && slices.ContainsFunc(m.Hooks, func(h hookEntry) bool {
				return h.Type == "command" && runsHook(h.Command, sub)
			})
		})
	}
	var present, missing []string
	for _, ev := range harnessEvents {
		if runs(ev.name, ev.sub, false) {
			present = append(present, ev.name)
		} else {
			missing = append(missing, ev.name)
		}
	}
	fourth := runs(postToolUseEvent, postToolUse, false)
	all := "all three"
	if fourth {
		all = "all four"
	}
	plugin, enabled := current || old, `the plugin "`+pluginName+`"`
	if !current {
		enabled = `the plugin, under its old name "` + oldPluginName + `",`
	}
	switch {
	case current && old:
		return check{"hooks", checkWarn, "the plugin is enabled in " + name + ` under both its names, "` + pluginName +
			`" and "` + oldPluginName + `", so every hook runs twice` + seeOldName}
	case plugin && len(missing) == 0:
		return check{"hooks", checkWarn, all + " are in " + name + " and " + enabled + " is enabled there, " +
			"so every hook runs twice; remove the hooks or the plugin"}
	case plugin && (len(present) > 0 || fourth):
		if fourth {
			present = append(present, postToolUseEvent)
		}
		return check{"hooks", checkWarn, strings.Join(present, ", ") + " in " + name +
			" and " + enabled + " is enabled there, so those run twice; remove them or the plugin"}
	case old:
		return check{"hooks", checkWarn, "the plugin is enabled in " + name + ` under its old name, "` + oldPluginName +
			`"; it is now named "` + pluginName + `"` + seeOldName}
	case plugin:
		return check{"hooks", checkOK, enabled + " is enabled in " + name}
	case len(missing) == 0 && fourth && !runs(postToolUseEvent, postToolUse, true):
		return check{"hooks", checkWarn, "all four present in " + name + narrowPostToolUse}
	case len(missing) == 0 && fourth:
		return check{"hooks", checkOK, "all four present in " + name}
	case len(missing) == 0:
		return check{"hooks", checkWarn, "all three present in " + name + addPostToolUse}
	case len(present) == 0:
		return check{"hooks", checkWarn, "none of the three in " + name +
			` and the plugin "` + pluginName + `" is not enabled in it; ` + readsOneFile}
	}
	return check{"hooks", checkFail, "missing from " + name + ": " + strings.Join(missing, ", ")}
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
// own environment, and returns the sessions it shows and whether it could
// be read.
func checkListing(ctx context.Context, e edges) (c check, live []session.Live, read bool) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	live, err := deliver.LiveLister{Run: e.run}.Live(ctx)
	if err != nil {
		slog.DebugContext(ctx, "reading the live listing", slog.Any("error", err))
		return check{"live listing", checkFail, "not read (" + session.ListingFailure(err) + ")"}, nil, false
	}
	return check{"live listing", checkOK, fmt.Sprintf("parsed, %d live sessions", len(live))}, live, true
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
