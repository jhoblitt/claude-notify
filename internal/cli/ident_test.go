package cli_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

// schemeless is the toy that also reads its short forms behind "https://",
// so that a tool's output, which the hook scans for URLs, can name them.
type schemeless struct{ *toy.Provider }

func (s schemeless) Recognize(text string, hosts []forge.Host) (forge.ThreadRef, bool) {
	if ref, ok := s.Provider.Recognize(text, hosts); ok {
		return ref, true
	}
	return s.Provider.Recognize(strings.TrimPrefix(text, "https://"), hosts)
}

// namedToyTable is a provider table of github.com and toy.test, read by
// the toy amended with the named space notice.
func namedToyTable() (*forge.Registry, []forge.Host) {
	GinkgoHelper()
	p := toy.New()
	p.Amend(func(d *forge.Declaration) {
		d.Spaces = append(d.Spaces, forge.Space{Name: "notice", Sigil: "~", Named: true})
	})
	reg, err := forge.NewRegistry(github.New(), schemeless{p})
	Expect(err).NotTo(HaveOccurred())
	return reg, []forge.Host{
		{Name: "github.com", Provider: "github", Web: "https://github.com"},
		{Name: "toy.test", Provider: "toy", Web: "https://toy.test"},
	}
}

// notice is the toy's subject ident on a/b, in the named space notice.
func notice(ident string) forge.ThreadRef {
	return forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: ident}
}

// noticeAndProposal is a tool's output naming the subject n-1 of the named
// space and the proposal 5, a change, on a/b.
const noticeAndProposal = "https://toy.test/a/b~n-1 https://toy.test/a/b/-/proposals/5"

var _ = Describe("two references that differ only in the identifier", func() {
	It("have two names", func() {
		reg, hosts := namedToyTable()

		Expect(cli.RefName(reg, hosts, notice("n-1"))).To(Equal("toy.test/a/b~n-1"))
		Expect(cli.RefName(reg, hosts, notice("n-2"))).To(Equal("toy.test/a/b~n-2"))
	})
})

var _ = Describe("the post-tool-use scan, on a host with a named space", func() {
	It("leaves out a reference named by an identifier, keeping the change beside it", func() {
		reg, hosts := namedToyTable()
		event := []byte(`{"session_id":"s","tool_response":{"stdout":"` + noticeAndProposal + `"}}`)

		got := cli.ScanToolEvent(event, reg, hosts)

		Expect(got.Threads).To(HaveExactElements(
			forge.ThreadRef{Host: "toy.test", Repo: "a/b", Space: "change", Number: 5}))
	})

	Describe("in the hook", func() {
		var got func() []control.Request

		BeforeEach(func() {
			GinkgoT().Setenv(cli.EnvSessionID, "env-session")
			h := startDaemon(func(control.Request) control.Response {
				return control.Response{OK: true, Outcome: daemon.OutcomeOK}
			})
			got = func() []control.Request { return requests(h) }
		})

		run := func(ctx context.Context, stdout string) {
			GinkgoHelper()
			edges := cli.TestEdges{HookDeadline: unhurried, Providers: namedToyTable}
			Expect(cli.RunWith(ctx, edges, []string{"hook", "post-tool-use"},
				strings.NewReader(toolEvent(nil, map[string]any{}, map[string]any{"stdout": stdout})), io.Discard, io.Discard)).
				To(Succeed())
		}

		It("nominates the change alone when an identifier is named beside it", func(ctx SpecContext) {
			run(ctx, noticeAndProposal)

			Expect(got()).To(HaveLen(1))
			Expect(nominateBody(got()[0]).Threads).To(Equal([]daemon.ThreadBody{
				{Host: "toy.test", Repo: "a/b", Space: "change", Number: 5},
			}))
		})

		It("sends nothing when the output names only an identifier", func(ctx SpecContext) {
			run(ctx, "https://toy.test/a/b~n-1 https://toy.test/a/b~n-2")

			Expect(got()).To(BeEmpty())
		})
	})
})

var _ = Describe("a binding command naming a subject by its identifier", func() {
	It("sends the identifier in place of a number, and names the subject by it", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "sess-1")
		h := startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK}
		})
		var stdout strings.Builder

		Expect(cli.RunWith(ctx, cli.TestEdges{Providers: namedToyTable}, []string{"subscribe", "toy.test/a/b~n-1"},
			nil, &stdout, io.Discard)).To(Succeed())

		Expect(requests(h)).To(HaveLen(1))
		var body daemon.ThreadBody
		Expect(json.Unmarshal(requests(h)[0].Body, &body)).To(Succeed())
		Expect(body).To(Equal(daemon.ThreadBody{Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "n-1"}))
		Expect(stdout.String()).To(Equal("subscribed toy.test/a/b~n-1 for session sess-1\n"))
	})

	It("sends the identifier in an assign too", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "")
		h := startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK}
		})
		var stdout strings.Builder

		Expect(cli.RunWith(ctx, cli.TestEdges{Providers: namedToyTable},
			[]string{"assign", "--from", "sess-1", "toy.test/a/b~n-1", "sess-2"}, nil, &stdout, io.Discard)).To(Succeed())

		Expect(requests(h)).To(HaveLen(1))
		Expect(requests(h)[0].Op).To(Equal(control.OpAssignFrom))
		var body daemon.ThreadBody
		Expect(json.Unmarshal(requests(h)[0].Body, &body)).To(Succeed())
		Expect(body).To(Equal(daemon.ThreadBody{
			Host: "toy.test", Repo: "a/b", Space: "notice", Ident: "n-1", Target: "sess-2", From: "sess-1",
		}))
		Expect(stdout.String()).To(Equal("assigned toy.test/a/b~n-1 to session sess-2\n"))
	})
})
