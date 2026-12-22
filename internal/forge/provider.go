package forge

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"time"
)

// ErrUnsupportedHost reports a host a provider cannot make a client for.
var ErrUnsupportedHost = errors.New("unsupported host")

// Account is the account a host's credentials belong to.
type Account struct {
	Login string
	// Scopes are the credentials' scopes as the provider sent them;
	// ScopesKnown is false when it reported none.
	Scopes      []string
	ScopesKnown bool
	// WriteScopes are those of Scopes that grant more than reading.
	WriteScopes []string
}

// HostConfig is what a provider needs to reach one host.
type HostConfig struct {
	Name string
	API  string // the API root; "" for the provider's default, if it has one
	Web  string // as Host.Web
	HTTP *http.Client
	// Token is the token source; nil for the provider's default.
	Token TokenSource
	Run   CommandRunner
	// Memory is the memory a Remembering provider's client keeps; nil for a
	// memory of the client's own, which no restart keeps.
	Memory Memory
	// BudgetFloor is the request budget below which the client defers the
	// reads it may put off; 0 for none.
	BudgetFloor int
}

// Client reads one host. It only reads, and returns data only: it never
// formats text for a session, decides a wake, or calls into the core.
//
// The text of an error a provider returns is the provider's own words, the
// transport's error and an HTTP status; it never copies a message the
// server sent. Each provider pins this with specs in its own package.
type Client interface {
	Account(ctx context.Context) (Account, error)
	Resolve(ctx context.Context, t ThreadRef) (Detection, error)
	Detect(ctx context.Context, ids []string) ([]Detection, Budget, error)
	Content(ctx context.Context, d Detection, window int) (Content, error)
	Checks(ctx context.Context, ds []Detection) (map[string]HeadChecks, error)
	// Derived searches groups, each a request's paths, for derived
	// subjects, and with a non-empty account also the whole host for those
	// assigned to it. It is called only when Declaration.Derived is set.
	Derived(ctx context.Context, groups [][]string, account string, requestTimeout time.Duration) (DerivedSearch, error)
	// OriginalBy reads the subject a derived subject derives from, and what
	// account did on it. It is called only when Declaration.Derived is set.
	OriginalBy(ctx context.Context, ref ThreadRef, account string) (Original, error)
	// CommitsBy reads which recent commits of each subject the provider
	// credits to account. It is called only when Declaration.Commits is
	// set.
	CommitsBy(ctx context.Context, refs []ThreadRef, account string) ([]Commits, error)
	// Member looks up login's standing on path and whether it is a bot. It
	// is called only when Declaration.Lookup is set.
	Member(ctx context.Context, path, login string) (Membership, error)
}

// Provider is one kind of forge: its declaration, how its references read,
// and how to reach a host of it.
//
// The text of an error a provider returns is the provider's own words, the
// transport's error and an HTTP status; it never copies a message the
// server sent. Each provider pins this with specs in its own package.
type Provider interface {
	Declaration() Declaration
	// Recognize reads s as a reference to a subject on one of hosts, which
	// are this provider's only, each with its web base. It does no I/O.
	Recognize(s string, hosts []Host) (ThreadRef, bool)
	ValidRef(t ThreadRef) bool
	// DerivedGroups splits paths into the requests one search of them
	// makes. It does no I/O, and is called only when Declaration.Derived
	// is set.
	DerivedGroups(paths []string) [][]string
	// TokenSource returns h.Token when set, else the provider's default.
	TokenSource(h HostConfig) TokenSource
	Client(h HostConfig) (Client, error)
}

// Forking is a provider that knows a subject's private fork by its path.
// ForkSubject reads path, on host, as the private fork of a subject, and
// returns that subject on host. It does no I/O, so what it returns is only
// what the name claims: a read of the subject proves it.
type Forking interface {
	ForkSubject(host, path string) (ThreadRef, bool)
}

// Host is one host the program reads and the provider that reads it.
type Host struct {
	Name, Provider string
	// Web is the web base: scheme, host and an optional path prefix; ""
	// means https://<Name>.
	Web string
}

// WebBase returns the host's web base.
func (h Host) WebBase() string {
	if h.Web != "" {
		return h.Web
	}
	return "https://" + h.Name
}

var webPattern = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:\d{1,5})?(/[A-Za-z0-9._~-]+)*$`)

const maxWeb = 512

// ValidWeb reports whether base can be a web base: a scheme, a host, an
// optional port and path prefix, and nothing else, in at most 512 bytes.
func ValidWeb(base string) bool {
	return len(base) <= maxWeb && webPattern.MatchString(base)
}

// Registry holds the providers by the name their declarations give.
type Registry struct {
	providers map[string]Provider
}

// NewRegistry returns a registry of ps. It refuses an invalid declaration
// and two providers of one name.
func NewRegistry(ps ...Provider) (*Registry, error) {
	r := &Registry{providers: make(map[string]Provider, len(ps))}
	for _, p := range ps {
		d := p.Declaration()
		if err := d.Validate(); err != nil {
			return nil, err
		}
		if _, ok := r.providers[d.Name]; ok {
			return nil, fmt.Errorf("provider %q registered twice", d.Name)
		}
		r.providers[d.Name] = p
	}
	return r, nil
}

// Provider returns the provider named name.
func (r *Registry) Provider(name string) (Provider, bool) {
	p, ok := r.providers[name]
	return p, ok
}

// Names returns the names of the registered providers, sorted.
func (r *Registry) Names() []string {
	return slices.Sorted(maps.Keys(r.providers))
}

// Recognize reads s as a reference on one of hosts. It groups hosts by
// provider in the order each provider first appears, and asks each
// registered provider once, with only its own hosts, until one recognizes
// s.
func (r *Registry) Recognize(s string, hosts []Host) (ThreadRef, bool) {
	return r.RecognizeWith(hosts, func(_ string, p Provider, hosts []Host) (ThreadRef, bool) {
		return p.Recognize(s, hosts)
	})
}

// RecognizeWith is Recognize with each provider asked through ask, which is
// given the provider's name, the provider and its own hosts, and returns
// what the provider recognized.
func (r *Registry) RecognizeWith(hosts []Host, ask func(name string, p Provider, hosts []Host) (ThreadRef, bool)) (
	ThreadRef, bool,
) {
	var order []string
	groups := map[string][]Host{}
	for _, h := range hosts {
		if !slices.Contains(order, h.Provider) {
			order = append(order, h.Provider)
		}
		groups[h.Provider] = append(groups[h.Provider], h)
	}
	for _, name := range order {
		p, ok := r.providers[name]
		if !ok {
			continue
		}
		if ref, ok := ask(name, p, groups[name]); ok {
			return ref, true
		}
	}
	return ThreadRef{}, false
}
