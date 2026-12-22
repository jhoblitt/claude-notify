// Package cli builds the claude-notify command tree.
//
// Managed by go-conventions (references/cli.md owns the cobra and viper
// contract, references/logging.md the logger). Configuration precedence is
// flags, then CLAUDE_NOTIFY_* environment variables, then the config file,
// then defaults, and every value is read back through viper.
package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/version"
)

//go:generate go tool counterfeiter -generate

// CommandRunner runs a program and returns its standard output: gh for the
// token, claude for the live listing.
//
//counterfeiter:generate . CommandRunner
type CommandRunner interface {
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
}

// edges are what the commands reach besides files, the environment and
// the control socket.
type edges struct {
	run          CommandRunner
	githubAPI    string
	hookDeadline time.Duration
	// providers replaces the provider registry and the host table; nil
	// keeps the real ones.
	providers func() (*forge.Registry, []forge.Host)
	// registry replaces the provider registry alone, and the hosts block
	// configures the table; nil keeps the real one.
	registry *forge.Registry
	// monitorRetry replaces the wait between monitor's attempts to reach
	// the daemon, and terminal the test for a terminal; zero keeps each.
	monitorRetry time.Duration
	terminal     func(io.Writer) bool
}

func realEdges() edges {
	return edges{run: daemon.ExecRunner{}, githubAPI: "https://api.github.com", hookDeadline: hookDeadline}
}

// Run executes the command tree against args and returns the first error.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return run(ctx, realEdges(), args, stdin, stdout, stderr)
}

func run(ctx context.Context, e edges, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := newRootCmd(viper.New(), e, stdin, stdout, stderr)
	cmd.SetArgs(args)
	return cmd.ExecuteContext(ctx)
}

func newRootCmd(v *viper.Viper, e edges, stdin io.Reader, stdout, stderr io.Writer) *cobra.Command {
	setDefaults(v)
	cmd := &cobra.Command{
		Use: "claude-notify",
		Short: "Routes GitHub pull request and issue activity, and GitLab merge request and issue activity, " +
			"to the Claude Code sessions bound to each thread",
		Version:       version.String(),
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return configure(cmd, v, stderr)
		},
	}
	cmd.SetIn(stdin)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)

	pf := cmd.PersistentFlags()
	pf.String("config", "", "config file (default $XDG_CONFIG_HOME/claude-notify/config.yaml)")
	pf.String("log-level", "info", "log level: debug, info, warn, or error (CLAUDE_NOTIFY_LOG_LEVEL)")
	pf.String("log-format", "json", "log format: json or text (CLAUDE_NOTIFY_LOG_FORMAT)")
	pf.String("runtime-dir", "", "directory holding the control socket (default $XDG_RUNTIME_DIR)")

	cmd.AddCommand(
		newDaemonCmd(v, e),
		newHookCmd(v, e, stderr),
		newStatusCmd(v, e),
		newDoctorCmd(v, e),
		newMonitorCmd(v, e),
	)
	cmd.AddCommand(newThreadCmds(v, e)...)
	return cmd
}

// configure binds the command's flags and the environment into v, reads the
// config file, and installs the default logger. It runs before every
// command, so a subcommand's own flags are bound as well.
func configure(cmd *cobra.Command, v *viper.Viper, stderr io.Writer) error {
	v.SetEnvPrefix("CLAUDE_NOTIFY")
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_", ".", "_"))
	v.AutomaticEnv()
	if err := v.BindPFlags(cmd.Flags()); err != nil {
		return fmt.Errorf("binding flags: %w", err)
	}
	cfg, err := configFile(v)
	if err != nil {
		return err
	}
	if cfg != "" {
		v.SetConfigFile(cfg)
		if err := v.ReadInConfig(); err != nil {
			return &unreadConfig{fmt.Errorf("reading config %s: %w", cfg, err)}
		}
		if err := checkFileKeys(cfg); err != nil {
			return err
		}
	}
	if err := movedVariables(); err != nil {
		return err
	}
	return setupLogging(v, stderr)
}

// unreadConfig is configure's error for a configuration file it could not
// read at all, so that none of the file's values, its runtime-dir among
// them, are known.
type unreadConfig struct{ err error }

func (e *unreadConfig) Error() string { return e.err.Error() }
func (e *unreadConfig) Unwrap() error { return e.err }

func setupLogging(v *viper.Viper, w io.Writer) error {
	var level slog.Level
	if err := level.UnmarshalText([]byte(v.GetString("log-level"))); err != nil {
		return fmt.Errorf("parsing log level: %w", err)
	}
	opts := &slog.HandlerOptions{Level: level}
	var handler slog.Handler
	switch format := v.GetString("log-format"); format {
	case "json":
		handler = slog.NewJSONHandler(w, opts)
	case "text":
		handler = slog.NewTextHandler(w, opts)
	default:
		return fmt.Errorf("unknown log format %q", format)
	}
	slog.SetDefault(slog.New(handler))
	return nil
}
