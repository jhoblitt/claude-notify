package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/lookup"
	"github.com/jhoblitt/claude-notify/internal/monitor"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// httpTimeout bounds one request to a host.
const httpTimeout = 30 * time.Second

func newDaemonCmd(v *viper.Viper, e edges) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Sweep bound threads and deliver to their sessions until interrupted",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(v, e.providerRegistry())
			if err != nil {
				return err
			}
			if _, table := e.hosts(cfg.Hosts); len(table) == 0 {
				return noHost(v)
			}
			path, err := socketPath(v)
			if err != nil {
				return err
			}
			return runDaemon(cmd.Context(), e, cfg, path)
		},
	}
	cmd.Flags().String("state-dir", "", "directory holding bindings and state (default $XDG_STATE_HOME/claude-notify)")
	return cmd
}

// runDaemon takes the control socket before anything else, so a second
// daemon is refused before it writes; then reads each host's account, opens
// the registry, wires the parts and runs until ctx ends.
func runDaemon(ctx context.Context, e edges, cfg config, socket string) (err error) {
	l, err := control.Listen(ctx, socket)
	if err != nil {
		return err
	}
	// Run closes the listener once it serves; until then a failure must.
	serving := false
	defer func() {
		if !serving {
			err = errors.Join(err, l.Close())
		}
	}()

	reg, table := e.hosts(cfg.Hosts)
	hosts, unread, err := daemonHosts(ctx, e, reg, table, cfg)
	if ctx.Err() != nil {
		// Interrupted while starting: a stop, not a failure.
		return nil
	}
	if err != nil {
		return err
	}
	for _, u := range unread {
		slog.ErrorContext(ctx, "host unavailable; its threads are not read until its account can be read",
			slog.String("host", u.host), forge.Classify(u.err).Attr())
	}
	// The legacy host's login, empty when it was not read; Reduce would
	// name an empty login.
	login := ""
	for _, h := range hosts {
		if h.Legacy && h.Account != "" {
			login = reduced(h.Account)
		}
	}
	store, rec, err := registry.Open(cfg.StateDir)
	if err != nil {
		return fmt.Errorf("opening the registry in %s: %w", cfg.StateDir, err)
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	if rec.Migrated {
		slog.InfoContext(ctx, "state files converted from JSON to YAML; the JSON files are kept with the suffix .migrated",
			slog.String("state_dir", cfg.StateDir))
	}
	if rec.SetAside {
		slog.WarnContext(ctx, "state files in JSON beside the YAML ones were moved aside unread",
			slog.String("state_dir", cfg.StateDir))
	}
	switch rec.Events {
	case registry.EventsRemoved:
		slog.WarnContext(ctx, "events.yaml in the state directory did not load and was removed; reads start without it",
			slog.String("state_dir", cfg.StateDir))
	case registry.EventsLeft:
		slog.WarnContext(ctx, "events.yaml in the state directory is not a regular file of yours, or could not be "+
			"read or removed; it is not used and was left as it is", slog.String("state_dir", cfg.StateDir))
	}
	pol := policy.New(policyHosts(reg, table, cfg), cfg.Policy.Budgets, daemon.GitCommitFinder{})
	for _, h := range hosts {
		if !h.Unavailable {
			pol.SetViewer(h.Name, h.Account)
		}
	}
	// Beside the control socket, in the directory Listen made the user's
	// own: the file holds the sessions' socket tokens.
	dir := session.OpenDirectory(filepath.Join(filepath.Dir(socket), session.RegistrationsFile), slog.Default())
	lister := dir.ListedThrough(deliver.LiveLister{Run: e.run}, time.Now)
	infer := inferLookup(cfg)
	// One log, so a monitor sees what the deliverer does beside the sweep.
	events := monitor.New(time.Now, monitor.Options{})
	dl := deliver.New(deliver.Deps{
		Sender:   deliver.SocketSender{},
		Lister:   lister,
		Sessions: dir,
		Budget:   pol,
		Trust:    pol,
		Store:    store,
		Authors:  pol,
		Events:   events,
	}, cfg.Delivery)
	d, err := daemon.New(daemon.Deps{
		Hosts:     hosts,
		Store:     store,
		Policy:    pol,
		Deliverer: dl,
		Sessions:  dir,
		Lister:    lister,
		Lookup:    infer,
		Reflog:    daemon.GitReflog{},
		Clock:     daemon.SystemClock{},
		Recovery:  rec,
		Events:    events,
		StateDir:  absolute(cfg.StateDir),
	}, cfg.Daemon)
	if err != nil {
		return err
	}
	attrs := []any{
		slog.String("socket", socket), slog.String("state_dir", cfg.StateDir), slog.String("account", login),
		slog.Bool("infer", infer != nil),
	}
	if slices.ContainsFunc(table, func(h forge.Host) bool { return isLegacy(h.Name) }) {
		attrs = append(attrs, slog.Group(legacyHost, slog.Any("wake", pol.WakeAssociations())))
	}
	slog.InfoContext(ctx, "daemon started", attrs...)
	serving = true
	if err := d.Run(ctx, l); err != nil {
		return err
	}
	slog.InfoContext(ctx, "daemon stopped")
	return nil
}

// inferLookup is the transcript lookup inference reads, over the
// projects directories of the Claude Code configuration the daemon sees;
// nil, so no subscriber is inferred, when inference is off.
func inferLookup(cfg config) daemon.Lookup {
	if !cfg.Infer {
		return nil
	}
	return lookup.New(lookup.Roots())
}

// unread is a host whose account could not be read at start, and why.
type unread struct {
	host string
	err  error
}

// daemonHosts makes the daemon's host for each host in table, as cfg's hosts
// block configures it (newHostConn), and reads its account, in order, each
// read bounded by cfg.Daemon.AccountTimeout, the token included. Each host's
// client is opened through the boundary on first use (boundary.Lazy), so a
// client that cannot be opened fails that read. A host whose account cannot
// be read is passed unavailable, and listed in unread, its error logged at
// debug level. With none read, it fails with an accountError of the first
// host; a provider that is not registered fails it at once.
func daemonHosts(ctx context.Context, e edges, reg *forge.Registry, table []forge.Host, cfg config) (
	[]daemon.Host, []unread, error,
) {
	out := make([]daemon.Host, 0, len(table))
	var failed []unread
	for _, h := range table {
		p, err := hostProvider(reg, h)
		if err != nil {
			return nil, nil, err
		}
		conn := newHostConn(e, p, h, settingsOf(cfg.Hosts, h.Name), cfg.Daemon.Interval, httpTimeout, cfg.Daemon.BudgetFloor, time.Now)
		client := boundary.Lazy(h.Name, p.Declaration(), conn.open, slog.Default())
		dh := daemon.Host{
			Name: h.Name, Provider: p, Reader: client, Legacy: isLegacy(h.Name), Prepare: conn.prepare, Memory: conn.memory,
		}
		if conn.pace != nil {
			dh.Pace = conn.pace
		}
		account, err := readAccount(ctx, client, cfg.Daemon.AccountTimeout)
		switch {
		case err == nil:
			dh.Account = account.Login
		case ctx.Err() != nil:
			return nil, nil, err
		default:
			slog.DebugContext(ctx, "reading a host's account", slog.String("host", h.Name), slog.Any("error", err))
			dh.Unavailable = true
			failed = append(failed, unread{h.Name, err})
		}
		out = append(out, dh)
	}
	if len(failed) > 0 && len(failed) == len(out) {
		return nil, nil, &accountError{host: failed[0].host, err: failed[0].err}
	}
	return out, failed, nil
}

// debugHint ends a sentence that gives a failure's reason in place of its
// error, which the debug log has.
const debugHint = "; --log-level debug shows the cause"

// accountError is the daemon's start failure when no host's account could
// be read. Its text names the first host and the reason of its failure,
// never the error's text, which the host or a token source could have
// shaped; it matches what the error matches.
type accountError struct {
	host string
	err  error
}

func (e *accountError) Error() string {
	return "the account of " + reduced(e.host) + " could not be read (" + forge.Classify(e.err).String() + ")" + debugHint
}

func (e *accountError) Unwrap() error { return e.err }

// policyHosts returns the policy's rules for each host in table, in order:
// each host's from its entry in the hosts block, else its declaration's
// defaults; the legacy host's marked as such.
func policyHosts(reg *forge.Registry, table []forge.Host, cfg config) []policy.Host {
	out := make([]policy.Host, len(table))
	for i, h := range table {
		decl := declarationOf(reg, table, h.Name)
		s := settingsOf(cfg.Hosts, h.Name)
		switch {
		case isLegacy(h.Name):
			wake := s.Wake
			// A table the edges give may hold github.com with no entry.
			if s.Name == "" {
				wake = slices.Clone(decl.DefaultWake)
			}
			out[i] = policy.HostFromConfig(h.Name, h.Web, decl, policy.Config{
				TrustedRepos: s.Trusted, WakeLogins: s.WakeLogins, BotLogins: s.BotLogins, WakeAssociations: wake,
			})
		case s.Name == "":
			out[i] = policy.DefaultHost(h.Name, h.Web, decl)
		default:
			out[i] = policy.Host{
				Name: h.Name, Web: h.Web, Decl: decl, TrustedPaths: s.Trusted, WakeLogins: s.WakeLogins,
				BotLogins: s.BotLogins, WakeList: s.Wake,
			}
		}
	}
	return out
}

func readAccount(ctx context.Context, c forge.Client, timeout time.Duration) (forge.Account, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return c.Account(ctx)
}

var _ daemon.Forge = (*github.Client)(nil)
