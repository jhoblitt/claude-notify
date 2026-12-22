package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

// TestEdges replaces the outside world a command reaches. Providers, when
// set, replaces the provider registry and the host table; Registry, when
// set, replaces the provider registry alone, and the hosts block configures
// the table.
type TestEdges struct {
	Run          CommandRunner
	GitHubAPI    string
	HookDeadline time.Duration
	Providers    func() (*forge.Registry, []forge.Host)
	Registry     *forge.Registry
	MonitorRetry time.Duration
	Terminal     func(io.Writer) bool
}

func (e TestEdges) edges() edges {
	return edges{
		run: e.Run, githubAPI: e.GitHubAPI, hookDeadline: cmp.Or(e.HookDeadline, hookDeadline), providers: e.Providers,
		registry: e.Registry, monitorRetry: e.MonitorRetry, terminal: e.Terminal,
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
	return LoadConfigWith(ctx, TestEdges{}, args...)
}

// LoadConfigWith is LoadConfig with e in place of the real edges.
func LoadConfigWith(ctx context.Context, e TestEdges, args ...string) (Config, error) {
	v := viper.New()
	ed := e.edges()
	root := newRootCmd(v, ed, nil, io.Discard, io.Discard)
	var (
		got     config
		loadErr error
	)
	for _, c := range root.Commands() {
		if c.Name() == "daemon" {
			c.RunE = func(*cobra.Command, []string) error {
				got, loadErr = loadConfig(v, ed.providerRegistry())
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
	return parseRef(reg, hosts, nil, s)
}

// PolicyHosts is the policy's rules for each host in table, as the daemon
// command builds them with the default configuration.
func PolicyHosts(reg *forge.Registry, table []forge.Host) []policy.Host {
	return policyHosts(reg, table, defaultConfig())
}

// HostTable is the host table cfg's hosts block configures.
func HostTable(cfg Config) []forge.Host { return hostTable(cfg.Hosts) }

// ConfiguredPolicyHosts is the policy's rules for each host in the table
// cfg configures over e's registry, as the daemon command builds them.
func ConfiguredPolicyHosts(e TestEdges, cfg Config) []policy.Host {
	reg, table := e.edges().hosts(cfg.Hosts)
	return policyHosts(reg, table, cfg)
}

// DaemonHosts is the hosts the daemon command starts with for cfg over e:
// each opened lazily, its account read, its pace and its Prepare set.
func DaemonHosts(ctx context.Context, e TestEdges, cfg Config) ([]daemon.Host, error) {
	ed := e.edges()
	reg, table := ed.hosts(cfg.Hosts)
	hosts, _, err := daemonHosts(ctx, ed, reg, table, cfg)
	return hosts, err
}

// Conn is what the cli builds to reach one host.
type Conn struct{ c hostConn }

// Connect builds what the daemon command builds to reach the host named
// name in the table cfg configures over e, reading the time from now.
func Connect(e TestEdges, cfg Config, name string, now func() time.Time) (Conn, error) {
	ed := e.edges()
	reg, table := ed.hosts(cfg.Hosts)
	i := slices.IndexFunc(table, func(h forge.Host) bool { return strings.EqualFold(h.Name, name) })
	if i < 0 {
		return Conn{}, fmt.Errorf("no host %s in the table", name)
	}
	p, err := hostProvider(reg, table[i])
	if err != nil {
		return Conn{}, err
	}
	return Conn{newHostConn(ed, p, table[i], settingsOf(cfg.Hosts, name), cfg.Daemon.Interval, httpTimeout, cfg.Daemon.BudgetFloor, now)}, nil
}

// HostConfig is what the host's provider is given, its HTTP client built.
func (c Conn) HostConfig() (forge.HostConfig, error) { return c.c.hostConfig() }

// Open opens the provider's client, unwrapped.
func (c Conn) Open() (forge.Client, error) { return c.c.open() }

// Source is the token source in doctor's words.
func (c Conn) Source() string { return c.c.source }

// Prepare looks the host's token up, as daemon.Host.Prepare does.
func (c Conn) Prepare(ctx context.Context) error { return c.c.prepare(ctx) }

var (
	RefName      = refName
	Providers    = providers
	ErrRefused   = errRefused
	ErrWrongHost = errWrongHost
)

const (
	PluginName       = pluginName
	OldPluginName    = oldPluginName
	MarketplaceName  = marketplaceName
	UnreachableLine  = unreachableLine
	RegisterNote     = registerNote
	MaxChars         = maxChars
	DebugHint        = debugHint
	EnvSessionID     = envSessionID
	EnvSocket        = envSocket
	EnvToken         = envToken
	EnvPluginHook    = envPluginHook
	EnvOldPluginHook = envOldPluginHook
)
