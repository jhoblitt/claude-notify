package cli

import (
	"cmp"
	"context"
	"io"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

// TestEdges replaces the outside world a command reaches. Providers, when
// set, replaces the provider registry and the host table.
type TestEdges struct {
	Run          CommandRunner
	GitHubAPI    string
	HookDeadline time.Duration
	Providers    func() (*forge.Registry, []forge.Host)
}

func (e TestEdges) edges() edges {
	return edges{
		run: e.Run, githubAPI: e.GitHubAPI, hookDeadline: cmp.Or(e.HookDeadline, hookDeadline), providers: e.Providers,
	}
}

// RunWith is Run with e in place of the real edges.
func RunWith(ctx context.Context, e TestEdges, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return run(ctx, e.edges(), args, stdin, stdout, stderr)
}

// Config is what the daemon command loads.
type Config = config

// LoadConfig runs `claude-notify daemon args...` up to the point where the
// daemon would start, and returns the configuration it loaded.
func LoadConfig(ctx context.Context, args ...string) (Config, error) {
	v := viper.New()
	root := newRootCmd(v, edges{}, nil, io.Discard, io.Discard)
	var (
		got     config
		loadErr error
	)
	for _, c := range root.Commands() {
		if c.Name() == "daemon" {
			c.RunE = func(*cobra.Command, []string) error {
				got, loadErr = loadConfig(v)
				return nil
			}
		}
	}
	root.SetArgs(append([]string{"daemon"}, args...))
	if err := root.ExecuteContext(ctx); err != nil {
		return config{}, err
	}
	return got, loadErr
}

// RunDaemon runs the daemon command with cfg in place of the configuration
// it would load, serving on socket.
func RunDaemon(ctx context.Context, e TestEdges, cfg Config, socket string) error {
	return runDaemon(ctx, e.edges(), cfg, socket)
}

// ParseRef reads s over the real provider table.
func ParseRef(s string) (forge.ThreadRef, error) {
	reg, hosts := providers()
	return parseRef(reg, hosts, s)
}

// PolicyHosts is the policy's rules for each host in table, as the daemon
// command builds them with the default configuration.
func PolicyHosts(reg *forge.Registry, table []forge.Host) []policy.Host {
	return policyHosts(reg, table, defaultConfig().Policy)
}

var (
	RefName   = refName
	Providers = providers
)

const (
	PluginName      = pluginName
	UnreachableLine = unreachableLine
	EnvSessionID    = envSessionID
	EnvSocket       = envSocket
	EnvToken        = envToken
)
