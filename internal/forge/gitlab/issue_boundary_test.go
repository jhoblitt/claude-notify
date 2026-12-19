package gitlab_test

import (
	"bytes"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

var _ = Describe("an issue through the boundary over GitLab's declaration", func() {
	It("is resolved as the client read it, nothing cleared and nothing logged", func(ctx SpecContext) {
		f := serving(i2Issue().Body)
		want, err := f.client().Resolve(ctx, issueRef("grp/sub/app", 1))
		Expect(err).NotTo(HaveOccurred())
		logs := &bytes.Buffer{}
		c := boundary.Wrap("gitlab.example.test", gitlab.Declaration(), f.client(), slog.New(slog.NewJSONHandler(logs, nil)))

		got, err := c.Resolve(ctx, issueRef("grp/sub/app", 1))

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(want))
		Expect(logs.String()).To(BeEmpty())
	})
})
