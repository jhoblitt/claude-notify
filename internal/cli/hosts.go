package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/viper"

	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// legacyHost is the host the top-level configuration keys configure, whose
// status the daemon's legacy fields carry and whose words a binding with no
// host takes.
const legacyHost = github.DefaultHost

// realRegistry returns the providers this build registers: GitHub, then
// GitLab.
func realRegistry() *forge.Registry {
	reg, err := forge.NewRegistry(github.New(), gitlab.New())
	if err != nil {
		// The declarations are fixed, and each provider's specs validate it.
		panic(fmt.Sprintf("registering the providers: %v", err))
	}
	return reg
}

// providers returns the real registry and the host table of a configuration
// with no hosts block: github.com alone, read by GitHub, with its web base
// resolved.
func providers() (*forge.Registry, []forge.Host) {
	return realRegistry(), hostTable(nil)
}

// providerRegistry returns the registry a hosts block is checked against:
// the one the edges' providers carry, else the edges' registry, else the
// real one.
func (e edges) providerRegistry() *forge.Registry {
	switch {
	case e.providers != nil:
		reg, _ := e.providers()
		return reg
	case e.registry != nil:
		return e.registry
	}
	return realRegistry()
}

// hosts returns the registry and host table the commands use: the ones the
// edges' providers carry, else providerRegistry and the table settings
// configure.
func (e edges) hosts(settings []hostSettings) (*forge.Registry, []forge.Host) {
	if e.providers != nil {
		return e.providers()
	}
	return e.providerRegistry(), hostTable(settings)
}

// configuredHosts is hosts for the hosts block of the config file v read,
// for a command that loads no other configuration, and the hosts the block
// switches off, which only a reference is recognized on; none with the
// edges' providers.
func (e edges) configuredHosts(v *viper.Viper) (reg *forge.Registry, table, off []forge.Host, err error) {
	settings, err := loadHosts(v, e.providerRegistry())
	if err != nil {
		return nil, nil, nil, err
	}
	reg, table = e.hosts(settings)
	if e.providers == nil {
		off = switchedOff(settings)
	}
	return reg, table, off, nil
}

// isLegacy reports whether name is the legacy host.
func isLegacy(name string) bool { return strings.EqualFold(name, legacyHost) }

// hostProvider returns the provider that reads h.
func hostProvider(reg *forge.Registry, h forge.Host) (forge.Provider, error) {
	p, ok := reg.Provider(h.Provider)
	if !ok {
		return nil, fmt.Errorf("host %s: no provider %q", h.Name, h.Provider)
	}
	return p, nil
}

// declarationOf returns the declaration of the provider that reads the host
// named name, compared without case, or forge.Unconfigured() for a host not
// in hosts or whose provider is not registered.
func declarationOf(reg *forge.Registry, hosts []forge.Host, name string) forge.Declaration {
	for _, h := range hosts {
		if !strings.EqualFold(h.Name, name) {
			continue
		}
		if p, err := hostProvider(reg, h); err == nil {
			return p.Declaration()
		}
		break
	}
	return forge.Unconfigured()
}

// refName writes t as status does: host/path, the sigil of its space, and
// its number; '#' for a space its host's provider does not declare.
func refName(reg *forge.Registry, hosts []forge.Host, t forge.ThreadRef) string {
	sigil := "#"
	decl := declarationOf(reg, hosts, t.Host)
	if sp, ok := decl.SpaceOf(t.Space); ok {
		sigil = sp.Sigil
	}
	return digest.Reduce(t.Host, maxName) + "/" + digest.Reduce(t.Repo, maxName) + sigil + strconv.Itoa(t.Number)
}
