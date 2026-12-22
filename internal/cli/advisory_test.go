package cli_test

import (
	"bytes"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

var _ = Describe("a binding command naming a security advisory", func() {
	var stdout, stderr bytes.Buffer

	BeforeEach(func() {
		stdout.Reset()
		stderr.Reset()
		GinkgoT().Setenv(cli.EnvSessionID, "S")
	})

	DescribeTable("sends the advisory and prints its name",
		func(ctx SpecContext, ref string) {
			h := startDaemon(func(control.Request) control.Response {
				return control.Response{OK: true, Outcome: daemon.OutcomeOK}
			})

			Expect(cli.Run(ctx, []string{"subscribe", ref}, nil, &stdout, &stderr)).To(Succeed())

			Expect(requests(h)).To(HaveLen(1))
			var body daemon.ThreadBody
			Expect(json.Unmarshal(requests(h)[0].Body, &body)).To(Succeed())
			Expect(body).To(Equal(daemon.ThreadBody{
				Host: "github.com", Repo: "octo/demo", Space: github.AdvisorySpace, Ident: "GHSA-2c3m-9v4x-q7rw",
			}))
			Expect(stdout.String()).To(Equal("subscribed github.com/octo/demo#GHSA-2c3m-9v4x-q7rw for session S\n"))
		},
		Entry("as OWNER/REPO#GHSA-ID", "octo/demo#GHSA-2c3m-9v4x-q7rw"),
		Entry("by its URL, its id in lower case", "https://github.com/octo/demo/security/advisories/ghsa-2c3m-9v4x-q7rw"),
	)

	It("names the forms that work for an id outside GitHub's alphabet, before calling the daemon", func(ctx SpecContext) {
		h := startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK}
		})

		err := cli.Run(ctx, []string{"subscribe", "octo/demo#GHSA-zzzz-9v4x-q7rw"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(badRef))
		Expect(h.HandleCallCount()).To(BeZero())
	})

	It("says in each thread command's help that a reference on github.com may name an advisory", func() {
		for _, command := range bindingCommands {
			Expect(flat(help(command))).To(ContainSubstring("issue URL, or OWNER/REPO#N. "+
				"On github.com it may also be a security advisory's URL or OWNER/REPO#GHSA-ID. On a GitLab host"),
				"the help of %s", command)
		}
	})
})
