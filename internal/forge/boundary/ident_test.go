package boundary_test

import (
	"bytes"
	"log/slog"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

var _ = Describe("the boundary over a declaration with a named space", func() {
	var (
		logs *bytes.Buffer
		r    *toy.Reader
		c    forge.Client
	)

	BeforeEach(func() {
		p := toy.New()
		p.Amend(func(d *forge.Declaration) {
			d.Spaces = append(d.Spaces, forge.Space{Name: "notice", Sigil: "~", Named: true})
		})
		decl := p.Declaration()
		Expect(decl.Validate()).To(Succeed())
		logs = &bytes.Buffer{}
		r = p.Reader(host)
		c = boundary.Wrap(host, decl, r, slog.New(slog.NewJSONHandler(logs, nil)))
	})

	// notice is a thing of the toy's named space, every field valid.
	notice := func() forge.Detection {
		return forge.Detection{
			Ref:    forge.ThreadRef{Host: host, Repo: path, Space: "notice", Ident: "n-1"},
			NodeID: "T_n1", RepoID: "R_fleet", State: "active",
		}
	}

	It("passes a detection named by an identifier in the named space", func(ctx SpecContext) {
		d := notice()
		r.Put(d, forge.Content{})

		got, _, err := c.Detect(ctx, []string{d.NodeID})

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal([]forge.Detection{d}))
		Expect(warns(logs)).To(BeEmpty())
	})

	DescribeTable("refuses a detection named as its space does not name subjects, naming the field",
		func(ctx SpecContext, mutate func(*forge.Detection), field string) {
			d := notice()
			mutate(&d)
			r.Put(d, forge.Content{})

			got, _, err := c.Detect(ctx, []string{d.NodeID})

			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(HaveExactElements(malformedAs(d.NodeID)))
			lines := warns(logs)
			Expect(lines).To(HaveLen(1), logs.String())
			Expect(lines[0]).To(warnAbout(field, "malformed"))
		},
		Entry("a number and no identifier in the named space",
			func(d *forge.Detection) { d.Ref.Ident, d.Ref.Number = "", 3 }, "Detection.Ref.Ident"),
		Entry("an identifier of the wrong form in the named space",
			func(d *forge.Detection) { d.Ref.Ident = "a_b" }, "Detection.Ref.Ident"),
		Entry("an identifier in a numbered space",
			func(d *forge.Detection) { d.Ref.Space, d.Ref.Number = "issue", 3 }, "Detection.Ref.Number"),
	)
})
