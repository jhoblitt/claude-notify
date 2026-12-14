package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/digest"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

// legacyHost is the host the top-level configuration keys configure, whose
// status the daemon's legacy fields carry and whose words a binding with no
// host takes.
const legacyHost = github.DefaultHost

// providers returns the provider registry and the host table: github.com
// alone, read by GitHub, with its web base resolved.
func providers() (*forge.Registry, []forge.Host) {
	reg, err := forge.NewRegistry(github.New())
	if err != nil {
		// GitHub's declaration is fixed, and its own specs validate it.
		panic(fmt.Sprintf("registering the GitHub provider: %v", err))
	}
	hosts := []forge.Host{{Name: github.DefaultHost, Provider: "github"}}
	for i := range hosts {
		hosts[i].Web = hosts[i].WebBase()
	}
	return reg, hosts
}

// hosts returns the registry and host table the commands use: the ones the
// edges carry, or the real ones.
func (e edges) hosts() (*forge.Registry, []forge.Host) {
	if e.providers != nil {
		return e.providers()
	}
	return providers()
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
