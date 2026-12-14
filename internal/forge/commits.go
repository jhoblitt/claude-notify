package forge

const (
	// CommitBatchSize is the most pull requests one CommitsBy call of the
	// GitHub client reads, all in one request.
	CommitBatchSize = 20
	// CommitWindow is how many of a pull request's most recent commits the
	// GitHub client's CommitsBy reads.
	CommitWindow = 30
)

// Commits is what CommitsBy read of one pull request.
type Commits struct {
	// Ref is the reference as it was asked for.
	Ref ThreadRef
	// Detection holds GitHub's name for the thread, its node and repository
	// ids, its kind, its state and whether the viewer opened it; no other
	// field is set.
	Detection Detection
	// OIDs are the ids, in lower case, of those of its CommitWindow most
	// recent commits whose committer GitHub links to the login asked
	// about, oldest first; an id that is not a full hexadecimal commit id
	// is left out.
	OIDs []string
	// Err is set when this pull request alone could not be read; it matches
	// ErrNotFound when GitHub does not show it.
	Err error
}

// CommitID reports whether oid is a full SHA-1 or SHA-256 commit id in
// hexadecimal, so that it can reach a git command line or be compared with
// git's output.
func CommitID(oid string) bool {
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
