package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
	"github.com/jhoblitt/claude-notify/internal/session"
)

// httpTimeout bounds one request to GitHub.
const httpTimeout = 30 * time.Second

// accountTimeout bounds the account read at start, the token included.
const accountTimeout = 30 * time.Second

func newDaemonCmd(v *viper.Viper, e edges) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Sweep bound threads and deliver to their sessions until interrupted",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(v)
			if err != nil {
				return err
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

	reg, table := e.hosts()
	hosts, unread, err := daemonHosts(ctx, e, reg, table)
	if ctx.Err() != nil {
		// Interrupted while starting: a stop, not a failure.
		return nil
	}
	if err != nil {
		return err
	}
	for _, u := range unread {
		slog.ErrorContext(ctx, "host unavailable; its threads are not read until its account can be read",
			slog.String("host", u.host), slog.Any("error", u.err))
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
	lister := deliver.LiveLister{Run: e.run}
	pol := policy.New(policyHosts(reg, table, cfg.Policy), cfg.Policy.Budgets, daemon.GitCommitFinder{})
	for _, h := range hosts {
		if !h.Unavailable {
			pol.SetViewer(h.Name, h.Account)
		}
	}
	dir := session.NewDirectory()
	infer := inferLookup(cfg)
	dl := deliver.New(deliver.Deps{
		Sender:   deliver.SocketSender{},
		Lister:   lister,
		Sessions: dir,
		Budget:   pol,
		Trust:    pol,
		Store:    store,
		Authors:  pol,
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
	}, cfg.Daemon)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "daemon started", slog.String("socket", socket),
		slog.String("state_dir", cfg.StateDir), slog.String("account", login),
		slog.Bool("infer", infer != nil), slog.Any("wake_associations", pol.WakeAssociations()))
	serving = true
	if err := d.Run(ctx, l); err != nil {
		return err
	}
	slog.InfoContext(ctx, "daemon stopped")
	return nil
}

// inferLookup is the transcript lookup owner inference reads, over the
// projects directories of the Claude Code configuration the daemon sees;
// nil, so no owner is inferred, when inference is off.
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

// daemonHosts opens a client for each host in table through the boundary
// and reads its account, in order. A host whose account cannot be read is
// passed unavailable, and listed in unread. With none read, it fails with
// the first host's error unchanged, so a daemon of one host exits as it
// always has; a provider or client that cannot be had fails it at once.
func daemonHosts(ctx context.Context, e edges, reg *forge.Registry, table []forge.Host) (
	[]daemon.Host, []unread, error,
) {
	out := make([]daemon.Host, 0, len(table))
	var failed []unread
	for _, h := range table {
		p, err := hostProvider(reg, h)
		if err != nil {
			return nil, nil, err
		}
		client, err := boundary.Open(p, hostConfig(e, h, httpTimeout), slog.Default())
		if err != nil {
			return nil, nil, err
		}
		dh := daemon.Host{Name: h.Name, Provider: p, Reader: client, Legacy: isLegacy(h.Name)}
		account, err := readAccount(ctx, client)
		switch {
		case err == nil:
			dh.Account = account.Login
		case ctx.Err() != nil:
			return nil, nil, err
		default:
			dh.Unavailable = true
			failed = append(failed, unread{h.Name, err})
		}
		out = append(out, dh)
	}
	if len(failed) > 0 && len(failed) == len(out) {
		return nil, nil, failed[0].err
	}
	return out, failed, nil
}

// policyHosts returns the policy's rules for each host in table, in order:
// the legacy host's from the top-level keys, any other host's from its
// declaration's defaults.
func policyHosts(reg *forge.Registry, table []forge.Host, cfg policy.Config) []policy.Host {
	out := make([]policy.Host, len(table))
	for i, h := range table {
		decl := declarationOf(reg, table, h.Name)
		if isLegacy(h.Name) {
			out[i] = policy.HostFromConfig(h.Name, h.Web, decl, cfg)
		} else {
			out[i] = policy.DefaultHost(h.Name, h.Web, decl)
		}
	}
	return out
}

// hostConfig is what h's provider is given to reach h, each request bounded
// by timeout: the configured GitHub API root goes to the legacy host alone,
// so no other host's provider is told to talk to GitHub's API.
func hostConfig(e edges, h forge.Host, timeout time.Duration) forge.HostConfig {
	c := forge.HostConfig{Name: h.Name, Web: h.Web, HTTP: &http.Client{Timeout: timeout}, Run: e.run}
	if isLegacy(h.Name) {
		c.API = e.githubAPI
	}
	return c
}

// readAccount reads the token's account within accountTimeout, getting the
// token included.
func readAccount(ctx context.Context, c forge.Client) (forge.Account, error) {
	ctx, cancel := context.WithTimeout(ctx, accountTimeout)
	defer cancel()
	return c.Account(ctx)
}

var _ daemon.Forge = (*github.Client)(nil)
