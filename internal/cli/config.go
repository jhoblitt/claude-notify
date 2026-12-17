package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

const appDir = "claude-notify"

// maxChars caps delivery.max-chars: the harness cuts hook context off just
// above 9,000 characters.
const maxChars = 9000

// maxResolveTimeout caps resolve-timeout below the control server's 10 s
// connection deadline, so a binding command's reply is never cut off after
// the binding was stored.
const maxResolveTimeout = 9 * time.Second

// minEndConfirm is the floor for delivery.end-confirm: a session must be
// seen idle for longer than a hook command may run, so a Stop on its way is
// not overtaken (deliver.Options.EndConfirm).
const minEndConfirm = hookDeadline

var (
	// errNoRuntimeDir reports that no directory for the control socket is
	// known. There is deliberately no fallback to a shared directory.
	errNoRuntimeDir = errors.New("XDG_RUNTIME_DIR is not set and no --runtime-dir was given")
	// errInvalidConfig reports a configuration value that cannot be used.
	errInvalidConfig = errors.New("invalid configuration")
)

// config is everything the commands read from viper, checked.
type config struct {
	Daemon   daemon.Config
	Policy   policy.Config
	Delivery deliver.Options
	StateDir string
	// Infer turns owner inference from the sessions' transcripts on.
	Infer bool
	// Hosts is the hosts block; nil without one.
	Hosts []hostSettings
}

// durationKey, intKey: a configuration key and the field it fills.
type durationKey struct {
	key string
	dst *time.Duration
}

type intKey struct {
	key string
	dst *int
}

// keys lists every key c is read from, pointing into c.
func (c *config) keys() ([]durationKey, []intKey) {
	d, p, o := &c.Daemon, &c.Policy.Budgets, &c.Delivery
	return []durationKey{
		{"interval", &d.Interval},
		{"sweep-timeout", &d.SweepTimeout},
		{"resolve-timeout", &d.ResolveTimeout},
		{"tick-interval", &d.TickInterval},
		{"grace", &d.Grace},
		{"fewer-checks-wait", &d.FewerChecksWait},
		{"fast-ci-window", &d.FastCIWindow},
		{"running-bound", &d.RunningBound},
		{"slow-ci", &d.SlowCI},
		{"infer-every", &d.InferEvery},
		{"budgets.exempt-window", &p.ExemptWindow},
		{"delivery.idle-deadline", &o.IdleDeadline},
		{"delivery.retry-gap", &o.RetryGap},
		{"delivery.end-confirm", &o.EndConfirm},
		{"delivery.start-grace", &o.StartGrace},
		{"delivery.ack-deadline", &o.AckDeadline},
		{"delivery.status-interval", &o.StatusInterval},
		{"delivery.send-timeout", &o.SendTimeout},
		{"delivery.list-timeout", &o.ListTimeout},
	}, []intKey{
		{"content-window", &d.ContentWindow},
		{"budget-floor", &d.BudgetFloor},
		{"max-inferred-per-session", &d.MaxInferredPerSession},
		{"budgets.thread-per-hour", &p.ThreadPerHour},
		{"budgets.session-per-hour", &p.SessionPerHour},
		{"budgets.session-per-day", &p.SessionPerDay},
		{"delivery.max-chars", &o.MaxChars},
	}
}

func defaultConfig() config {
	return config{
		Daemon:   daemon.Defaults(),
		Policy:   policy.Config{Budgets: policy.DefaultBudgets(), WakeAssociations: github.Declaration().DefaultWake},
		Delivery: deliver.DefaultOptions(),
		Infer:    true,
	}
}

// setDefaults registers every key with its starting value, so viper resolves
// each from the environment and the file as well.
func setDefaults(v *viper.Viper) {
	c := defaultConfig()
	durations, ints := c.keys()
	for _, k := range durations {
		v.SetDefault(k.key, k.dst.String())
	}
	for _, k := range ints {
		v.SetDefault(k.key, strconv.Itoa(*k.dst))
	}
	for _, k := range []string{"trusted-repos", "wake-logins", "bot-logins"} {
		v.SetDefault(k, []string{})
	}
	v.SetDefault("infer", strconv.FormatBool(c.Infer))
	v.SetDefault("wake-associations", c.Policy.WakeAssociations)
	v.SetDefault("state-dir", "")
	v.SetDefault("runtime-dir", "")
}

// loadConfig reads the configuration from v and rejects any value the
// daemon could not run with, and any the packages would silently replace
// with their default. Every value is
// parsed strictly, so a typo is an error rather than a silent zero. The
// hosts block's providers must be in reg.
func loadConfig(v *viper.Viper, reg *forge.Registry) (config, error) {
	c := defaultConfig()
	durations, ints := c.keys()
	var errs []error
	for _, k := range durations {
		s := v.GetString(k.key)
		d, err := time.ParseDuration(s)
		if err != nil {
			errs = append(errs, fmt.Errorf("%w: %s %q is not a duration", errInvalidConfig, k.key, s))
			continue
		}
		*k.dst = d
	}
	for _, k := range ints {
		s := v.GetString(k.key)
		n, err := strconv.Atoi(s)
		if err != nil {
			errs = append(errs, fmt.Errorf("%w: %s %q is not a whole number", errInvalidConfig, k.key, s))
			continue
		}
		*k.dst = n
	}
	if infer, err := strconv.ParseBool(v.GetString("infer")); err == nil {
		c.Infer, c.Daemon.InferOff = infer, !infer
	} else {
		errs = append(errs, fmt.Errorf("%w: infer %q is not true or false", errInvalidConfig, v.GetString("infer")))
	}
	if assocs, err := policy.ParseWakeList(github.Declaration(), v.GetStringSlice("wake-associations")); err == nil {
		c.Policy.WakeAssociations = assocs
	} else {
		errs = append(errs, fmt.Errorf("%w: wake-associations: %w", errInvalidConfig, err))
	}
	c.Policy.TrustedRepos = v.GetStringSlice("trusted-repos")
	c.Policy.WakeLogins = v.GetStringSlice("wake-logins")
	c.Policy.BotLogins = v.GetStringSlice("bot-logins")
	if hosts, err := loadHosts(v, reg); err == nil {
		c.Hosts = hosts
	} else {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return config{}, err
	}
	errs = append(errs, c.Policy.Budgets.Validate(), positiveBudgets(c.Policy.Budgets),
		c.Daemon.Validate(), validDelivery(c.Delivery), validLists(c.Policy))
	if c.Daemon.ResolveTimeout > maxResolveTimeout {
		errs = append(errs, fmt.Errorf("%w: resolve-timeout %v is more than %v, and the control connection would cut the reply",
			errInvalidConfig, c.Daemon.ResolveTimeout, maxResolveTimeout))
	}
	if err := errors.Join(errs...); err != nil {
		return config{}, err
	}
	dir, err := stateDir(v)
	if err != nil {
		return config{}, err
	}
	c.StateDir = dir
	return c, nil
}

// positiveBudgets rejects a zero budget, which the policy would replace
// with its default unannounced; Budgets.Validate rejects a negative one.
func positiveBudgets(b policy.Budgets) error {
	var errs []error
	for _, f := range []struct {
		key  string
		zero bool
	}{
		{"budgets.thread-per-hour", b.ThreadPerHour == 0},
		{"budgets.session-per-hour", b.SessionPerHour == 0},
		{"budgets.session-per-day", b.SessionPerDay == 0},
		{"budgets.exempt-window", b.ExemptWindow == 0},
	} {
		if f.zero {
			errs = append(errs, fmt.Errorf("%w: %s must be more than zero", errInvalidConfig, f.key))
		}
	}
	return errors.Join(errs...)
}

// validDelivery rejects zero and negative delivery values, which the
// deliverer would replace with its defaults unannounced, a digest longer
// than the harness keeps, and an end-confirm wait a hook could outlast.
func validDelivery(o deliver.Options) error {
	var errs []error
	if o.MaxChars < 1 || o.MaxChars > maxChars {
		errs = append(errs, fmt.Errorf("%w: delivery.max-chars %d is not in 1..%d", errInvalidConfig, o.MaxChars, maxChars))
	}
	for _, f := range []struct {
		key string
		d   time.Duration
	}{
		{"delivery.idle-deadline", o.IdleDeadline},
		{"delivery.retry-gap", o.RetryGap},
		{"delivery.start-grace", o.StartGrace},
		{"delivery.ack-deadline", o.AckDeadline},
		{"delivery.status-interval", o.StatusInterval},
		{"delivery.send-timeout", o.SendTimeout},
		{"delivery.list-timeout", o.ListTimeout},
	} {
		if f.d <= 0 {
			errs = append(errs, fmt.Errorf("%w: %s %v is not positive", errInvalidConfig, f.key, f.d))
		}
	}
	if o.EndConfirm <= minEndConfirm {
		errs = append(errs, fmt.Errorf("%w: delivery.end-confirm %v must exceed the hook deadline %v",
			errInvalidConfig, o.EndConfirm, minEndConfirm))
	}
	return errors.Join(errs...)
}

// validLists rejects a listed repository or login that could never match
// one GitHub names.
func validLists(c policy.Config) error {
	var errs []error
	for _, r := range c.TrustedRepos {
		owner, name, hasName := strings.Cut(r, "/")
		if !github.ValidOwner(owner) || (hasName && !github.ValidRepoName(name)) {
			errs = append(errs, fmt.Errorf("%w: trusted-repos entry %q is not an owner or owner/name", errInvalidConfig, r))
		}
	}
	for _, l := range []struct {
		key    string
		logins []string
	}{{"wake-logins", c.WakeLogins}, {"bot-logins", c.BotLogins}} {
		for _, login := range l.logins {
			if !github.ValidLogin(login) {
				errs = append(errs, fmt.Errorf("%w: %s entry %q is not a GitHub login", errInvalidConfig, l.key, login))
			}
		}
	}
	return errors.Join(errs...)
}

// checkFileKeys fails on a key in the config file at name that no setting
// reads, so a misspelled key is not silently ignored. A known section left
// null, its children all commented out, is accepted; viper does not list a
// section written as an empty map at all. Every key under hosts is left to
// loadHosts, which reads that block itself.
func checkFileKeys(name string) error {
	file := viper.New()
	file.SetConfigFile(name)
	if err := file.ReadInConfig(); err != nil {
		return fmt.Errorf("reading config %s: %w", name, err)
	}
	known := viper.New()
	setDefaults(known)
	keys := append(known.AllKeys(), "log-level", "log-format")
	var errs []error
	section := func(k string) bool {
		return slices.ContainsFunc(keys, func(known string) bool { return strings.HasPrefix(known, k+".") })
	}
	for _, k := range file.AllKeys() {
		if k == "hosts" || strings.HasPrefix(k, "hosts.") {
			continue
		}
		if !slices.Contains(keys, k) && (!section(k) || file.Get(k) != nil) {
			errs = append(errs, fmt.Errorf("%w: unknown key %q in %s", errInvalidConfig, k, name))
		}
	}
	return errors.Join(errs...)
}

// configFile returns the config file to read: the one --config names, which
// must exist, else $XDG_CONFIG_HOME/claude-notify/config.yaml when it exists.
func configFile(v *viper.Viper) (string, error) {
	if name := v.GetString("config"); name != "" {
		return name, nil
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", nil //nolint:nilerr // with no home there is no default file to read
		}
		base = filepath.Join(home, ".config")
	}
	name := filepath.Join(base, appDir, "config.yaml")
	_, err := os.Stat(name) //nolint:gosec // the config file in the user's own XDG config directory
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("checking config file %s: %w", name, err)
	}
	return name, nil
}

// stateDir is state-dir, else $XDG_STATE_HOME/claude-notify, else
// ~/.local/state/claude-notify.
func stateDir(v *viper.Viper) (string, error) {
	if dir := v.GetString("state-dir"); dir != "" {
		return dir, nil
	}
	if base := os.Getenv("XDG_STATE_HOME"); base != "" {
		return filepath.Join(base, appDir), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the state directory: %w", err)
	}
	return filepath.Join(home, ".local", "state", appDir), nil
}

// socketPath is the control socket under runtime-dir, else under
// $XDG_RUNTIME_DIR; with neither it is an error.
func socketPath(v *viper.Viper) (string, error) {
	dir := v.GetString("runtime-dir")
	if dir == "" {
		dir = os.Getenv("XDG_RUNTIME_DIR")
	}
	if dir == "" {
		return "", errNoRuntimeDir
	}
	return control.SocketPath(dir), nil
}

// settingsFile is the Claude Code settings file doctor checks: --settings,
// else settings.json in $CLAUDE_CONFIG_DIR, else in ~/.claude.
func settingsFile(v *viper.Viper) (string, error) {
	if name := v.GetString("settings"); name != "" {
		return name, nil
	}
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "settings.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the Claude Code settings file: %w", err)
	}
	return filepath.Join(home, ".claude", "settings.json"), nil
}
