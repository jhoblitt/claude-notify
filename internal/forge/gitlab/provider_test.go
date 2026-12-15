package gitlab_test

import (
	"errors"
	"math"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// The hosts the Recognize table reads references on.
var (
	example = forge.Host{Name: "gitlab.example.test", Provider: "gitlab", Web: "https://gitlab.example.test"}
	// Under a path prefix and on a port.
	prefixed = forge.Host{Name: "code.example.test", Provider: "gitlab", Web: "https://code.example.test:8443/gitlab"}
	// No web base: https://<name>.
	bare = forge.Host{Name: "bare.example.test", Provider: "gitlab"}
	both = []forge.Host{example, prefixed}
)

var _ = Describe("Provider", func() {
	var p *gitlab.Provider

	BeforeEach(func() { p = gitlab.New() })

	It("declares GitLab's vocabulary", func() {
		Expect(p.Declaration()).To(Equal(gitlab.Declaration()))
	})

	It("is registrable", func() {
		_, err := forge.NewRegistry(p)

		Expect(err).NotTo(HaveOccurred())
	})

	Describe("Recognize", func() {
		mr := func(host, path string, n int) forge.ThreadRef {
			return forge.ThreadRef{Host: host, Repo: path, Space: "merge_request", Number: n}
		}
		const url7 = "https://gitlab.example.test/grp/sub/app/-/merge_requests/7"

		DescribeTable("reads",
			func(s string, hosts []forge.Host, want forge.ThreadRef) {
				got, ok := p.Recognize(s, hosts)

				Expect(ok).To(BeTrue(), "ref %q", s)
				Expect(got).To(Equal(want), "ref %q", s)
			},
			Entry("a merge request's URL", url7, both, mr("gitlab.example.test", "grp/sub/app", 7)),
			Entry("its URL with a page after the number", url7+"/diffs", both, mr("gitlab.example.test", "grp/sub/app", 7)),
			Entry("its URL with a trailing slash", url7+"/", both, mr("gitlab.example.test", "grp/sub/app", 7)),
			Entry("its URL with a query", url7+"?tab=pipelines", both, mr("gitlab.example.test", "grp/sub/app", 7)),
			Entry("its URL with a fragment", url7+"#note_12", both, mr("gitlab.example.test", "grp/sub/app", 7)),
			Entry("its URL, the host in another case", "https://GitLab.Example.TEST/grp/sub/app/-/merge_requests/7", both,
				mr("gitlab.example.test", "grp/sub/app", 7)),
			Entry("a URL under a web base with a port and a path prefix",
				"https://code.example.test:8443/gitlab/team/svc/-/merge_requests/12", both, mr("code.example.test", "team/svc", 12)),
			Entry("a URL under a host's default web base", "https://bare.example.test/a/b/-/merge_requests/3",
				[]forge.Host{bare}, mr("bare.example.test", "a/b", 3)),
			Entry("the largest number", "https://gitlab.example.test/a/b/-/merge_requests/2147483647", both,
				mr("gitlab.example.test", "a/b", math.MaxInt32)),
			Entry("a path of many segments and every allowed character", "https://gitlab.example.test/G.r_p/s-1/a.b_c-d/-/merge_requests/1",
				both, mr("gitlab.example.test", "G.r_p/s-1/a.b_c-d", 1)),
			Entry("host/path!N", "gitlab.example.test/grp/sub/app!7", both, mr("gitlab.example.test", "grp/sub/app", 7)),
			Entry("host/path!N, the host in another case", "GITLAB.example.test/grp/sub/app!7", both,
				mr("gitlab.example.test", "grp/sub/app", 7)),
			Entry("host/path!N for the host under a prefix", "code.example.test/team/svc!12", both, mr("code.example.test", "team/svc", 12)),
			Entry("path!N with exactly one host", "grp/sub/app!7", []forge.Host{prefixed}, mr("code.example.test", "grp/sub/app", 7)),
			Entry("2,048 bytes", url7+"?"+strings.Repeat("a", 2048-len(url7)-1), both, mr("gitlab.example.test", "grp/sub/app", 7)),
		)

		DescribeTable("refuses",
			func(s string, hosts []forge.Host) {
				got, ok := p.Recognize(s, hosts)

				Expect(ok).To(BeFalse(), "ref %q", s)
				Expect(got).To(BeZero())
			},
			Entry("an issue's URL", "https://gitlab.example.test/grp/sub/app/-/issues/7", both),
			Entry("a URL with an escaped path", "https://gitlab.example.test/grp/sub%2Fapp/-/merge_requests/7", both),
			Entry("a URL with an escaped letter", "https://gitlab.example.test/grp/%61pp/-/merge_requests/7", both),
			Entry("a URL with an escaped marker", "https://gitlab.example.test/grp/app/%2D/merge_requests/7", both),
			Entry("a URL with user information", "https://u@gitlab.example.test/grp/app/-/merge_requests/7", both),
			Entry("number 0", "https://gitlab.example.test/grp/app/-/merge_requests/0", both),
			Entry("number MaxInt32+1", "https://gitlab.example.test/grp/app/-/merge_requests/2147483648", both),
			Entry("a number with a leading zero", "https://gitlab.example.test/grp/app/-/merge_requests/07", both),
			Entry("a number followed by letters", "https://gitlab.example.test/grp/app/-/merge_requests/7abc", both),
			Entry("a path of one segment", "https://gitlab.example.test/app/-/merge_requests/7", both),
			Entry("a path with ..", "https://gitlab.example.test/grp/../app/-/merge_requests/7", both),
			Entry("a path with .", "https://gitlab.example.test/grp/./app/-/merge_requests/7", both),
			Entry("a URL on another host", "https://gitlab.com/grp/app/-/merge_requests/7", both),
			Entry("a URL on the host's name but another port", "https://code.example.test/gitlab/team/svc/-/merge_requests/12", both),
			Entry("a URL on the host without its path prefix", "https://code.example.test:8443/team/svc/-/merge_requests/12", both),
			Entry("a URL whose path only starts like the prefix", "https://code.example.test:8443/gitlabx/team/svc/-/merge_requests/12", both),
			Entry("http under an https web base", "http://gitlab.example.test/grp/sub/app/-/merge_requests/7", both),
			Entry("2,049 bytes", url7+"?"+strings.Repeat("a", 2049-len(url7)-1), both),
			Entry("host/path!N on another host", "gitlab.com/grp/app!7", both),
			Entry("host/path!0", "gitlab.example.test/grp/app!0", both),
			Entry("host/path!N with a leading zero", "gitlab.example.test/grp/app!07", both),
			Entry("host/path!MaxInt32+1", "gitlab.example.test/grp/app!2147483648", both),
			Entry("host/path!N with something after the number", "gitlab.example.test/grp/app!7/diffs", both),
			Entry("host/path!N with a path of one segment", "gitlab.example.test/app!7", both),
			Entry("host/path!N with ..", "gitlab.example.test/grp/../app!7", both),
			Entry("host/path#N", "gitlab.example.test/grp/app#7", both),
			Entry("path!N with two hosts", "grp/sub/app!7", both),
			Entry("path!N with no hosts", "grp/sub/app!7", nil),
			Entry("path!N of one segment with one host", "app!7", []forge.Host{example}),
			Entry("a URL with no hosts", url7, nil),
		)
	})

	DescribeTable("ValidRef",
		func(ref forge.ThreadRef, want bool) {
			Expect(p.ValidRef(ref)).To(Equal(want), "ref %+v", ref)
		},
		Entry("a merge request", forge.ThreadRef{Host: "h", Repo: "grp/sub/app", Space: "merge_request", Number: 1}, true),
		Entry("the largest number", forge.ThreadRef{Host: "h", Repo: "g/a", Space: "merge_request", Number: math.MaxInt32}, true),
		Entry("the empty space", forge.ThreadRef{Host: "h", Repo: "g/a", Number: 1}, false),
		Entry("another space", forge.ThreadRef{Host: "h", Repo: "g/a", Space: "issue", Number: 1}, false),
		Entry("a path of one segment", forge.ThreadRef{Host: "h", Repo: "a", Space: "merge_request", Number: 1}, false),
		Entry("a path with ..", forge.ThreadRef{Host: "h", Repo: "g/../a", Space: "merge_request", Number: 1}, false),
		Entry("number 0", forge.ThreadRef{Host: "h", Repo: "g/a", Space: "merge_request"}, false),
		Entry("number MaxInt32+1", forge.ThreadRef{Host: "h", Repo: "g/a", Space: "merge_request", Number: math.MaxInt32 + 1}, false),
	)

	It("has no derived groups", func() {
		Expect(p.DerivedGroups([]string{"g/a", "g/b"})).To(BeNil())
	})

	Describe("TokenSource", func() {
		It("is the host's token source whenever it has one", func() {
			token := &forgefakes.FakeTokenSource{}

			src := p.TokenSource(forge.HostConfig{Name: "localhost", Web: "https://localhost:8943", Token: token, Run: &forgefakes.FakeCommandRunner{}})

			Expect(src).To(BeIdenticalTo(token))
		})

		DescribeTable("is glab for the web base's host and port when the host has none",
			func(ctx SpecContext, h forge.HostConfig, host string) {
				runner := &forgefakes.FakeCommandRunner{}
				runner.OutputReturns([]byte("glpat-x\n"), nil)
				h.Run = runner

				tok, err := p.TokenSource(h).Token(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(tok).To(Equal("glpat-x"))
				Expect(runner.OutputCallCount()).To(Equal(1))
				_, name, args := runner.OutputArgsForCall(0)
				Expect(name).To(Equal("env"))
				Expect(args[len(args)-6:]).To(Equal([]string{"glab", "config", "get", "token", "--host", host}))
			},
			Entry("a web base with a port", forge.HostConfig{Name: "localhost", Web: "https://localhost:8943"}, "localhost:8943"),
			Entry("a web base with a path prefix", forge.HostConfig{Name: "code.example.test", Web: "https://code.example.test/gitlab"},
				"code.example.test"),
			Entry("no web base", forge.HostConfig{Name: "gitlab.example.test"}, "gitlab.example.test"),
		)

		It("never runs glab for a host whose web base is not one", func(ctx SpecContext) {
			runner := &forgefakes.FakeCommandRunner{}

			_, err := p.TokenSource(forge.HostConfig{Name: "h", Web: "ftp://h", Run: runner}).Token(ctx)

			Expect(err).To(MatchError(gitlab.ErrNoToken))
			Expect(runner.OutputCallCount()).To(BeZero())
		})
	})

	Describe("Client", func() {
		It("makes a client for the web base's API by default", func() {
			c, err := p.Client(forge.HostConfig{Name: "gitlab.example.test"})

			Expect(err).NotTo(HaveOccurred())
			Expect(c).To(BeAssignableToTypeOf(&gitlab.Client{}))
			Expect(gitlab.APIRoot(c)).To(Equal("https://gitlab.example.test/api"))
		})

		It("makes a client under a web base with a port and a path prefix", func() {
			c, err := p.Client(forge.HostConfig{Name: "code.example.test", Web: "https://code.example.test:8443/gitlab"})

			Expect(err).NotTo(HaveOccurred())
			Expect(gitlab.APIRoot(c)).To(Equal("https://code.example.test:8443/gitlab/api"))
		})

		It("makes a client for the configured API root", func() {
			c, err := p.Client(forge.HostConfig{Name: "gitlab.example.test", API: "https://api.example.test/gl"})

			Expect(err).NotTo(HaveOccurred())
			Expect(gitlab.APIRoot(c)).To(Equal("https://api.example.test/gl"))
		})

		DescribeTable("refuses a host it cannot reach safely",
			func(h forge.HostConfig) {
				_, err := p.Client(h)

				Expect(err).To(MatchError(forge.ErrUnsupportedHost))
			},
			Entry("an invalid web base", forge.HostConfig{Name: "h", Web: "https://h/a b"}),
			Entry("an http web base", forge.HostConfig{Name: "h", Web: "http://h"}),
			Entry("an invalid name and no web base", forge.HostConfig{Name: "h x"}),
			Entry("an invalid API root", forge.HostConfig{Name: "h", API: "https://h/api?x=1"}),
			Entry("an http API root", forge.HostConfig{Name: "h", API: "http://h/api"}),
		)
	})
})

var _ = Describe("the read methods", func() {
	It("are not supported yet and send nothing", func(ctx SpecContext) {
		server := newFakeGitLab()
		c := server.client()
		ref := forge.ThreadRef{Host: "h", Repo: "g/a", Space: "merge_request", Number: 1}

		_, err1 := c.Resolve(ctx, ref)
		_, _, err2 := c.Detect(ctx, []string{"x"})
		_, err3 := c.Content(ctx, forge.Detection{}, 10)
		_, err4 := c.Checks(ctx, nil)
		_, err5 := c.Derived(ctx, nil, "", 0)
		_, err6 := c.OriginalBy(ctx, ref, "")
		_, err7 := c.CommitsBy(ctx, nil, "")
		_, err8 := c.Member(ctx, "g/a", "alice")

		for i, err := range []error{err1, err2, err3, err4, err5, err6, err7, err8} {
			Expect(errors.Is(err, errors.ErrUnsupported)).To(BeTrue(), "read %d: %v", i+1, err)
		}
		Expect(server.seen()).To(BeEmpty())
	})
})
