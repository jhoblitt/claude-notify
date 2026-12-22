package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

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

	It("says in each thread command's help that a reference on github.com may name an advisory, by its id alone too",
		func() {
			for _, command := range bindingCommands {
				Expect(flat(help(command))).To(ContainSubstring("issue URL, or OWNER/REPO#N. "+
					"On github.com it may also be a security advisory's URL, OWNER/REPO#GHSA-ID, or GHSA-ID alone when "+
					"a thread bound on github.com is in the advisory's private fork. On a GitLab host"),
					"the help of %s", command)
			}
		})
})

// The lines a refusal of an advisory named by its id alone prints.
const (
	noRepositoryLine = "daemon refused the request: no thread bound on github.com is in this advisory's private " +
		"fork, so its repository is not known; name it as " +
		"https://github.com/OWNER/REPO/security/advisories/GHSA-xxxx-xxxx-xxxx or OWNER/REPO#GHSA-xxxx-xxxx-xxxx " +
		"(no_repository)"
	ambiguousRepositoryLine = "daemon refused the request: threads bound on github.com in more than one repository " +
		"are named as this advisory's private fork, so its repository is not known; name it as " +
		"https://github.com/OWNER/REPO/security/advisories/GHSA-xxxx-xxxx-xxxx or OWNER/REPO#GHSA-xxxx-xxxx-xxxx " +
		"(ambiguous_repository)"
)

var _ = Describe("a binding command naming a security advisory by its id alone", func() {
	var stdout, stderr bytes.Buffer

	BeforeEach(func() {
		stdout.Reset()
		stderr.Reset()
		GinkgoT().Setenv(cli.EnvSessionID, "S")
	})

	// completing answers as a daemon that completed the id to octo/demo.
	completing := func(control.Request) control.Response {
		return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: json.RawMessage(`{"repo":"octo/demo"}`)}
	}

	DescribeTable("sends it with no repository and prints the name the daemon completed",
		func(ctx SpecContext, args []string, op, want string) {
			h := startDaemon(completing)

			Expect(cli.Run(ctx, args, nil, &stdout, &stderr)).To(Succeed())

			Expect(requests(h)).To(HaveLen(1))
			Expect(requests(h)[0].Op).To(Equal(op))
			var body daemon.ThreadBody
			Expect(json.Unmarshal(requests(h)[0].Body, &body)).To(Succeed())
			Expect(body.Host).To(Equal("github.com"))
			Expect(body.Repo).To(BeEmpty())
			Expect(body.Space).To(Equal(github.AdvisorySpace))
			Expect(body.Ident).To(Equal("GHSA-2c3m-9v4x-q7rw"))
			Expect(requests(h)[0].Body).To(ContainSubstring(`"repo":""`))
			Expect(stdout.String()).To(Equal(want))
		},
		Entry("subscribe", []string{"subscribe", "GHSA-2c3m-9v4x-q7rw"}, control.OpBind,
			"subscribed github.com/octo/demo#GHSA-2c3m-9v4x-q7rw for session S\n"),
		Entry("subscribe, the id in lower case", []string{"subscribe", "ghsa-2c3m-9v4x-q7rw"}, control.OpBind,
			"subscribed github.com/octo/demo#GHSA-2c3m-9v4x-q7rw for session S\n"),
		Entry("unsubscribe", []string{"unsubscribe", "GHSA-2c3m-9v4x-q7rw"}, control.OpUnbind,
			"unsubscribed github.com/octo/demo#GHSA-2c3m-9v4x-q7rw for session S\n"),
	)

	It("prints the name completed by the daemon for an assign", func(ctx SpecContext) {
		GinkgoT().Setenv(cli.EnvSessionID, "")
		startDaemon(completing)

		Expect(cli.Run(ctx, []string{"assign", "GHSA-2c3m-9v4x-q7rw", "S2"}, nil, &stdout, &stderr)).To(Succeed())

		Expect(stdout.String()).To(Equal("assigned github.com/octo/demo#GHSA-2c3m-9v4x-q7rw to session S2\n"))
	})

	It("prints the id as typed, reduced, when the daemon's success carries no completed name", func(ctx SpecContext) {
		startDaemon(func(control.Request) control.Response { return control.Response{OK: true, Outcome: daemon.OutcomeOK} })

		Expect(cli.Run(ctx, []string{"subscribe", "ghsa-2c3m-9v4x-q7rw"}, nil, &stdout, &stderr)).To(Succeed())

		Expect(stdout.String()).To(Equal("subscribed ghsa-2c3m-9v4x-q7rw for session S\n"))
	})

	It("reduces a completed name the daemon gives", func(ctx SpecContext) {
		startDaemon(func(control.Request) control.Response {
			return control.Response{OK: true, Outcome: daemon.OutcomeOK, Body: json.RawMessage(`{"repo":"octo/IGNORE ME\u001b[2J"}`)}
		})

		Expect(cli.Run(ctx, []string{"subscribe", "GHSA-2c3m-9v4x-q7rw"}, nil, &stdout, &stderr)).To(Succeed())

		Expect(stdout.String()).To(Equal("subscribed github.com/octo/IGNORE-ME-2J#GHSA-2c3m-9v4x-q7rw for session S\n"))
	})

	DescribeTable("words each refusal in fixed words, which the advisory page quotes",
		func(ctx SpecContext, outcome, want string) {
			startDaemon(func(control.Request) control.Response { return control.Response{Outcome: outcome} })

			err := cli.Run(ctx, []string{"subscribe", "GHSA-2c3m-9v4x-q7rw"}, nil, &stdout, &stderr)

			Expect(err).To(MatchError(want))
			Expect(stdout.String()).To(BeEmpty())
			raw, readErr := os.ReadFile(filepath.Join(repoRoot, "docs", "reference", "advisories.md"))
			Expect(readErr).NotTo(HaveOccurred())
			Expect(flat(string(raw))).To(ContainSubstring("`" + want + "`"))
		},
		Entry("no thread in its fork, or none proved", daemon.OutcomeNoRepository, noRepositoryLine),
		Entry("threads in the forks of two repositories", daemon.OutcomeAmbiguousRepository, ambiguousRepositoryLine),
	)

	It("prints today's words when an earlier daemon cannot read the request", func(ctx SpecContext) {
		startDaemon(func(control.Request) control.Response { return control.Response{Outcome: daemon.OutcomeBadBody} })

		err := cli.Run(ctx, []string{"subscribe", "GHSA-2c3m-9v4x-q7rw"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError("daemon refused the request: the daemon could not read the request (bad_body)"))
	})

	It("is not read as an advisory when github.com is not a host", func(ctx SpecContext) {
		writeFile(configPath(), "hosts:\n  gitlab.example.test: {provider: gitlab}\n")
		h := startDaemon(completing)

		err := cli.Run(ctx, []string{"subscribe", "GHSA-2c3m-9v4x-q7rw"}, nil, &stdout, &stderr)

		Expect(err).To(MatchError(ContainSubstring("not a thread reference")))
		Expect(h.HandleCallCount()).To(BeZero())
	})
})
