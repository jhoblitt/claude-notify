package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

// defaultPerMinute is the pace of a host whose provider reports no budget
// when requests-per-minute is not set; maxPerMinute is the most it may be.
const (
	defaultPerMinute = 60
	maxPerMinute     = 600
)

// maxTokenFile caps what a token file is read for: far more than a token,
// whose length forge.ValidToken caps, may be.
const maxTokenFile = 1 << 20

var (
	variablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	segmentPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// hostSettings is one entry of the hosts block, checked, with its defaults
// filled in.
type hostSettings struct {
	Name, Provider                        string
	Enabled                               bool
	TokenEnv, TokenFile, Web, API, CAFile string
	// PerMinute is the pace; zero for a provider that reports a budget.
	PerMinute int
	// Wake is as policy.ParseWakeList returns it; the others are as written,
	// nil when absent.
	Wake, WakeLogins, BotLogins, Trusted []string
}

// hostKeys are the keys an entry of the hosts block may hold.
var hostKeys = []string{
	"provider", "enabled", "token-env", "token-file", "web", "api", "ca-file",
	"requests-per-minute", "wake", "wake-logins", "bot-logins", "trusted",
}

// loadHosts reads the hosts block of the config file v read, with the YAML
// decoder rather than viper, which splits keys on '.', lower-cases them and
// would take the value from CLAUDE_NOTIFY_HOSTS. It returns nil with no block,
// or an empty one; a file of another format may not hold one. Each host's
// provider must be in reg. A block that switches every host off is not an
// error here: the commands that need a host refuse it (noHost).
func loadHosts(v *viper.Viper, reg *forge.Registry) ([]hostSettings, error) {
	name := v.ConfigFileUsed()
	if name == "" {
		return nil, nil
	}
	if !isYAML(name) {
		if v.InConfig("hosts") {
			return nil, fmt.Errorf("%w: hosts: only a YAML configuration file (.yaml or .yml) may hold hosts", errInvalidConfig)
		}
		return nil, nil
	}
	raw, err := os.ReadFile(name) //nolint:gosec // the config file the user named, which viper has read already
	if err != nil {
		return nil, fmt.Errorf("reading config %s: %w", name, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("reading config %s: %w", name, err)
	}
	block := hostsNode(&doc)
	if block == nil || isNull(block) {
		return nil, nil
	}
	return parseHosts(block, reg)
}

// hostsNode returns the value of the document's top-level hosts key, matched
// without regard to case as viper matches keys; nil when there is none.
func hostsNode(doc *yaml.Node) *yaml.Node {
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	top := resolve(doc.Content[0])
	if top.Kind != yaml.MappingNode {
		return nil
	}
	var block *yaml.Node
	for i := 0; i+1 < len(top.Content); i += 2 {
		if strings.EqualFold(top.Content[i].Value, "hosts") {
			block = resolve(top.Content[i+1])
		}
	}
	return block
}

// resolve follows an alias to the node it names.
func resolve(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!null" }

// text is n as written: a scalar's value, else n in YAML's flow style.
func text(n *yaml.Node) string {
	if n.Kind == yaml.ScalarNode {
		return n.Value
	}
	flow := *n
	flow.Style |= yaml.FlowStyle
	out, err := yaml.Marshal(&flow)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// list is n as a list: a sequence's entries, a scalar's words as viper reads
// a top-level list, or a map as one entry; nil for null.
func list(n *yaml.Node) []string {
	switch {
	case isNull(n):
		return nil
	case n.Kind == yaml.SequenceNode:
		out := make([]string, len(n.Content))
		for i, e := range n.Content {
			out[i] = text(resolve(e))
		}
		return out
	case n.Kind == yaml.ScalarNode:
		return strings.Fields(n.Value)
	default:
		return []string{text(n)}
	}
}

// parseHosts checks block, the hosts block, and returns its entries in the
// file's order, or every error found, joined.
func parseHosts(block *yaml.Node, reg *forge.Registry) ([]hostSettings, error) {
	if block.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: hosts: not a map of host names to their settings", errInvalidConfig)
	}
	var (
		out  []hostSettings
		errs []error
		seen = map[string]bool{}
	)
	for i := 0; i+1 < len(block.Content); i += 2 {
		name := text(resolve(block.Content[i]))
		fail := func(reason string) {
			errs = append(errs, fmt.Errorf("%w: hosts: %s: %s", errInvalidConfig, reduced(name), reason))
		}
		switch key := strings.ToLower(name); {
		case !forge.ValidHostName(name):
			fail("not a host name")
			continue
		case seen[key]:
			fail("given twice")
			continue
		default:
			seen[key] = true
		}
		s, reasons := parseHost(name, resolve(block.Content[i+1]), reg)
		for _, r := range reasons {
			fail(r)
		}
		if len(reasons) == 0 {
			out = append(out, s)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

// parseHost checks the entry for the host name, whose value is n, and
// returns it, or why it cannot be used.
func parseHost(name string, n *yaml.Node, reg *forge.Registry) (s hostSettings, reasons []string) {
	s = hostSettings{Name: name, Enabled: true}
	if isNull(n) {
		n = &yaml.Node{Kind: yaml.MappingNode}
	}
	if n.Kind != yaml.MappingNode {
		return s, []string{"not a map of settings"}
	}
	values := map[string]*yaml.Node{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, v := text(resolve(n.Content[i])), resolve(n.Content[i+1])
		if !slices.Contains(hostKeys, key) {
			reasons = append(reasons, fmt.Sprintf("unknown key %q", key))
			continue
		}
		if !isNull(v) {
			values[key] = v
		}
	}
	if v, ok := values["enabled"]; ok {
		enabled, err := strconv.ParseBool(text(v))
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("enabled %q is not true or false", text(v)))
		}
		s.Enabled = enabled
	}
	decl, reason := hostProviderOf(name, values["provider"], reg)
	if reason == "" && decl.Name == github.Declaration().Name {
		s.Provider = decl.Name
		reasons = append(reasons, parseGitHubHost(&s, decl, values)...)
		return s, reasons
	}
	if reason != "" {
		reasons = append(reasons, reason)
	} else {
		s.Provider = decl.Name
	}
	str := func(key string) string {
		if v, ok := values[key]; ok {
			return text(v)
		}
		return ""
	}
	s.TokenEnv, s.TokenFile, s.CAFile = str("token-env"), str("token-file"), str("ca-file")
	s.Web, s.API = str("web"), str("api")
	if s.TokenEnv != "" && s.TokenFile != "" {
		reasons = append(reasons, "token-env and token-file are both set")
	}
	// The token settings' values are not quoted: a token pasted into one in
	// place of a name or a path would be printed.
	if s.TokenEnv != "" && !variablePattern.MatchString(s.TokenEnv) {
		reasons = append(reasons, "token-env is not a variable name")
	}
	if s.TokenFile != "" && !filepath.IsAbs(s.TokenFile) {
		reasons = append(reasons, "token-file is not an absolute path")
	}
	if s.CAFile != "" && !filepath.IsAbs(s.CAFile) {
		reasons = append(reasons, fmt.Sprintf("ca-file %q is not an absolute path", s.CAFile))
	}
	for _, f := range []struct{ key, base string }{{"web", s.Web}, {"api", s.API}} {
		if f.base != "" && (!strings.HasPrefix(f.base, "https://") || !forge.ValidWeb(f.base)) {
			reasons = append(reasons, fmt.Sprintf("%s %q is not an https base URL", f.key, f.base))
		}
	}
	if s.Web == "" {
		s.Web = forge.Host{Name: name}.WebBase()
	}
	for _, l := range []struct {
		key string
		dst *[]string
	}{{"wake-logins", &s.WakeLogins}, {"bot-logins", &s.BotLogins}} {
		if v, ok := values[l.key]; ok {
			*l.dst = list(v)
		}
		for _, login := range *l.dst {
			if !forge.ValidAccount(login) {
				reasons = append(reasons, fmt.Sprintf("%s entry %q is not a login", l.key, login))
			}
		}
	}
	if v, ok := values["trusted"]; ok {
		s.Trusted = list(v)
	}
	for _, t := range s.Trusted {
		if !validPath(t) {
			reasons = append(reasons, fmt.Sprintf("trusted entry %q is not a path", t))
		}
	}
	if reason != "" {
		// The pace and the wake list are judged against the provider.
		return s, reasons
	}
	if v, ok := values["requests-per-minute"]; ok {
		n, err := strconv.Atoi(text(v))
		switch {
		case !decl.Unmetered:
			reasons = append(reasons, "requests-per-minute applies only to a provider that reports no budget")
		case err != nil || n < 1 || n > maxPerMinute:
			reasons = append(reasons, fmt.Sprintf("requests-per-minute %q is not in 1..%d", text(v), maxPerMinute))
		default:
			s.PerMinute = n
		}
	} else if decl.Unmetered {
		s.PerMinute = defaultPerMinute
	}
	s.Wake = slices.Clone(decl.DefaultWake)
	if v, ok := values["wake"]; ok {
		wake, err := policy.ParseWakeList(decl, list(v))
		if err != nil {
			reasons = append(reasons, "wake: "+err.Error())
		}
		s.Wake = wake
	}
	return s, reasons
}

// hostProviderOf returns the declaration of the provider v names for the
// host named host, or why the host cannot be read by it: none named, one not
// registered, GitHub for a host other than github.com, or another provider
// for github.com.
func hostProviderOf(host string, v *yaml.Node, reg *forge.Registry) (decl forge.Declaration, reason string) {
	if v == nil {
		return forge.Declaration{}, "provider is required; to keep a switched-off host's bindings manageable, " +
			"add its provider (github for github.com), or delete the entry when nothing is bound there: " +
			"a host with no entry is not read and its references are not recognized"
	}
	name := text(v)
	gitHub := github.Declaration().Name
	p, ok := reg.Provider(name)
	switch {
	case ok && name == gitHub && !isLegacy(host):
		return forge.Declaration{}, fmt.Sprintf("provider %q reads only %s; GitHub Enterprise is not supported", name, legacyHost)
	case ok && name != gitHub && isLegacy(host):
		return forge.Declaration{}, fmt.Sprintf("provider %q cannot read %s; its provider is %s", name, legacyHost, gitHub)
	case ok:
		return p.Declaration(), ""
	}
	return forge.Declaration{}, fmt.Sprintf("provider %q is not one of %s", name, strings.Join(reg.Names(), ", "))
}

// validPath reports whether p is one or more segments of [A-Za-z0-9._-],
// none of them "." or "..".
func validPath(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if !segmentPattern.MatchString(seg) || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// hostTable is the host table settings configure: each enabled host,
// github.com first, then by name; empty when none is.
func hostTable(settings []hostSettings) []forge.Host { return tableOf(settings, true) }

// switchedOff is the hosts settings switch off, in hostTable's order.
func switchedOff(settings []hostSettings) []forge.Host { return tableOf(settings, false) }

// tableOf is the table of the hosts in settings whose Enabled is enabled:
// github.com first, as legacyTableHost names it, then by name.
func tableOf(settings []hostSettings, enabled bool) []forge.Host {
	var out []forge.Host
	for i := range settings {
		s := &settings[i]
		switch {
		case s.Enabled != enabled:
		case isLegacy(s.Name):
			out = append(out, legacyTableHost())
		default:
			out = append(out, forge.Host{Name: s.Name, Provider: s.Provider, Web: s.Web})
		}
	}
	slices.SortFunc(out, func(a, b forge.Host) int {
		if la, lb := isLegacy(a.Name), isLegacy(b.Name); la != lb {
			if la {
				return -1
			}
			return 1
		}
		return byName(a, b)
	})
	return out
}

// legacyTableHost is github.com's entry in a host table: read by GitHub, at
// its web base.
func legacyTableHost() forge.Host {
	h := forge.Host{Name: legacyHost, Provider: github.Declaration().Name}
	h.Web = h.WebBase()
	return h
}

// byName orders hosts by name without regard to case.
func byName(a, b forge.Host) int {
	return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
}

// settingsOf returns the settings of the host named name, compared without
// case; the zero value for a host the block does not hold.
func settingsOf(settings []hostSettings, name string) hostSettings {
	for i := range settings {
		if strings.EqualFold(settings[i].Name, name) {
			return settings[i]
		}
	}
	return hostSettings{}
}

// hostConn is what the cli builds to reach one host: what its provider is
// given, its token source among it, how doctor names that source, and the
// pace its requests go through.
type hostConn struct {
	provider forge.Provider
	// config's Token is set and kept for an interval; its HTTP is built at
	// each opening, by hostConfig.
	config forge.HostConfig
	// source is the token source in doctor's words, reduced.
	source string
	// pace is nil for a provider that reports a budget.
	pace *pace.Limiter
	// memory is what the client keeps of its reads, also in config; nil for
	// a provider whose clients keep none.
	memory  forge.Memory
	caFile  string
	timeout time.Duration
}

// newHostConn builds what p is given to reach h, as s configures it: the
// legacy host the configured GitHub API root, any other its api; the token
// from s's variable or file, else p's own source, checked by
// forge.ValidToken and kept for interval by the time now reads; and for a
// provider that reports no budget, a pace of s's requests per minute
// (defaultPerMinute when s does not set it); and for a provider whose
// clients keep a memory, the one its client keeps; and floor, the daemon's
// budget-floor. Each request is bounded by timeout.
func newHostConn(e edges, p forge.Provider, h forge.Host, s hostSettings, interval, timeout time.Duration, floor int,
	now func() time.Time,
) hostConn {
	decl := p.Declaration()
	c := hostConn{
		provider: p,
		config:   forge.HostConfig{Name: h.Name, Web: h.Web, API: s.API, Run: e.run, BudgetFloor: floor},
		caFile:   s.CAFile,
		timeout:  timeout,
	}
	if isLegacy(h.Name) {
		c.config.API = e.githubAPI
	}
	var src forge.TokenSource
	switch {
	case s.TokenEnv != "":
		src, c.source = variableToken(s.TokenEnv), "the variable "+reduced(s.TokenEnv)
	case s.TokenFile != "":
		src, c.source = fileToken(s.TokenFile), "the file "+reduced(s.TokenFile)
	default:
		src, c.source = providerToken{provider: p, config: c.config}, decl.Title+"'s default source"
	}
	c.config.Token = forge.CachedToken(checkedToken{src: src, source: c.source}, interval, now)
	if decl.Unmetered {
		perMinute := s.PerMinute
		if perMinute < 1 {
			perMinute = defaultPerMinute
		}
		c.pace = pace.New(perMinute)
	}
	if r, ok := p.(forge.Remembering); ok {
		c.memory = r.NewMemory()
		c.config.Memory = c.memory
	}
	return c
}

// hostConfig returns what the provider is given, with its HTTP client: the
// system roots and the ca-file, read again at each call, through the pace
// when there is one. A paced client has no Timeout, which would count the
// wait for a slot; the pace bounds each request it starts by timeout instead.
func (c hostConn) hostConfig() (forge.HostConfig, error) {
	hc := c.config
	var base http.RoundTripper
	if c.caFile != "" {
		t, err := caTransport(c.caFile)
		if err != nil {
			return forge.HostConfig{}, err
		}
		base = t
	}
	if c.pace == nil {
		hc.HTTP = &http.Client{Timeout: c.timeout, Transport: base}
		return hc, nil
	}
	if base == nil {
		base = http.DefaultTransport
	}
	hc.HTTP = &http.Client{Transport: c.pace.Transport(base, c.timeout)}
	return hc, nil
}

// open opens the provider's client, unwrapped, for boundary.Lazy.
func (c hostConn) open() (forge.Client, error) {
	hc, err := c.hostConfig()
	if err != nil {
		return nil, err
	}
	return c.provider.Client(hc)
}

// prepare looks the host's token up, for daemon.Host.Prepare.
func (c hostConn) prepare(ctx context.Context) error {
	_, err := c.config.Token.Token(ctx)
	return err
}

// caTransport returns a transport trusting the system roots and the
// certificates in the PEM file at path.
func caTransport(path string) (*http.Transport, error) {
	pem, err := os.ReadFile(path) //nolint:gosec // the ca-file the user configured
	if err != nil {
		return nil, forge.Mark(fmt.Errorf("reading ca-file %s: %w", path, err), forge.ErrCAFile)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	if !roots.AppendCertsFromPEM(pem) {
		return nil, forge.Mark(fmt.Errorf("ca-file %s holds no certificate", path), forge.ErrCAFile)
	}
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("the default HTTP transport is not an *http.Transport")
	}
	t = t.Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return t, nil
}

// variableToken is the token in the variable it names, trimmed.
type variableToken string

func (e variableToken) Token(context.Context) (string, error) {
	raw, ok := os.LookupEnv(string(e))
	if !ok {
		// A token pasted into token-env is shaped like a variable's name
		// and names no set variable, so this error names none.
		return "", forge.Mark(errors.New("the variable token-env names is not set"), forge.ErrNoToken)
	}
	tok := strings.TrimSpace(raw)
	if tok == "" {
		return "", forge.Mark(fmt.Errorf("token variable %s is empty", string(e)), forge.ErrNoToken)
	}
	return tok, nil
}

// fileToken is the token in the file it names, read whole and trimmed.
type fileToken string

func (f fileToken) Token(context.Context) (string, error) {
	name := string(f)
	file, err := os.Open(name) //nolint:gosec // the token-file the user configured
	if err != nil {
		return "", forge.Mark(fmt.Errorf("reading token file %s: %w", name, err), forge.ErrNoToken)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxTokenFile))
	if err = errors.Join(err, file.Close()); err != nil {
		return "", forge.Mark(fmt.Errorf("reading token file %s: %w", name, err), forge.ErrNoToken)
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", forge.Mark(fmt.Errorf("token file %s is empty", name), forge.ErrNoToken)
	}
	return tok, nil
}

// providerToken is the token the provider's own source for config yields,
// that source made at each lookup through the boundary (boundary.Token), so a
// provider that panics in making it or in asking it fails that lookup.
type providerToken struct {
	provider forge.Provider
	// config has no Token, so the provider gives its default source.
	config forge.HostConfig
}

func (t providerToken) Token(ctx context.Context) (string, error) {
	return boundary.Token(ctx, t.provider, t.config, slog.Default())
}

// checkedToken refuses a token from src that forge.ValidToken does not
// accept, naming src as source and quoting nothing it returned.
type checkedToken struct {
	src    forge.TokenSource
	source string
}

func (c checkedToken) Token(ctx context.Context) (string, error) {
	tok, err := c.src.Token(ctx)
	if err != nil {
		return "", err
	}
	if !forge.ValidToken(tok) {
		return "", forge.Mark(fmt.Errorf("token from %s is not a token", c.source), forge.ErrNoToken)
	}
	return tok, nil
}
