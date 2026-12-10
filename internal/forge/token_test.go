package forge_test

import (
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
)

var _ = Describe("GHTokenSource", func() {
	var runner *forgefakes.FakeCommandRunner

	BeforeEach(func() {
		runner = &forgefakes.FakeCommandRunner{}
	})

	It("prefers the environment variable over gh", func(ctx SpecContext) {
		GinkgoT().Setenv(forge.TokenEnv, "env-token")

		got, err := forge.GHTokenSource(runner).Token(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal("env-token"))
		Expect(runner.OutputCallCount()).To(BeZero())
	})

	It("falls back to gh auth token when the variable is empty", func(ctx SpecContext) {
		GinkgoT().Setenv(forge.TokenEnv, "")
		runner.OutputReturns([]byte("gh-token\n"), nil)

		got, err := forge.GHTokenSource(runner).Token(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal("gh-token"))
		Expect(runner.OutputCallCount()).To(Equal(1))
		_, name, args := runner.OutputArgsForCall(0)
		Expect(append([]string{name}, args...)).To(Equal([]string{"gh", "auth", "token"}))
	})

	It("treats an empty result from gh as an error", func(ctx SpecContext) {
		GinkgoT().Setenv(forge.TokenEnv, "")
		runner.OutputReturns([]byte("  \n"), nil)

		_, err := forge.GHTokenSource(runner).Token(ctx)

		Expect(err).To(MatchError(forge.ErrNoToken))
	})

	It("reports a failure to run gh", func(ctx SpecContext) {
		GinkgoT().Setenv(forge.TokenEnv, "")
		runErr := errors.New("exec: gh: not found")
		runner.OutputReturns(nil, runErr)

		_, err := forge.GHTokenSource(runner).Token(ctx)

		Expect(err).To(MatchError(runErr))
		Expect(err).To(MatchError(forge.ErrNoToken))
		Expect(err.Error()).To(ContainSubstring("gh auth login"))
		Expect(err.Error()).To(ContainSubstring(forge.TokenEnv))
	})
})
