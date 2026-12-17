package boundary_test

import (
	"bytes"
	"log/slog"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

var _ = Describe("a thread's creation time", func() {
	It("passes Resolve unchanged, with nothing logged", func(ctx SpecContext) {
		logs := &bytes.Buffer{}
		r := toy.New().Reader(host)
		c := boundary.Wrap(host, toy.New().Declaration(), r, slog.New(slog.NewJSONHandler(logs, nil)))
		d := proposal()
		d.CreatedAt = time.Date(2026, 12, 15, 16, 7, 2, 0, time.UTC)
		r.PutResolve(d.Ref, d)

		got, err := c.Resolve(ctx, d.Ref)

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(d))
		Expect(warns(logs)).To(BeEmpty())
	})
})
