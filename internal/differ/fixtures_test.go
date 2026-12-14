package differ_test

import (
	"time"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

const (
	grace     = 2 * time.Minute
	fewerWait = 10 * time.Minute
)

var (
	ref = forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 7}
	now = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	// hourAgo is when c1, the newest item already delivered, was created.
	hourAgo = now.Add(-time.Hour)
	alice   = forge.Actor{Login: "alice", Standing: "MEMBER"}
	bob     = forge.Actor{Login: "bob", Standing: "NONE"}
	me      = forge.Actor{Login: "me", IsViewer: true, Standing: "OWNER"}
)

// input is an open pull request on head1 with one known comment, created
// an hour ago, and the label "bug", unchanged since it was last delivered.
// mutate applies the change under test.
func input(mutate func(*differ.Input)) differ.Input {
	decl := github.Declaration()
	in := differ.Input{
		Decl:     &decl,
		HavePrev: true,
		Prev: differ.Delivered{
			State:          "OPEN",
			ReviewDecision: "REVIEW_REQUIRED",
			HeadOID:        "head1",
			SeenItems:      map[string]time.Time{"c1": {}},
			Totals:         map[forge.ItemKind]int{forge.Comment: 1},
			Labels:         []string{"bug"},
			ReviewStates:   map[string]string{},
			NewestItemAt:   hourAgo,
		},
		Cur: forge.Detection{
			Ref:            ref,
			Kind:           forge.Change,
			State:          "OPEN",
			HeadOID:        "head1",
			ReviewDecision: "REVIEW_REQUIRED",
			Labels:         []string{"bug"},
		},
		Content: &forge.Content{
			Items:  []forge.Item{{ID: "c1", Kind: forge.Comment, Actor: alice, CreatedAt: hourAgo}},
			Totals: map[forge.ItemKind]int{forge.Comment: 1},
		},
		ChecksHeadOID: "head1",
		Now:           now,
	}
	if mutate != nil {
		mutate(&in)
	}
	return in
}

func diff(in differ.Input) ([]differ.Fact, differ.Delivered) {
	return differ.Diff(in, grace, fewerWait)
}

func check(name, status, conclusion string) forge.Check {
	return forge.Check{Name: name, Status: status, Conclusion: conclusion}
}

func passed(name string) forge.Check        { return check(name, "COMPLETED", "SUCCESS") }
func failed(name string) forge.Check        { return check(name, "COMPLETED", "FAILURE") }
func running(name string) forge.Check       { return check(name, "IN_PROGRESS", "") }
func queued(name string) forge.Check        { return check(name, "QUEUED", "") }
func awaitApproval(name string) forge.Check { return check(name, "WAITING", "") }
