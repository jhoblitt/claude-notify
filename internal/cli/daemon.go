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
// daemon is refused before it writes; then reads the account, opens the
// registry, wires the parts and runs until ctx ends.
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

	fc := github.NewClient(&http.Client{Timeout: httpTimeout}, e.githubAPI, github.GHTokenSource(e.run))
	viewer, err := readViewer(ctx, fc)
	if ctx.Err() != nil {
		// Interrupted while starting: a stop, not a failure.
		return nil
	}
	if err != nil {
		return err
	}
	store, rec, err := registry.Open(cfg.StateDir)
	if err != nil {
		return fmt.Errorf("opening the registry in %s: %w", cfg.StateDir, err)
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	lister := deliver.LiveLister{Run: e.run}
	pol := policy.New(cfg.Policy, viewer.Login, daemon.GitCommitFinder{})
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
		Forge:     fc,
		Store:     store,
		Policy:    pol,
		Deliverer: dl,
		Sessions:  dir,
		Lister:    lister,
		Lookup:    infer,
		Reflog:    daemon.GitReflog{},
		Clock:     daemon.SystemClock{},
		Recovery:  rec,
		Account:   viewer.Login,
	}, cfg.Daemon)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "daemon started", slog.String("socket", socket),
		slog.String("state_dir", cfg.StateDir), slog.String("account", reduced(viewer.Login)),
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

// readViewer reads the token's account within accountTimeout, getting the
// token included.
func readViewer(ctx context.Context, fc *github.Client) (github.Viewer, error) {
	ctx, cancel := context.WithTimeout(ctx, accountTimeout)
	defer cancel()
	return fc.Viewer(ctx)
}

var _ daemon.Forge = (*github.Client)(nil)
