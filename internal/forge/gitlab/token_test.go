package gitlab_test

import (
	"errors"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// glabOptional are the variables glab is given only when they are set.
var glabOptional = []string{"XDG_CONFIG_HOME", "GLAB_CONFIG_DIR", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"}

var _ = Describe("GlabToken", func() {
	var runner *forgefakes.FakeCommandRunner

	// unset removes name from the environment for this spec.
	unset := func(name string) {
		GinkgoT().Setenv(name, "")
		Expect(os.Unsetenv(name)).To(Succeed())
	}

	BeforeEach(func() {
		runner = &forgefakes.FakeCommandRunner{}
		runner.OutputReturns([]byte("glpat-x\n"), nil)
		GinkgoT().Setenv("PATH", "/usr/bin:/bin")
		GinkgoT().Setenv("HOME", "/home/someone")
		for _, name := range glabOptional {
			unset(name)
		}
		GinkgoT().Setenv("GITLAB_TOKEN", "glpat-from-env")
		GinkgoT().Setenv("GITLAB_HOST", "gitlab.com")
		GinkgoT().Setenv("GLAB_SEND_TELEMETRY", "true")
	})

	It("runs glab config get token for the host under env -i with only PATH and HOME and the two switches", func(ctx SpecContext) {
		tok, err := gitlab.GlabToken(runner, "localhost:8943").Token(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(tok).To(Equal("glpat-x"))
		Expect(runner.OutputCallCount()).To(Equal(1))
		_, name, args := runner.OutputArgsForCall(0)
		Expect(append([]string{name}, args...)).To(Equal([]string{
			"env", "-i", "PATH=/usr/bin:/bin", "HOME=/home/someone",
			"GLAB_SEND_TELEMETRY=false", "GLAB_CHECK_UPDATE=false",
			"glab", "config", "get", "token", "--host", "localhost:8943",
		}))
	})

	It("passes the configuration and keyring variables that are set", func(ctx SpecContext) {
		GinkgoT().Setenv("XDG_CONFIG_HOME", "/home/someone/.cfg")
		GinkgoT().Setenv("GLAB_CONFIG_DIR", "/home/someone/glab")
		GinkgoT().Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
		GinkgoT().Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/1000/bus")

		_, err := gitlab.GlabToken(runner, "gitlab.example.test").Token(ctx)

		Expect(err).NotTo(HaveOccurred())
		_, name, args := runner.OutputArgsForCall(0)
		Expect(append([]string{name}, args...)).To(Equal([]string{
			"env", "-i", "PATH=/usr/bin:/bin", "HOME=/home/someone",
			"XDG_CONFIG_HOME=/home/someone/.cfg", "GLAB_CONFIG_DIR=/home/someone/glab",
			"XDG_RUNTIME_DIR=/run/user/1000", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus",
			"GLAB_SEND_TELEMETRY=false", "GLAB_CHECK_UPDATE=false",
			"glab", "config", "get", "token", "--host", "gitlab.example.test",
		}))
	})

	It("never passes a variable that supplies a token or changes the host", func(ctx SpecContext) {
		_, err := gitlab.GlabToken(runner, "gitlab.example.test").Token(ctx)

		Expect(err).NotTo(HaveOccurred())
		_, _, args := runner.OutputArgsForCall(0)
		for _, a := range args {
			Expect(a).NotTo(HavePrefix("GITLAB_"))
			Expect(a).NotTo(ContainSubstring("glpat-from-env"))
		}
	})

	It("asks glab again on every call", func(ctx SpecContext) {
		src := gitlab.GlabToken(runner, "gitlab.example.test")

		Expect(src.Token(ctx)).To(Equal("glpat-x"))
		Expect(src.Token(ctx)).To(Equal("glpat-x"))

		Expect(runner.OutputCallCount()).To(Equal(2))
	})

	DescribeTable("finds no token, quoting nothing glab printed",
		func(ctx SpecContext, out string, runErr error) {
			runner.OutputReturns([]byte(out), runErr)

			_, err := gitlab.GlabToken(runner, "gitlab.example.test").Token(ctx)

			Expect(err).To(MatchError(gitlab.ErrNoToken))
			Expect(err.Error()).To(HavePrefix("no gitlab token: set token-env or token-file in the host's settings, or log in with glab"))
			if runErr != nil {
				Expect(err).To(MatchError(runErr))
			}
			Expect(err.Error()).NotTo(ContainSubstring("SECRET"))
		},
		Entry("an empty answer", "", nil),
		Entry("only whitespace", " \n", nil),
		Entry("a token with a space in it", "glpat-SECRET x\n", nil),
		Entry("two lines", "glpat-SECRET\nglpat-other\n", nil),
		Entry("a failed run", "glpat-SECRET\n", errors.New("running env: exit status 1")),
	)
})
