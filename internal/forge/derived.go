package forge

// Derived is an open subject a provider recognized as derived from another
// subject of the same path: on GitHub, a pull request the Mergify app opened
// to backport another pull request of the same repository.
type Derived struct {
	Ref            ThreadRef
	NodeID, RepoID string
	ViewerIsAuthor bool
	// Assigned is set when the provider lists the account a Derived call
	// searched for among its assignees.
	Assigned bool
	// Of is the number of the subject it derives from.
	Of int
}

// DerivedSearch is what one Derived call found.
type DerivedSearch struct {
	// Found are the hits recognized as derived subjects, each once, in the
	// order they were read.
	Found []Derived
	// Failed holds the repositories of every group a search request failed
	// or ran out of its own time for.
	Failed []string
	// Cut holds the repositories of every group ctx ended before it was
	// read in full, no request of its having failed.
	Cut []string
	// Unread holds the repositories of every group that had results left
	// when the request bound was reached.
	Unread []string
	// AssignedFailed, AssignedCut and AssignedUnread say of the search for
	// the subjects assigned to the account what Failed, Cut and Unread say
	// of a group's.
	AssignedFailed, AssignedCut, AssignedUnread bool
}

// Original is what OriginalBy read of the subject a derived subject derives
// from.
type Original struct {
	// Detection holds the provider's name for the thread, its node and
	// repository ids, its kind, its state and whether the viewer opened it;
	// no other field is set.
	Detection Detection
	// MergedByAccount is set when the provider records the login asked about
	// as the account that merged it.
	MergedByAccount bool
	// ApprovedByAccount is set when the provider lists an approving review
	// the login asked about submitted on it.
	ApprovedByAccount bool
}
