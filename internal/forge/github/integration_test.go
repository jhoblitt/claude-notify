//go:build integration

package github_test

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

// execRunner runs gh for the real token source.
type execRunner struct{}

func (execRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

func kindCount(items []forge.Item, kind forge.ItemKind) int {
	n := 0
	for i := range items {
		if items[i].Kind == kind {
			n++
		}
	}
	return n
}

func oldestFirst(items []forge.Item) bool {
	return slices.IsSortedFunc(items, func(a, b forge.Item) int { return a.CreatedAt.Compare(b.CreatedAt) })
}

// These specs read the private throwaway repository and nothing else. The
// client refuses every request that could write.
var _ = Describe("the real GitHub API", Label("integration"), Ordered, func() {
	const repo = "jhoblitt/gh-event-spike-throwaway"
	var (
		client              *github.Client
		merged, issue, open forge.Detection
	)

	BeforeAll(func(ctx SpecContext) {
		client = github.NewClient(&http.Client{Timeout: 30 * time.Second}, "https://api.github.com", github.GHTokenSource(execRunner{}))
		resolve := func(number int) forge.Detection {
			GinkgoHelper()
			d, err := client.Resolve(ctx, forge.ThreadRef{Host: "github.com", Repo: repo, Number: number})
			Expect(err).NotTo(HaveOccurred(), "resolving #%d", number)
			return d
		}
		merged, issue, open = resolve(1), resolve(2), resolve(3)
	})

	It("resolves a merged pull request, an issue and an open pull request", func() {
		Expect(merged).To(SatisfyAll(
			HaveField("Ref", forge.ThreadRef{Host: "github.com", Repo: repo, Number: 1}),
			HaveField("Kind", forge.Change),
			HaveField("State", "MERGED"),
			HaveField("NodeID", Not(BeEmpty())),
			HaveField("RepoID", Not(BeEmpty())),
		))
		Expect(issue).To(SatisfyAll(
			HaveField("Kind", forge.Issue),
			HaveField("State", BeElementOf("OPEN", "CLOSED")),
			HaveField("RepoID", merged.RepoID),
		))
		Expect(open).To(SatisfyAll(
			HaveField("Kind", forge.Change),
			HaveField("State", "OPEN"),
			HaveField("HeadOID", Not(BeEmpty())),
		))
	})

	It("detects the three threads in one call", func(ctx SpecContext) {
		got, budget, err := client.Detect(ctx, []string{merged.NodeID, issue.NodeID, open.NodeID})

		Expect(err).NotTo(HaveOccurred())
		Expect(budget.Remaining).To(BeNumerically(">", 0))
		Expect(got).To(HaveLen(3))
		for i, want := range []forge.Detection{merged, issue, open} {
			Expect(got[i].Err).NotTo(HaveOccurred(), "#%d", want.Ref.Number)
			Expect(got[i]).To(SatisfyAll(
				HaveField("NodeID", want.NodeID),
				HaveField("Ref", want.Ref),
				HaveField("Kind", want.Kind),
				HaveField("State", want.State),
			), "#%d", want.Ref.Number)
		}
	})

	It("reads the merged pull request's comments, bot reviews, labels and merge", func(ctx SpecContext) {
		got, err := client.Content(ctx, merged, forge.MaxWindow)

		Expect(err).NotTo(HaveOccurred())
		AddReportEntry("content of #1", fmt.Sprintf("totals %v, %d items, %d events", got.Totals, len(got.Items), len(got.Events)))
		Expect(got.Totals).To(HaveKey(forge.Comment))
		Expect(got.Totals).To(HaveKey(forge.Review))
		Expect(got.Totals).To(HaveKey(forge.InlineComment))
		Expect(kindCount(got.Items, forge.Comment)).To(BeNumerically(">=", 1))
		Expect(kindCount(got.Items, forge.Review)).To(BeNumerically(">=", 3))
		Expect(got.Items).To(ContainElement(SatisfyAll(
			HaveField("Kind", forge.Review),
			HaveField("Actor.IsBot", true),
			HaveField("Actor.CanPush", true),
			HaveField("Actor.CanPushKnown", true),
		)))
		Expect(oldestFirst(got.Items)).To(BeTrue(), "items %v", got.Items)
		Expect(got.Events).To(ContainElement(HaveField("Kind", BeElementOf(forge.Labeled, forge.Unlabeled))))
		Expect(got.Events).To(ContainElement(HaveField("Kind", forge.Merged)))
	})

	It("reads the open pull request's force-push with its actor", func(ctx SpecContext) {
		got, err := client.Content(ctx, open, forge.MaxWindow)

		Expect(err).NotTo(HaveOccurred())
		AddReportEntry("content of #3", fmt.Sprintf("totals %v, %d items, %d events", got.Totals, len(got.Items), len(got.Events)))
		Expect(oldestFirst(got.Items)).To(BeTrue(), "items %v", got.Items)
		Expect(got.Events).To(ContainElement(SatisfyAll(
			HaveField("Kind", forge.ForcePushed),
			HaveField("Actor.Login", Not(BeEmpty())),
			HaveField("After", Not(BeEmpty())),
		)))
	})

	It("reads the checks of both pull requests' heads", func(ctx SpecContext) {
		got, err := client.Checks(ctx, []forge.Detection{merged, open})

		Expect(err).NotTo(HaveOccurred())
		for _, d := range []forge.Detection{merged, open} {
			Expect(got).To(HaveKey(d.NodeID), "#%d", d.Ref.Number)
			hc := got[d.NodeID]
			Expect(hc.Err).NotTo(HaveOccurred(), "#%d", d.Ref.Number)
			Expect(hc.HeadOID).NotTo(BeEmpty(), "#%d", d.Ref.Number)
			AddReportEntry(fmt.Sprintf("checks of #%d", d.Ref.Number), fmt.Sprintf("head %s, checks %v", hc.HeadOID, hc.Checks))
			for _, c := range hc.Checks {
				Expect(c.Name).NotTo(BeEmpty(), "#%d", d.Ref.Number)
				Expect(c.Status).To(BeElementOf("REQUESTED", "QUEUED", "IN_PROGRESS", "COMPLETED", "WAITING", "PENDING"),
					"#%d check %q", d.Ref.Number, c.Name)
			}
		}
	})
})
