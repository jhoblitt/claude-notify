package gitlab

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// maxRef caps a reference's length before it is parsed.
const maxRef = 2048

// scopeMarker is the path segment that ends a project's path in a URL.
const scopeMarker = "-"

var numberPattern = regexp.MustCompile(`^[1-9]\d{0,9}$`)

// Provider is GitLab as a forge.Provider.
type Provider struct{}

var (
	_ forge.Provider    = (*Provider)(nil)
	_ forge.Client      = (*Client)(nil)
	_ forge.Remembering = (*Provider)(nil)
)

// New returns the GitLab provider.
func New() *Provider { return &Provider{} }

// Declaration returns GitLab's declaration.
func (*Provider) Declaration() forge.Declaration { return Declaration() }

// Recognize reads a merge request's or an issue's URL under one of hosts'
// web bases, with or without a page, query or fragment after the number;
// <host>/<path>!<N> and <host>/<path>#<N> for one of hosts' names, compared
// without regard to case; and <path>!<N> when hosts holds exactly one host.
// A <path>#<N> with no host is GitHub's form, never read here. A URL is
// judged on its path as written, so an escaped character is refused rather
// than decoded into a different reference; and a path holding a segment
// "-", GitLab's scope marker, is refused in every form.
func (*Provider) Recognize(s string, hosts []forge.Host) (forge.ThreadRef, bool) {
	if len(s) > maxRef {
		return forge.ThreadRef{}, false
	}
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
		u, err := url.Parse(s)
		if err != nil || u.User != nil {
			return forge.ThreadRef{}, false
		}
		for _, h := range hosts {
			if ref, ok := recognizeURL(u, h); ok {
				return ref, true
			}
		}
		return forge.ThreadRef{}, false
	}
	space, sigil := Space, "!"
	if !strings.Contains(s, sigil) {
		space, sigil = IssueSpace, "#"
	}
	name, number, ok := strings.Cut(s, sigil)
	if !ok {
		return forge.ThreadRef{}, false
	}
	for _, h := range hosts {
		if prefix, path, ok := strings.Cut(name, "/"); ok && strings.EqualFold(prefix, h.Name) {
			return threadRef(h.Name, path, space, number)
		}
	}
	if space == Space && len(hosts) == 1 {
		return threadRef(hosts[0].Name, name, space, number)
	}
	return forge.ThreadRef{}, false
}

// recognizeURL reads u as a merge request or an issue on h: its scheme and
// host are the web base's, its path starts with the base's path prefix,
// and what follows is <path>/-/ and then merge_requests/<N>, issues/<N>,
// issues/incident/<N> or work_items/<N>, optionally followed by "/" and
// more in which no segment is the scope marker. Each of the last three
// names an issue by its number: GitLab writes an incident's and a task's
// URLs in those forms.
func recognizeURL(u *url.URL, h forge.Host) (forge.ThreadRef, bool) {
	base, err := url.Parse(h.WebBase())
	if err != nil || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
		return forge.ThreadRef{}, false
	}
	rest, ok := strings.CutPrefix(u.EscapedPath(), strings.TrimSuffix(base.EscapedPath(), "/")+"/")
	if !ok {
		return forge.ThreadRef{}, false
	}
	segments := strings.Split(rest, "/")
	marker := slices.Index(segments, scopeMarker)
	if marker < 0 || slices.Contains(segments[marker+1:], scopeMarker) {
		return forge.ThreadRef{}, false
	}
	path, scoped := strings.Join(segments[:marker], "/"), segments[marker+1:]
	space := IssueSpace
	switch {
	case len(scoped) >= 2 && scoped[0] == "merge_requests":
		space = Space
	case len(scoped) >= 3 && scoped[0] == "issues" && scoped[1] == "incident":
		scoped = scoped[1:]
	case len(scoped) >= 2 && (scoped[0] == "issues" || scoped[0] == "work_items"):
	default:
		return forge.ThreadRef{}, false
	}
	return threadRef(h.Name, path, space, scoped[1])
}

func threadRef(host, path, space, number string) (forge.ThreadRef, bool) {
	if !validPath(path) || !numberPattern.MatchString(number) {
		return forge.ThreadRef{}, false
	}
	n, err := strconv.Atoi(number)
	if err != nil || n > math.MaxInt32 {
		return forge.ThreadRef{}, false
	}
	return forge.ThreadRef{Host: host, Repo: path, Space: space, Number: n}, true
}

// validPath reports whether p is a project's path as GitLab could name one
// in a reference: a valid path none of whose segments is the scope marker.
func validPath(p string) bool {
	return forge.ValidPath(p) && !slices.Contains(strings.Split(p, "/"), scopeMarker)
}

// ValidRef reports whether t names a merge request or an issue as GitLab
// could: either space, a project's path and a number in range.
func (*Provider) ValidRef(t forge.ThreadRef) bool {
	return (t.Space == Space || t.Space == IssueSpace) && validPath(t.Repo) && t.Number >= 1 && t.Number <= math.MaxInt32
}

// DerivedGroups returns nil: GitLab reports no derived subjects.
func (*Provider) DerivedGroups([]string) [][]string { return nil }

// TokenSource returns h.Token when set, else GlabToken for the host and
// port of h's web base, run through h.Run. A web base that is not one gets
// a source that always fails with ErrNoToken and runs nothing.
func (*Provider) TokenSource(h forge.HostConfig) forge.TokenSource {
	if h.Token != nil {
		return h.Token
	}
	web, ok := webBase(h)
	if !ok {
		return noToken{}
	}
	u, err := url.Parse(web)
	if err != nil {
		return noToken{}
	}
	return GlabToken(h.Run, u.Host)
}

// noToken is the source of a host whose web base is not one.
type noToken struct{}

func (noToken) Token(context.Context) (string, error) {
	return "", fmt.Errorf("%w: %w", ErrNoToken, forge.ErrUnsupportedHost)
}

// Client returns a client for h at h.API, or <web base>/api when h has no
// API root, keeping its memory of events in h.Memory when NewMemory made it.
// A web base or API root that is not an https base is
// forge.ErrUnsupportedHost.
func (p *Provider) Client(h forge.HostConfig) (forge.Client, error) {
	web, ok := webBase(h)
	if !ok {
		return nil, forge.ErrUnsupportedHost
	}
	api := h.API
	if api == "" {
		api = web + "/api"
	}
	if !httpsBase(api) {
		return nil, forge.ErrUnsupportedHost
	}
	c := NewClient(h.HTTP, h.Name, api, p.TokenSource(h))
	if m, ok := h.Memory.(*memory); ok {
		c.memory = m
	}
	return c, nil
}

// NewMemory returns a memory of threads' events for a client of one
// host, given to it in forge.HostConfig.Memory.
func (*Provider) NewMemory() forge.Memory { return newMemory() }

// webBase returns h's web base, and whether it is an https base.
func webBase(h forge.HostConfig) (string, bool) {
	web := forge.Host{Name: h.Name, Web: h.Web}.WebBase()
	return web, httpsBase(web)
}

// httpsBase reports whether base is a web base, as forge.ValidWeb judges
// one, under https.
func httpsBase(base string) bool {
	return strings.HasPrefix(base, "https://") && forge.ValidWeb(base)
}
