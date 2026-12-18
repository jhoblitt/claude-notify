package gitlab

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// maxRef caps a reference's length before it is parsed.
const maxRef = 2048

// mergeRequests is what a merge request's URL puts between its project's
// path and its number.
const mergeRequests = "/-/merge_requests/"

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

// Recognize reads a merge request's URL under one of hosts' web bases,
// with or without a page, query or fragment after the number;
// <host>/<path>!<N> for one of hosts' names, compared without regard to
// case; and <path>!<N> when hosts holds exactly one host. A URL is judged
// on its path as written, so an escaped character is refused rather than
// decoded into a different reference.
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
	name, number, ok := strings.Cut(s, "!")
	if !ok {
		return forge.ThreadRef{}, false
	}
	for _, h := range hosts {
		if prefix, path, ok := strings.Cut(name, "/"); ok && strings.EqualFold(prefix, h.Name) {
			return threadRef(h.Name, path, number)
		}
	}
	if len(hosts) == 1 {
		return threadRef(hosts[0].Name, name, number)
	}
	return forge.ThreadRef{}, false
}

// recognizeURL reads u as a merge request on h: its scheme and host are the
// web base's, its path starts with the base's path prefix, and what follows
// is <path>/-/merge_requests/<N>, optionally followed by "/" and more.
func recognizeURL(u *url.URL, h forge.Host) (forge.ThreadRef, bool) {
	base, err := url.Parse(h.WebBase())
	if err != nil || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
		return forge.ThreadRef{}, false
	}
	rest, ok := strings.CutPrefix(u.EscapedPath(), strings.TrimSuffix(base.EscapedPath(), "/")+"/")
	if !ok {
		return forge.ThreadRef{}, false
	}
	path, after, ok := strings.Cut(rest, mergeRequests)
	if !ok {
		return forge.ThreadRef{}, false
	}
	number, _, _ := strings.Cut(after, "/")
	return threadRef(h.Name, path, number)
}

func threadRef(host, path, number string) (forge.ThreadRef, bool) {
	if !forge.ValidPath(path) || !numberPattern.MatchString(number) {
		return forge.ThreadRef{}, false
	}
	n, err := strconv.Atoi(number)
	if err != nil || n > math.MaxInt32 {
		return forge.ThreadRef{}, false
	}
	return forge.ThreadRef{Host: host, Repo: path, Space: Space, Number: n}, true
}

// ValidRef reports whether t names a merge request as GitLab could: the
// merge request space, a project's path and a number in range.
func (*Provider) ValidRef(t forge.ThreadRef) bool {
	return t.Space == Space && forge.ValidPath(t.Repo) && t.Number >= 1 && t.Number <= math.MaxInt32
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

// NewMemory returns a memory of merge requests' events for a client of one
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
