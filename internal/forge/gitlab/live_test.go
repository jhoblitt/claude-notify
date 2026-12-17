//go:build gitlab

package gitlab_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// liveEnvVar names the variable `make test-gitlab` sets to the disposable
// instance's environment file.
const liveEnvVar = "CLAUDE_NOTIFY_GITLAB_LIVE"

// liveEnv returns the disposable instance's environment file as a map. A
// run without the file fails; it never skips.
func liveEnv() map[string]string {
	GinkgoHelper()
	path := os.Getenv(liveEnvVar)
	Expect(path).NotTo(BeEmpty(), "%s is not set: run make gitlab-up, then make test-gitlab", liveEnvVar)
	raw, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred())
	env := map[string]string{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	return env
}

// liveHTTP is a client that trusts the instance's CA.
func liveHTTP(caFile string) *http.Client {
	GinkgoHelper()
	pem, err := os.ReadFile(caFile)
	Expect(err).NotTo(HaveOccurred())
	roots := x509.NewCertPool()
	Expect(roots.AppendCertsFromPEM(pem)).To(BeTrue(), "the CA file holds no certificate")
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
	}
}

// tokenFile is the token in a file, read whole and trimmed, as a
// token-file is.
type tokenFile string

func (f tokenFile) Token(context.Context) (string, error) {
	raw, err := os.ReadFile(string(f))
	return strings.TrimSpace(string(raw)), err
}

// These specs read only the disposable instance `make gitlab-up` built.
var _ = Describe("the disposable GitLab", Label("integration", "gitlab"), func() {
	It("reads notify's account and its read_api scope through a token file and the CA", func(ctx SpecContext) {
		env := liveEnv()
		p := gitlab.New()
		c, err := p.Client(forge.HostConfig{
			Name:  "localhost",
			Web:   env["CLAUDE_NOTIFY_GITLAB_WEB"],
			API:   env["CLAUDE_NOTIFY_GITLAB_API"],
			HTTP:  liveHTTP(env["CLAUDE_NOTIFY_GITLAB_CA"]),
			Token: tokenFile(env["CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_NOTIFY"]),
		})
		Expect(err).NotTo(HaveOccurred())

		a, err := c.Account(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(a).To(Equal(forge.Account{Login: env["CLAUDE_NOTIFY_GITLAB_ACCOUNT"], Scopes: []string{"read_api"}, ScopesKnown: true}))
		Expect(a.Login).To(Equal("notify"))
	})
})
