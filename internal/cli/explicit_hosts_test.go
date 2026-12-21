package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// filled is h with each absent list made empty: a list the configuration
// leaves out and one it gives empty are the same to the policy.
func filled(h policy.Host) policy.Host {
	for _, l := range []*[]string{&h.TrustedPaths, &h.WakeLogins, &h.BotLogins, &h.WakeList} {
		if *l == nil {
			*l = []string{}
		}
	}
	return h
}

// noProvider is the reason an entry with no provider is refused.
const noProvider = "provider is required; to keep a switched-off host's bindings manageable, add its provider (github for github.com), or delete the entry when nothing is bound there: a host with no entry is not read and its references are not recognized"

// formA, formB and formOther are the second line of the moved-keys error
// for a YAML file with no github.com entry under hosts, for one with such an
// entry, and for a file of another format, FILE.
const (
	formA = "these keys moved under hosts.github.com; remove them, and put this entry under the file's hosts: key, " +
		"indented as the file's other hosts are, written as a block, one host a line (add hosts: if the file has " +
		"none, and write hosts as a block first if it is written another way):"
	formB = "these keys moved under hosts.github.com; remove them, and replace the file's github.com entry under " +
		"hosts: with this one, at the indentation of the entry it replaces, written as a block, one key a line " +
		"(write hosts as a block first if it is written another way):"
	formOther = "these keys moved under hosts.github.com, and only a YAML configuration file (.yaml or .yml) may " +
		"hold hosts; move the configuration in FILE to a YAML file, without them, and add to it:"
	// formOtherHosts and formOtherEntry are the second line for a file of
	// another format that holds hosts, with no github.com entry there and
	// with one.
	formOtherHosts = "these keys moved under hosts.github.com, and only a YAML configuration file (.yaml or .yml) " +
		"may hold hosts; move the configuration in FILE to a YAML file, without them, writing hosts as a block, one " +
		"host a line, and put this entry under its hosts: key:"
	formOtherEntry = "these keys moved under hosts.github.com, and only a YAML configuration file (.yaml or .yml) " +
		"may hold hosts; move the configuration in FILE to a YAML file, without them, writing hosts as a block, one " +
		"host a line, and replace the github.com entry under its hosts: key with this one:"
)

// manyLogins are 201 logins, one more than the migration prints.
var manyLogins = func() []string {
	out := make([]string, 201)
	for i := range out {
		out[i] = fmt.Sprintf("u%d", i)
	}
	return out
}()

// noHostText is the error for a configuration that names no host on, for
// the config file at name.
func noHostText(name string) string {
	return "no host is configured; add to " + name + ":\nhosts:\n  github.com:\n    provider: github"
}

var _ = Describe("the github.com entry", func() {
	var edges cli.TestEdges

	BeforeEach(func() {
		reg, err := forge.NewRegistry(github.New(), toy.New())
		Expect(err).NotTo(HaveOccurred())
		edges = cli.TestEdges{Run: fakeRunner(""), Registry: reg}
	})

	load := func(ctx context.Context, body string) (cli.Config, error) {
		writeFile(configPath(), body)
		return cli.LoadConfigWith(ctx, edges)
	}

	DescribeTable("gives the policy what the top-level key it replaces gave it",
		func(ctx SpecContext, entry string, old policy.Config) {
			cfg, err := load(ctx, "hosts:\n  github.com:\n    provider: github\n"+entry)
			Expect(err).NotTo(HaveOccurred())

			hosts := cli.ConfiguredPolicyHosts(edges, cfg)

			Expect(hosts).To(HaveLen(1))
			want := policy.HostFromConfig("github.com", "https://github.com", github.Declaration(), old)
			Expect(filled(hosts[0])).To(Equal(filled(want)))
			pol, was := policy.New(hosts, policy.Budgets{}, nil), policy.New([]policy.Host{want}, policy.Budgets{}, nil)
			Expect(pol.WakeAssociations()).To(Equal(was.WakeAssociations()))
		},
		Entry("nothing but the provider: the default wake list and no other list", "",
			policy.Config{WakeAssociations: []string{"OWNER", "MEMBER", "COLLABORATOR"}}),
		Entry("wake, in any case, stored in upper case", "    wake: [any, Bot, first_time_contributor]\n",
			policy.Config{WakeAssociations: []string{"ANY", "BOT", "FIRST_TIME_CONTRIBUTOR"}}),
		Entry("wake with a repeated entry, the first order kept", "    wake: [member, ANY, MEMBER, any]\n",
			policy.Config{WakeAssociations: []string{"MEMBER", "ANY"}}),
		Entry("wake empty", "    wake: []\n", policy.Config{WakeAssociations: []string{}}),
		Entry("trusted", "    trusted: [jhoblitt, rook/rook]\n", policy.Config{
			TrustedRepos: []string{"jhoblitt", "rook/rook"}, WakeAssociations: []string{"OWNER", "MEMBER", "COLLABORATOR"},
		}),
		Entry("wake-logins, as words", "    wake-logins: alice bob\n", policy.Config{
			WakeLogins: []string{"alice", "bob"}, WakeAssociations: []string{"OWNER", "MEMBER", "COLLABORATOR"},
		}),
		Entry("bot-logins", "    bot-logins: [\"renovate[bot]\", renovate-bot]\n", policy.Config{
			BotLogins: []string{"renovate[bot]", "renovate-bot"}, WakeAssociations: []string{"OWNER", "MEMBER", "COLLABORATOR"},
		}),
		Entry("all four", "    wake: [OWNER]\n    trusted: [octo]\n    wake-logins: [alice]\n    bot-logins: [ci-bot]\n",
			policy.Config{
				TrustedRepos: []string{"octo"}, WakeLogins: []string{"alice"}, BotLogins: []string{"ci-bot"},
				WakeAssociations: []string{"OWNER"},
			}),
	)

	It("is listed first in the host table, whatever the case its name is written in", func(ctx SpecContext) {
		cfg, err := load(ctx, "hosts:\n  a.test: {provider: toy}\n  GitHub.com: {provider: github}\n")
		Expect(err).NotTo(HaveOccurred())

		Expect(cli.HostTable(cfg)).To(Equal([]forge.Host{gitHubHost, {Name: "a.test", Provider: "toy", Web: "https://a.test"}}))
	})

	DescribeTable("is refused, naming the host and the reason, whole",
		func(ctx SpecContext, body, want string) {
			_, err := load(ctx, "hosts:\n"+body)

			Expect(err).To(MatchError("invalid configuration: hosts: " + want))
		},
		Entry("with no provider", "  github.com: {enabled: false}\n",
			"github.com: "+noProvider),
		Entry("left empty", "  github.com:\n",
			"github.com: "+noProvider),
		Entry("read by another provider", "  github.com: {provider: toy}\n",
			`github.com: provider "toy" cannot read github.com; its provider is github`),
		Entry("the github provider on another host", "  github.example.test: {provider: github}\n",
			`github.example.test: provider "github" reads only github.com; GitHub Enterprise is not supported`),
		Entry("token-env", "  github.com: {provider: github, token-env: GH_TOKEN}\n",
			"github.com: token-env does not apply to github.com: its token comes from gh, or from CLAUDE_NOTIFY_GITHUB_TOKEN"),
		Entry("token-file", "  github.com: {provider: github, token-file: /run/token}\n",
			"github.com: token-file does not apply to github.com: its token comes from gh, or from CLAUDE_NOTIFY_GITHUB_TOKEN"),
		Entry("web", "  github.com: {provider: github, web: 'https://github.com'}\n",
			"github.com: web does not apply to github.com: its address is fixed, and GitHub Enterprise is not supported"),
		Entry("api", "  github.com: {provider: github, api: 'https://api.github.com'}\n",
			"github.com: api does not apply to github.com: its address is fixed, and GitHub Enterprise is not supported"),
		Entry("ca-file", "  github.com: {provider: github, ca-file: /etc/ca.pem}\n",
			"github.com: ca-file does not apply to github.com: it is reached with the system's certificates"),
		Entry("requests-per-minute", "  github.com: {provider: github, requests-per-minute: 30}\n",
			"github.com: requests-per-minute does not apply to github.com: its pace is GitHub's own budget"),
		Entry("a wake entry GitHub does not declare", "  github.com: {provider: github, wake: [OWNER, maintainer]}\n",
			`github.com: wake: invalid wake association: "maintainer" is not one of `+
				"OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, FIRST_TIME_CONTRIBUTOR, FIRST_TIMER, MANNEQUIN, NONE, ANY or BOT"),
		Entry("a trusted entry that is not owner or owner/name", "  github.com: {provider: github, trusted: [ok, o/r/x]}\n",
			`github.com: trusted entry "o/r/x" is not an owner or owner/name`),
		Entry("a trusted owner that is not a login", "  github.com: {provider: github, trusted: ['-o']}\n",
			`github.com: trusted entry "-o" is not an owner or owner/name`),
		Entry("a wake login that is not a GitHub login", "  github.com: {provider: github, wake-logins: [alice, bob@example.com]}\n",
			`github.com: wake-logins entry "bob@example.com" is not a GitHub login`),
		Entry("a bot login that is not a GitHub login", "  github.com: {provider: github, bot-logins: ['renovate[bot]', a--b]}\n",
			`github.com: bot-logins entry "a--b" is not a GitHub login`),
	)

	It("lists github among the providers a host may name", func(ctx SpecContext) {
		_, err := load(ctx, "hosts:\n  toy.test: {provider: nope}\n")

		Expect(err).To(MatchError(`invalid configuration: hosts: toy.test: provider "nope" is not one of github, toy`))
	})
})

var _ = Describe("a top-level key that moved under hosts.github.com", func() {
	DescribeTable("in the file, is one error that prints github.com's complete entry, which, applied as it says, "+
		"gives github.com the policy the old file gave it",
		func(ctx SpecContext, name, body, moved, form, block, notes string) {
			file := writeFile(filepath.Join(home, name), body)

			_, err := cli.LoadConfig(ctx, "--config", file)

			want := "invalid configuration: in " + file + ", " + moved +
				"; github.com is read only when the hosts block names it\n" +
				strings.ReplaceAll(form, "FILE", file) + "\n" + block
			if notes != "" {
				want += "\n" + notes
			}
			Expect(err).To(MatchError(want))

			migrated := applyMigration(err.Error(), file)
			cfg, err := cli.LoadConfig(ctx, "--config", migrated)
			Expect(err).NotTo(HaveOccurred(), "the migrated file:\n%s", readFile(migrated))
			hosts := cli.ConfiguredPolicyHosts(cli.TestEdges{}, cfg)
			read, was := previousGitHub(file)
			i := slices.IndexFunc(hosts, func(h policy.Host) bool { return h.Name == "github.com" })
			if !read {
				Expect(i).To(Equal(-1), "github.com was not read")
				return
			}
			Expect(i).To(BeNumerically(">=", 0), "github.com is read")
			Expect(filled(hosts[i])).To(Equal(filled(was)))
		},
		Entry("wake-associations", "a.yaml", "wake-associations: [owner, any, bot]\n",
			"wake-associations is now hosts.github.com.wake", formA,
			"  github.com:\n    provider: github\n    wake: [OWNER, ANY, BOT]", ""),
		Entry("wake-associations empty", "a.yaml", "wake-associations: []\n",
			"wake-associations is now hosts.github.com.wake", formA, "  github.com:\n    provider: github\n    wake: []", ""),
		Entry("trusted-repos", "a.yaml", "trusted-repos: [jhoblitt, rook/rook]\n",
			"trusted-repos is now hosts.github.com.trusted", formA,
			"  github.com:\n    provider: github\n    trusted: [jhoblitt, rook/rook]", ""),
		Entry("wake-logins, as words", "a.yaml", "wake-logins: alice bob\n",
			"wake-logins is now hosts.github.com.wake-logins", formA,
			"  github.com:\n    provider: github\n    wake-logins: [alice, bob]", ""),
		Entry("bot-logins", "a.yaml", "bot-logins: [\"renovate[bot]\", ci-bot]\n",
			"bot-logins is now hosts.github.com.bot-logins", formA,
			"  github.com:\n    provider: github\n    bot-logins: ['renovate[bot]', ci-bot]", ""),
		Entry("all four, in the entry's order", "a.yaml",
			"interval: 2m\nbot-logins: [ci-bot]\ntrusted-repos: [octo]\nwake-associations: [OWNER]\nwake-logins: [alice]\n",
			"wake-associations is now hosts.github.com.wake, trusted-repos is now hosts.github.com.trusted, "+
				"wake-logins is now hosts.github.com.wake-logins, bot-logins is now hosts.github.com.bot-logins", formA,
			"  github.com:\n    provider: github\n    wake: [OWNER]\n    trusted: [octo]\n    wake-logins: [alice]\n"+
				"    bot-logins: [ci-bot]", ""),
		Entry("values that are not valid, named with no value", "a.yaml",
			"wake-associations: [OWNER, maintainer]\ntrusted-repos: [octo]\nbot-logins: [a--b]\n",
			"wake-associations is now hosts.github.com.wake, trusted-repos is now hosts.github.com.trusted, "+
				"bot-logins is now hosts.github.com.bot-logins", formA,
			"  github.com:\n    provider: github\n    trusted: [octo]",
			"wake-associations holds a value that is not valid, so the entry leaves it out: "+
				"set hosts.github.com.wake yourself\n"+
				"bot-logins holds a value that is not valid, so the entry leaves it out: set hosts.github.com.bot-logins yourself"),
		Entry("a key left null", "a.yaml", "wake-logins:\ninterval: 2m\n",
			"wake-logins is now hosts.github.com.wake-logins", formA, "  github.com:\n    provider: github", ""),
		Entry("a list of more than 200 entries", "a.yaml", "wake-logins: ["+strings.Join(manyLogins, ", ")+"]\n",
			"wake-logins is now hosts.github.com.wake-logins", formA,
			"  github.com:\n    provider: github\n    wake-logins: ["+strings.Join(manyLogins[:200], ", ")+"]",
			"wake-logins has more than 200 entries, so the entry holds its first 200: "+
				"add the rest to hosts.github.com.wake-logins yourself"),
		Entry("a TOML file", "config.toml", "interval = \"2m\"\nwake-associations = [\"OWNER\", \"MEMBER\"]\n"+
			"trusted-repos = [\"octo\"]\n",
			"wake-associations is now hosts.github.com.wake, trusted-repos is now hosts.github.com.trusted", formOther,
			"hosts:\n  github.com:\n    provider: github\n    wake: [OWNER, MEMBER]\n    trusted: [octo]", ""),
		Entry("a JSON file that holds hosts", "config.json",
			`{"interval": "2m", "hosts": {"gitlab.example.test": {"provider": "gitlab"}}, "wake-logins": ["alice"]}`,
			"wake-logins is now hosts.github.com.wake-logins", formOtherHosts,
			"  github.com:\n    provider: github\n    wake-logins: [alice]", ""),
		Entry("a JSON file whose hosts switch github.com off", "config.json",
			`{"hosts": {"github.com": {"enabled": false, "wake-logins": ["bob"]}, "gitlab.example.test": {"provider": "gitlab"}}, `+
				`"wake-logins": ["alice"], "bot-logins": ["ci-bot"]}`,
			"wake-logins is now hosts.github.com.wake-logins, bot-logins is now hosts.github.com.bot-logins", formOtherEntry,
			"  github.com:\n    provider: github\n    enabled: false\n    wake-logins: [bob]\n    bot-logins: [ci-bot]",
			"wake-logins is dropped, as the github.com entry already sets wake-logins, whose value the entry keeps"),
		Entry("an anchor only moved keys use", "a.yaml", "wake-logins: &people [alice]\nbot-logins: *people\n",
			"wake-logins is now hosts.github.com.wake-logins, bot-logins is now hosts.github.com.bot-logins", formA,
			"  github.com:\n    provider: github\n    wake-logins: [alice]\n    bot-logins: [alice]", ""),
		Entry("a hosts block with another host", "a.yaml",
			"wake-associations: [owner, bot]\nhosts:\n    gitlab.example.test:\n        provider: gitlab\ntrusted-repos: [octo]\n",
			"wake-associations is now hosts.github.com.wake, trusted-repos is now hosts.github.com.trusted", formA,
			"  github.com:\n    provider: github\n    wake: [OWNER, BOT]\n    trusted: [octo]", ""),
		Entry("hosts: ~", "a.yaml", "hosts: ~\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formA,
			"  github.com:\n    provider: github\n    wake-logins: [alice]", ""),
		Entry("hosts: []", "a.yaml", "hosts: []\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formA,
			"  github.com:\n    provider: github\n    wake-logins: [alice]", ""),
		Entry("a hosts block in flow style with no github.com entry", "a.yaml",
			"hosts: {gitlab.example.test: {provider: gitlab}}\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formA,
			"  github.com:\n    provider: github\n    wake-logins: [alice]", ""),
		Entry("an entry switched off", "a.yaml",
			"hosts:\n  github.com:\n    enabled: false\n  gitlab.example.test:\n    provider: gitlab\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formB,
			"  github.com:\n    provider: github\n    enabled: false\n    wake-logins: [alice]", ""),
		Entry("an entry that holds a moved key as null", "a.yaml",
			"hosts:\n  github.com:\n    provider: github\n    wake-logins:\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formB,
			"  github.com:\n    provider: github\n    wake-logins: [alice]", ""),
		Entry("an entry with a null provider", "a.yaml", "hosts:\n  github.com:\n    provider:\nbot-logins: [ci-bot]\n",
			"bot-logins is now hosts.github.com.bot-logins", formB,
			"  github.com:\n    provider: github\n    bot-logins: [ci-bot]", ""),
		Entry("an entry that already sets a moved key, and another", "a.yaml",
			"hosts:\n  github.com:\n    provider: github\n    wake: [OWNER]\n    trusted: [octo]\n"+
				"wake-associations: [any]\nbot-logins: [ci-bot]\n",
			"wake-associations is now hosts.github.com.wake, bot-logins is now hosts.github.com.bot-logins", formB,
			"  github.com:\n    provider: github\n    wake: [OWNER]\n    trusted: [octo]\n    bot-logins: [ci-bot]",
			"wake-associations is dropped, as the github.com entry already sets wake, whose value the entry keeps"),
		Entry("an entry whose enabled is not true or false, which the entry leaves out", "a.yaml",
			"hosts:\n  github.com:\n    enabled: maybe\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formB,
			"  github.com:\n    provider: github\n    wake-logins: [alice]", ""),
		Entry("an entry whose own value is not valid", "a.yaml",
			"hosts:\n  github.com:\n    wake-logins: [a--b]\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formB,
			"  github.com:\n    provider: github\n    wake-logins: [alice]",
			"the github.com entry's wake-logins holds a value that is not valid, so the entry leaves it out"),
		Entry("an entry in flow style", "a.yaml", "hosts:\n  github.com: {enabled: true, wake-logins: [bob]}\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formB,
			"  github.com:\n    provider: github\n    enabled: true\n    wake-logins: [bob]",
			"wake-logins is dropped, as the github.com entry already sets wake-logins, whose value the entry keeps"),
		Entry("a hosts block in flow style holding the entry", "a.yaml",
			"hosts: {github.com: {enabled: false}, gitlab.example.test: {provider: gitlab}}\nwake-logins: [alice]\n",
			"wake-logins is now hosts.github.com.wake-logins", formB,
			"  github.com:\n    provider: github\n    enabled: false\n    wake-logins: [alice]", ""),
		Entry("github.com: ~", "a.yaml", "hosts:\n  github.com: ~\nwake-associations: [member]\n",
			"wake-associations is now hosts.github.com.wake", formB,
			"  github.com:\n    provider: github\n    wake: [MEMBER]", ""),
		Entry("GitHub.com", "a.yaml", "hosts:\n  GitHub.com:\n    enabled: true\ntrusted-repos: [octo]\n",
			"trusted-repos is now hosts.github.com.trusted", formB,
			"  github.com:\n    provider: github\n    enabled: true\n    trusted: [octo]", ""),
	)

	DescribeTable("in a YAML file whose parts it removes hold an anchor used elsewhere, says to write the anchor's "+
		"value in its aliases' places first, without which the file would not load",
		func(ctx SpecContext, body, note string) {
			file := writeFile(filepath.Join(home, "a.yaml"), body)

			_, err := cli.LoadConfig(ctx, "--config", file)

			Expect(err).To(MatchError(HaveSuffix("\n" + note)))
			msg := err.Error()
			_, err = cli.LoadConfig(ctx, "--config", applyLiterally(msg, file, false))
			Expect(err).To(MatchError(ContainSubstring("unknown anchor")), "without the note's step")
			_, err = cli.LoadConfig(ctx, "--config", applyLiterally(msg, file, true))
			Expect(err).NotTo(HaveOccurred(), "with it")
		},
		Entry("an anchor on a moved key's value", "wake-logins: &people [alice]\nhosts:\n"+
			"  gitlab.example.test:\n    provider: gitlab\n    wake-logins: *people\n",
			"&people is on a part of the file these steps remove, and *people uses it elsewhere: "+
				"first write its value in place of each *people"),
		Entry("an anchor in the github.com entry it replaces", "hosts:\n  github.com:\n    provider: github\n"+
			"    bot-logins: &bots [ci-bot]\n  gitlab.example.test:\n    provider: gitlab\n    bot-logins: *bots\n"+
			"wake-logins: [alice]\n",
			"&bots is on a part of the file these steps remove, and *bots uses it elsewhere: "+
				"first write its value in place of each *bots"),
	)

	It("beside the file's other errors, is one error", func(ctx SpecContext) {
		writeFile(configPath(), "bot-logins: [ci-bot]\nintervall: 3m\ntrusted-repos: [octo]\n")

		_, err := cli.LoadConfig(ctx)

		Expect(err).To(MatchError(ContainSubstring(`unknown key "intervall"`)))
		Expect(strings.Count(err.Error(), "these keys moved under hosts.github.com")).To(Equal(1))
	})

	DescribeTable("as an environment variable set to anything, is an error naming no value",
		func(ctx SpecContext, variable, value, key string) {
			GinkgoT().Setenv(variable, value)

			_, err := cli.LoadConfig(ctx)

			Expect(err).To(MatchError("invalid configuration: " + variable +
				" is no longer read; set hosts.github.com." + key + " in the configuration file"))
		},
		Entry("wake-associations", "CLAUDE_NOTIFY_WAKE_ASSOCIATIONS", "any", "wake"),
		Entry("trusted-repos", "CLAUDE_NOTIFY_TRUSTED_REPOS", "octo", "trusted"),
		Entry("wake-logins", "CLAUDE_NOTIFY_WAKE_LOGINS", "alice", "wake-logins"),
		Entry("bot-logins, empty", "CLAUDE_NOTIFY_BOT_LOGINS", "", "bot-logins"),
	)
})

var _ = Describe("a configuration whose one host is not github.com", func() {
	It("starts the daemon, which reads its host and no GitHub thread, and refuses a GitHub reference", func(ctx SpecContext) {
		GinkgoT().Setenv("CLAUDE_NOTIFY_INTERVAL", "100ms")
		gh := newFakeGitHub(nil)
		p := toy.New()
		tr := p.Reader("toy.test")
		tr.SetAccount("toy-me", nil)
		onToy := forge.ThreadRef{Host: "toy.test", Repo: "fleet/east", Space: "change", Number: 5}
		tr.Put(forge.Detection{Ref: onToy, NodeID: "T_5", RepoID: "R_fleet", Kind: forge.Change, State: "active"}, forge.Content{})
		reg, err := forge.NewRegistry(github.New(), p)
		Expect(err).NotTo(HaveOccurred())
		edges := cli.TestEdges{Run: fakeRunner(""), GitHubAPI: gh.URL, Registry: reg}
		state := filepath.Join(home, "state", "claude-notify")
		store, _, err := registry.Open(state)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Bind(registry.Binding{
			Thread: forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 1}, NodeID: "PR_1", RepoID: "R_1",
			Kind: forge.Change, Session: "s1", Role: registry.Subscriber, Origin: registry.OriginCommand,
		})).To(Succeed())
		Expect(store.Close()).To(Succeed())
		writeFile(configPath(), "hosts:\n  toy.test: {provider: toy}\n")
		runCtx, stop := context.WithCancel(ctx)
		logs := &syncBuffer{}
		done := make(chan error, 1)
		go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, logs) }()
		DeferCleanup(func() {
			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		})
		Eventually(func() error {
			_, callErr := control.Call(ctx, control.SocketPath(runtimeDir()), control.Request{Op: control.OpStatus})
			return callErr
		}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())

		Expect(cli.RunWith(ctx, edges, []string{"subscribe", "toy.test/fleet/east!5", "--session", "s2"},
			nil, &syncBuffer{}, &syncBuffer{})).To(Succeed())
		Eventually(tr.Calls).WithTimeout(timeout).WithPolling(polling).Should(ContainElement(HavePrefix("Detect")))
		err = cli.RunWith(ctx, edges, []string{"subscribe", "octo/repo#2", "--session", "s2"}, nil, &syncBuffer{}, &syncBuffer{})

		Expect(err).To(MatchError(ContainSubstring("not a thread reference")))
		Expect(gh.received()).To(BeEmpty(), "no request to GitHub, for the account or the github.com binding")
		Expect(logs.String()).To(MatchRegexp(`"msg":"daemon started".*"account":""`))
		Expect(logs.String()).NotTo(ContainSubstring(`"github.com":{`))
	})
})

var _ = Describe("a configuration that names no host", func() {
	DescribeTable("refuses the daemon before it takes the socket, doctor's config check, and a binding command "+
		"before it asks the daemon",
		func(ctx SpecContext, body *string) {
			if body == nil {
				Expect(os.Remove(configPath())).To(Succeed())
			} else {
				writeFile(configPath(), *body)
			}
			gh := newFakeGitHub(nil)
			edges := cli.TestEdges{Run: fakeRunner(""), GitHubAPI: gh.URL}

			err := cli.RunWith(ctx, edges, []string{"daemon"}, nil, &syncBuffer{}, &syncBuffer{})
			Expect(err).To(MatchError(noHostText(configPath())))
			Expect(filepath.Dir(control.SocketPath(runtimeDir()))).NotTo(BeADirectory(), "the socket was not taken")

			var stdout bytes.Buffer
			err = cli.RunWith(ctx, edges, []string{"doctor"}, nil, &stdout, &bytes.Buffer{})
			Expect(err).To(MatchError(ContainSubstring("some checks failed")))
			Expect(stdout.String()).To(HavePrefix("fail config: " + noHostText(configPath()) + "\nfail control socket: "))
			Expect(stdout.String()).To(ContainSubstring("\nwarn hooks: "))
			Expect(stdout.String()).To(ContainSubstring("\nfail live listing: "))
			Expect(stdout.String()).NotTo(ContainSubstring("token"))
			Expect(gh.received()).To(BeEmpty())

			fake := startDaemon(func(control.Request) control.Response { return control.Response{OK: true} })
			for _, args := range [][]string{
				{"subscribe", "octo/repo#1", "--session", "s1"},
				{"unsubscribe", "octo/repo#1", "--session", "s1"},
				{"assign", "octo/repo#1", "s1"},
			} {
				Expect(cli.RunWith(ctx, edges, args, nil, &syncBuffer{}, &syncBuffer{})).
					To(MatchError(noHostText(configPath())), "%v", args)
			}
			Expect(fake.HandleCallCount()).To(BeZero())
		},
		Entry("no file", nil),
		Entry("no hosts block", new("interval: 2m\n")),
		Entry("an empty block", new("hosts:\n  # github.com: {provider: github}\n")),
		Entry("every entry off", new("hosts:\n  github.com: {provider: github, enabled: false}\n  toy.test: {provider: gitlab, enabled: false}\n")),
	)

	It("names the file --config names", func(ctx SpecContext) {
		other := writeFile(filepath.Join(home, "other.yaml"), "interval: 2m\n")

		err := cli.RunWith(ctx, cli.TestEdges{}, []string{"daemon", "--config", other}, nil, &syncBuffer{}, &syncBuffer{})

		Expect(err).To(MatchError(noHostText(other)))
	})

	It("says a file of another format cannot name one", func(ctx SpecContext) {
		other := writeFile(filepath.Join(home, "config.json"), `{"interval": "2m"}`)

		err := cli.RunWith(ctx, cli.TestEdges{}, []string{"daemon", "--config", other}, nil, &syncBuffer{}, &syncBuffer{})

		Expect(err).To(MatchError("no host is configured, and only a YAML configuration file (.yaml or .yml) may hold hosts; " +
			"move the configuration in " + other + " to a YAML file and add to it:\nhosts:\n  github.com:\n    provider: github"))
	})

	DescribeTable("leaves a hook silent, exit 0, and the context hooks' line when the daemon cannot be reached as it was",
		func(ctx SpecContext, body, event, want string) {
			writeFile(configPath(), body)
			GinkgoT().Setenv("CLAUDE_NOTIFY_WAKE_LOGINS", "alice")
			var stdout, stderr bytes.Buffer

			Expect(cli.RunWith(ctx, cli.TestEdges{}, []string{"hook", event}, strings.NewReader(`{"session_id":"s"}`),
				&stdout, &stderr)).To(Succeed())

			Expect(stdout.String()).To(Equal(want))
			Expect(stderr.String()).To(BeEmpty())
		},
		Entry("session-start, no host", "interval: 2m\n", "session-start", harnessJSON("SessionStart", cli.UnreachableLine)),
		Entry("user-prompt-submit, an old key", "wake-logins: [alice]\n", "user-prompt-submit",
			harnessJSON("UserPromptSubmit", cli.UnreachableLine)),
		Entry("stop, an old key", "wake-logins: [alice]\n", "stop", ""),
	)

	DescribeTable("leaves the post-tool-use hook silent, exit 0, nominating nothing",
		func(ctx SpecContext, body *string) {
			if body == nil {
				Expect(os.Remove(configPath())).To(Succeed())
			} else {
				writeFile(configPath(), *body)
			}
			h := startDaemon(func(control.Request) control.Response { return control.Response{OK: true} })
			var stdout, stderr bytes.Buffer

			Expect(cli.RunWith(ctx, cli.TestEdges{}, []string{"hook", "post-tool-use"},
				strings.NewReader(`{"session_id":"s","tool_response":"https://github.com/octo/repo/pull/5"}`),
				&stdout, &stderr)).To(Succeed())

			Expect(h.HandleCallCount()).To(BeZero())
			Expect(stdout.String()).To(BeEmpty())
			Expect(stderr.String()).To(BeEmpty())
		},
		Entry("no file", nil),
		Entry("no hosts block", new("interval: 2m\n")),
		Entry("an old configuration", new("wake-logins: [alice]\ntrusted-repos: [octo]\n")),
	)

	It("shows doctor both the missing host and another configuration error", func(ctx SpecContext) {
		writeFile(configPath(), "interval: soon\n")
		var stdout bytes.Buffer

		Expect(cli.RunWith(ctx, cli.TestEdges{Run: fakeRunner("")}, []string{"doctor"}, nil, &stdout, &bytes.Buffer{})).
			To(MatchError(ContainSubstring("some checks failed")))

		Expect(stdout.String()).To(HavePrefix(`fail config: invalid configuration: interval "soon" is not a duration` + "\n" +
			noHostText(configPath()) + "\nfail control socket: "))
	})
})

// readFile is the content of the file at name.
func readFile(name string) string {
	GinkgoHelper()
	raw, err := os.ReadFile(name)
	Expect(err).NotTo(HaveOccurred())
	return string(raw)
}

// applyMigration applies the moved-keys error msg to the config file old
// as its second line says, and returns the migrated file. In a YAML file it
// removes the old keys and puts the entry printed under hosts, in place of
// any github.com entry when the line says to replace it; hosts written as
// anything but a map is written as one, keeping the hosts it held. A file of
// another format is written as YAML without the old keys, and then the block
// printed is added after it as text, or, when the line says to put the entry
// under its hosts, the entry is put there.
func applyMigration(msg, old string) string {
	GinkgoHelper()
	lines := strings.Split(msg, "\n")
	Expect(len(lines)).To(BeNumerically(">=", 3), msg)
	var block []string
	for _, l := range lines[2:] {
		if !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "hosts:") {
			break
		}
		block = append(block, l)
	}
	oldKeys := []string{"wake-associations", "trusted-repos", "wake-logins", "bot-logins"}
	doc := map[string]any{}
	switch instruction := lines[1]; instruction {
	case strings.ReplaceAll(formOther, "FILE", old):
		raw, err := yaml.Marshal(otherFormat(old, oldKeys))
		Expect(err).NotTo(HaveOccurred())
		return writeFile(filepath.Join(home, "migrated.yaml"), string(raw)+strings.Join(block, "\n")+"\n")
	case strings.ReplaceAll(formOtherHosts, "FILE", old), strings.ReplaceAll(formOtherEntry, "FILE", old):
		doc = otherFormat(old, oldKeys)
		replaced := putPrinted(doc, block)
		Expect(replaced).To(Equal(map[bool]int{false: 0, true: 1}[strings.Contains(instruction, "replace")]),
			"the line fits the file")
	case formA, formB:
		Expect(yaml.Unmarshal([]byte(readFile(old)), &doc)).To(Succeed())
		for _, k := range oldKeys {
			delete(doc, k)
		}
		Expect(putPrinted(doc, block)).To(Equal(map[string]int{formA: 0, formB: 1}[instruction]), "the line fits the file")
	default:
		Fail("an instruction the spec cannot apply: " + instruction)
	}
	raw, err := yaml.Marshal(doc)
	Expect(err).NotTo(HaveOccurred())
	return writeFile(filepath.Join(home, "migrated.yaml"), string(raw))
}

// anchorNote is a line of the moved-keys error that asks for an anchor's
// value to be written in place of its aliases; it captures the anchor.
var anchorNote = regexp.MustCompile(`^&(\S+) is on a part of the file these steps remove`)

// applyLiterally follows the moved-keys error msg on the YAML file old, on
// the file's own nodes, as a person editing it would: when follow is set it
// first writes each anchor's value in place of its aliases as a note asks;
// then it removes the old keys and puts the entry printed under hosts, in
// place of the github.com entry when the line says to replace it. It
// returns the file written.
func applyLiterally(msg, old string, follow bool) string {
	GinkgoHelper()
	lines := strings.Split(msg, "\n")
	var doc yaml.Node
	Expect(yaml.Unmarshal([]byte(readFile(old)), &doc)).To(Succeed())
	if follow {
		for _, l := range lines {
			if m := anchorNote.FindStringSubmatch(l); m != nil {
				inlineAnchor(&doc, m[1])
			}
		}
	}
	oldKeys := []string{"wake-associations", "trusted-repos", "wake-logins", "bot-logins"}
	top := doc.Content[0]
	var (
		kept  []*yaml.Node
		hosts *yaml.Node
	)
	for i := 0; i+1 < len(top.Content); i += 2 {
		switch k := top.Content[i].Value; {
		case slices.Contains(oldKeys, k):
			continue
		case k == "hosts":
			hosts = top.Content[i+1]
		}
		kept = append(kept, top.Content[i], top.Content[i+1])
	}
	top.Content = kept
	Expect(hosts).NotTo(BeNil())
	if lines[1] == formB {
		var entries []*yaml.Node
		for i := 0; i+1 < len(hosts.Content); i += 2 {
			if hosts.Content[i].Value != "github.com" {
				entries = append(entries, hosts.Content[i], hosts.Content[i+1])
			}
		}
		hosts.Content = entries
	} else {
		Expect(lines[1]).To(Equal(formA))
	}
	var block []string
	for _, l := range lines[2:] {
		if !strings.HasPrefix(l, " ") {
			break
		}
		block = append(block, l)
	}
	var printed yaml.Node
	Expect(yaml.Unmarshal([]byte("hosts:\n"+strings.Join(block, "\n")), &printed)).To(Succeed())
	hosts.Content = append(hosts.Content, printed.Content[0].Content[1].Content...)
	raw, err := yaml.Marshal(&doc)
	Expect(err).NotTo(HaveOccurred())
	return writeFile(filepath.Join(home, "literal.yaml"), string(raw))
}

// inlineAnchor writes the value the anchor named name marks in place of each
// alias of it in n.
func inlineAnchor(n *yaml.Node, name string) {
	var (
		marked  *yaml.Node
		aliases []*yaml.Node
	)
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		switch {
		case n.Kind == yaml.AliasNode && n.Value == name:
			aliases = append(aliases, n)
		case n.Anchor == name:
			marked = n
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	Expect(marked).NotTo(BeNil(), "the anchor %s", name)
	for _, a := range aliases {
		*a = *marked
		a.Anchor = ""
	}
}

// otherFormat is the config file old, of a format other than YAML, without
// the keys in drop: a JSON file read by its own decoder, which keeps a host's
// name whole, and any other read by viper.
func otherFormat(old string, drop []string) map[string]any {
	GinkgoHelper()
	doc := map[string]any{}
	if filepath.Ext(old) == ".json" {
		Expect(json.Unmarshal([]byte(readFile(old)), &doc)).To(Succeed())
	} else {
		v := viper.New()
		v.SetConfigFile(old)
		Expect(v.ReadInConfig()).To(Succeed())
		maps.Copy(doc, v.AllSettings())
	}
	for _, k := range drop {
		delete(doc, k)
	}
	return doc
}

// putPrinted puts the github.com entry of block, printed under hosts, into
// doc's hosts, written as a map, in place of any github.com entry there, and
// returns how many it replaced.
func putPrinted(doc map[string]any, block []string) int {
	GinkgoHelper()
	var printed map[string]map[string]any
	Expect(yaml.Unmarshal([]byte("hosts:\n"+strings.Join(block, "\n")), &printed)).To(Succeed())
	hosts, ok := doc["hosts"].(map[string]any)
	if !ok {
		hosts = map[string]any{}
	}
	had := 0
	for k := range hosts {
		if strings.EqualFold(k, "github.com") {
			had++
			delete(hosts, k)
		}
	}
	maps.Copy(hosts, printed["hosts"])
	doc["hosts"] = hosts
	return had
}

// previousGitHub reads the file at name as the release before the hosts
// block named github.com read it (internal/cli/config.go at f357ffe):
// whether github.com was read, and its policy from the four top-level keys,
// each value that is not valid taken as absent, a list cut to the 200
// entries the migration prints; and for a key github.com's own entry sets
// to a valid value, that value, which the migration keeps.
func previousGitHub(name string) (read bool, h policy.Host) {
	GinkgoHelper()
	v := viper.New()
	v.SetConfigFile(name)
	Expect(v.ReadInConfig()).To(Succeed())
	var entry map[string]any
	if hosts, ok := v.Get("hosts").(map[string]any); ok {
		for k, e := range hosts {
			if m, isMap := e.(map[string]any); isMap && strings.EqualFold(k, "github.com") {
				entry = m
			}
		}
	}
	words := func(x any) []string {
		switch x := x.(type) {
		case []any:
			out := make([]string, len(x))
			for i, e := range x {
				out[i] = fmt.Sprint(e)
			}
			return out
		case string:
			return strings.Fields(x)
		}
		return nil
	}
	valid := func(key string, l []string) ([]string, bool) {
		if key == "wake" {
			wake, err := policy.ParseWakeList(github.Declaration(), l)
			return wake, err == nil
		}
		for _, e := range l {
			ok := github.ValidLogin(e)
			if key == "trusted" {
				owner, repo, hasRepo := strings.Cut(e, "/")
				ok = github.ValidOwner(owner) && (!hasRepo || github.ValidRepoName(repo))
			}
			if !ok {
				return nil, false
			}
		}
		return l, true
	}
	lists := map[string][]string{"wake": github.Declaration().DefaultWake}
	for old, key := range map[string]string{
		"wake-associations": "wake", "trusted-repos": "trusted", "wake-logins": "wake-logins", "bot-logins": "bot-logins",
	} {
		if v.Get(old) != nil {
			if l, ok := valid(key, v.GetStringSlice(old)); ok {
				lists[key] = l[:min(len(l), 200)]
			}
		}
		if e, set := entry[key]; set && e != nil {
			if l, ok := valid(key, words(e)); ok {
				lists[key] = l
			}
		}
	}
	enabled, set := entry["enabled"].(bool)
	return !set || enabled, policy.HostFromConfig("github.com", "https://github.com", github.Declaration(), policy.Config{
		TrustedRepos: lists["trusted"], WakeLogins: lists["wake-logins"], BotLogins: lists["bot-logins"],
		WakeAssociations: lists["wake"],
	})
}
