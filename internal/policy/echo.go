package policy

import (
	"context"

	"github.com/jhoblitt/claude-notify/internal/differ"
)

//go:generate go tool counterfeiter -generate

// CommitFinder reports whether the git repository at dir has commit oid.
//
//counterfeiter:generate . CommitFinder
type CommitFinder interface {
	HasCommit(ctx context.Context, dir, oid string) (bool, error)
}

// echo reports whether f is the session's or the account's own action
// coming back, which is suppressed. ownHead is the judgment ownHead made
// for a head change.
func echo(f differ.Fact, class AuthorClass, ownHead bool) bool {
	switch f.Kind {
	case differ.LabelsAdded, differ.LabelsRemoved, differ.DraftChanged:
		return class == Self
	case differ.HeadChanged:
		return ownHead
	}
	return false
}

// ownHead reports whether a head change is the account's own: a force-push
// recorded as the account's on h, or an ordinary push whose new head the
// session's repository at dir already has. A check that cannot be made, or
// fails, makes it not the account's own.
func (p *Policy) ownHead(ctx context.Context, f differ.Fact, h *hostRules, dir string) bool {
	switch f.Value {
	case differ.ValueForcePushed:
		return p.isViewer(f.Actor, h)
	case differ.ValuePushed:
		if dir == "" || p.finder == nil || !commitID(f.HeadOID) {
			return false
		}
		found, err := p.finder.HasCommit(ctx, dir, f.HeadOID)
		return err == nil && found
	}
	return false
}

// commitID reports whether oid is a full SHA-1 or SHA-256 commit id, so
// that nothing else from GitHub reaches a git command line.
func commitID(oid string) bool {
	if len(oid) != 40 && len(oid) != 64 {
		return false
	}
	for _, c := range oid {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
