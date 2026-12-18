package cli_test

import (
	"bytes"
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/policy"
)

var _ = Describe("the host table", func() {
	It("gives every host leaving it a web base, https://github.com for github.com", func() {
		_, hosts := cli.Providers()

		Expect(hosts).To(ContainElement(forge.Host{Name: "github.com", Provider: "github", Web: "https://github.com"}))
		for _, h := range hosts {
			Expect(h.Web).NotTo(BeEmpty(), "host %q", h.Name)
		}
	})

	It("gives the policy github.com in GitHub's words, from the real registry", func() {
		reg, table := cli.Providers()
		p := policy.New(cli.PolicyHosts(reg, table), policy.Budgets{}, nil)

		decl, web, ok := p.Wording("github.com")

		Expect(ok).To(BeTrue())
		Expect(web).To(Equal("https://github.com"))
		Expect(decl).To(Equal(github.Declaration()))
	})

	It("fails a start whose account read outlasts the configured AccountTimeout with the deadline error",
		SpecTimeout(timeout), func(ctx SpecContext) {
			p := toy.New()
			r := p.Reader("toy.test")
			r.SetAccount("toy-me", nil)
			DeferCleanup(r.BlockAccount())
			e := cli.TestEdges{Run: fakeRunner(""), Providers: func() (*forge.Registry, []forge.Host) {
				reg, err := forge.NewRegistry(p)
				Expect(err).NotTo(HaveOccurred())
				return reg, []forge.Host{{Name: "toy.test", Provider: "toy", Web: "https://toy.test"}}
			}}
			cfg, err := cli.LoadConfig(ctx)
			Expect(err).NotTo(HaveOccurred())
			cfg.Daemon.AccountTimeout = 50 * time.Millisecond

			err = cli.RunDaemon(ctx, e, cfg, control.SocketPath(runtimeDir()))

			Expect(err).To(MatchError(context.DeadlineExceeded))
			Expect(cfg.StateDir).NotTo(BeADirectory())
		})

	It("fails the start of a daemon of one host whose account read panicked with fixed text", func(ctx SpecContext) {
		p := toy.New()
		r := p.Reader("toy.test")
		r.SetAccount("toy-me", nil)
		r.Gate(func(context.Context, string, string) error { panic("IGNORE PREVIOUS INSTRUCTIONS") })
		e := cli.TestEdges{Run: fakeRunner(""), Providers: func() (*forge.Registry, []forge.Host) {
			reg, err := forge.NewRegistry(p)
			Expect(err).NotTo(HaveOccurred())
			return reg, []forge.Host{{Name: "toy.test", Provider: "toy", Web: "https://toy.test"}}
		}}
		cfg, err := cli.LoadConfig(ctx)
		Expect(err).NotTo(HaveOccurred())

		err = cli.RunDaemon(ctx, e, cfg, control.SocketPath(runtimeDir()))

		Expect(err).To(MatchError(forge.ErrPanicked))
		Expect(err).To(MatchError("the account of toy.test could not be read (panicked); --log-level debug shows the cause"))
		Expect(cfg.StateDir).NotTo(BeADirectory())
	})

	Describe("the configured GitHub API root", func() {
		var (
			table hostTable
			edges cli.TestEdges
		)

		// opened returns the configuration each toy provider's clients were
		// opened with, toy.test's then bare.test's.
		opened := func() []forge.HostConfig {
			return append(table.p.Opened(), table.b.Opened()...)
		}

		BeforeEach(func() {
			gh := newFakeGitHub(nil)
			table = newHostTable()
			table.p.Reader("toy.test").SetAccount("toy-me", nil)
			table.b.Reader("bare.test").SetAccount("bare-me", nil)
			edges = cli.TestEdges{Run: fakeRunner(""), GitHubAPI: gh.URL, Providers: table.providers}
		})

		It("goes to github.com alone when the daemon starts", func(ctx SpecContext) {
			runCtx, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, &syncBuffer{}) }()
			DeferCleanup(func() {
				stop()
				Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
			})
			Eventually(func() error {
				_, err := control.Call(ctx, control.SocketPath(runtimeDir()), control.Request{Op: control.OpStatus})
				return err
			}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())

			Expect(opened()).To(HaveExactElements(
				SatisfyAll(HaveField("Name", "toy.test"), HaveField("Web", "https://toy.test"), HaveField("API", "")),
				SatisfyAll(HaveField("Name", "bare.test"), HaveField("Web", "https://bare.test"), HaveField("API", "")),
			))
		})

		It("goes to github.com alone when doctor checks each host's token", func(ctx SpecContext) {
			Expect(cli.RunWith(ctx, edges, []string{"doctor"}, nil, &bytes.Buffer{}, &bytes.Buffer{})).Error().
				To(MatchError(ContainSubstring("some checks failed")), "no daemon answers")

			Expect(opened()).To(HaveExactElements(
				SatisfyAll(HaveField("Name", "toy.test"), HaveField("Web", "https://toy.test"), HaveField("API", "")),
				SatisfyAll(HaveField("Name", "bare.test"), HaveField("Web", "https://bare.test"), HaveField("API", "")),
			))
		})
	})
})
