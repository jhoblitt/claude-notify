package github_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

var _ = Describe("the standing of a comment on an advisory", func() {
	var (
		server *fakeGitHub
		adv    *fakeAdvisory
		r      *advisoryReader
	)

	BeforeEach(func() {
		server = newFakeGitHub(detectResponder(nil))
		adv = server.advisory("octo", "demo", ghsa)
		adv.Author, adv.Collaborators = "octo-reporter", []string{"octo-helper"}
		adv.Comments = fakeComments(3)
		adv.Comments[0].Login = "Octo-Reporter"
		adv.Comments[1].Login = "OCTO-HELPER"
		adv.Comments[2].Login, adv.Comments[2].Association = "member1", "MEMBER"
		r = newAdvisoryReader(server)
	})

	// sweep detects the advisory alone and returns its detection, its
	// content and the advisory requests the detection made.
	sweep := func(ctx context.Context) (forge.Detection, forge.Content, []advisoryRequest) {
		GinkgoHelper()
		d := r.detect(ctx, advisoryNode)[0]
		reqs := server.takeAdvisoryRequests()
		c, err := r.content(ctx, d, 50)
		Expect(err).NotTo(HaveOccurred())
		return d, c, reqs
	}
	standings := func(c forge.Content) []string {
		out := make([]string, len(c.Items))
		for i, it := range c.Items {
			out[i] = it.Actor.Standing
		}
		return out
	}

	It("is the advisory collaborator's for its creator and a collaborating user, without regard to case, "+
		"and the association for anyone else", func(ctx SpecContext) {
		_, c, _ := sweep(ctx)

		Expect(standings(c)).To(Equal([]string{github.AdvisoryCollaborator, github.AdvisoryCollaborator, "MEMBER"}))
		Expect(c.Items[0].Actor.Login).To(Equal("Octo-Reporter"))
	})

	It("is the association for a comment with no user, though the advisory names no creator", func(ctx SpecContext) {
		adv.Author = ""
		adv.Comments[0].Login = ""

		_, c, _ := sweep(ctx)

		Expect(standings(c)).To(Equal([]string{"NONE", github.AdvisoryCollaborator, "MEMBER"}))
	})

	It("is the same for comments a 304 kept as for comments read whole", func(ctx SpecContext) {
		_, whole, _ := sweep(ctx)
		adv.State, adv.UpdatedAt = "published", adv.UpdatedAt.Add(time.Hour)

		_, kept, reqs := sweep(ctx)

		Expect(reqs).To(Equal([]advisoryRequest{advisoryGET(200, true), commentsGET(1, 304, true)}))
		Expect(kept).To(Equal(whole))
	})

	It("follows a change in the advisory's collaborators to the comments a 304 kept", func(ctx SpecContext) {
		sweep(ctx)
		adv.Collaborators, adv.UpdatedAt = []string{"member1"}, adv.UpdatedAt.Add(time.Hour)

		_, c, reqs := sweep(ctx)

		Expect(reqs).To(Equal([]advisoryRequest{advisoryGET(200, true), commentsGET(1, 304, true)}))
		Expect(standings(c)).To(Equal([]string{github.AdvisoryCollaborator, "NONE", github.AdvisoryCollaborator}))
	})

	It("tells no comment new, edited or deleted when only its author's standing changed", func(ctx SpecContext) {
		decl := github.Declaration()
		d, c, _ := sweep(ctx)
		_, told := differ.Diff(differ.Input{Decl: &decl, Cur: d, Content: &c, Now: time.Now()}, 0, 0)
		adv.Collaborators, adv.UpdatedAt = []string{"member1"}, adv.UpdatedAt.Add(time.Hour)

		d, c, _ = sweep(ctx)
		facts, _ := differ.Diff(differ.Input{Decl: &decl, Prev: told, HavePrev: true, Cur: d, Content: &c, Now: time.Now()}, 0, 0)

		Expect(standings(c)).To(Equal([]string{github.AdvisoryCollaborator, "NONE", github.AdvisoryCollaborator}))
		Expect(facts).To(BeEmpty())
	})
})
