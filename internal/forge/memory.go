package forge

import "time"

// Remembered is what a client remembers of one subject from its content
// reads: the detection's updated-at time, state and labels at the read, and
// the events it read for them, oldest first. Of each event only its kind,
// its actor's login, its name and its after are kept; whether the actor is
// the account, or a bot, is the provider's to decide when the entry is used.
type Remembered struct {
	NodeID    string
	UpdatedAt time.Time
	State     string
	Labels    []string
	Events    []Event
}

// Memory is a client's memory of what it read, which the core keeps across
// a restart: it takes the entries of the subjects still bound at the end of
// a sweep and at a stop, and gives them back at the next start. It is only
// a cache: a memory given nothing reads as a client that never read.
type Memory interface {
	// Changes counts the changes to what Export returns: equal counts read
	// at two moments mean Export returns the same between them.
	Changes() uint64
	// Export returns the entries of the subjects whose node ids keep
	// accepts.
	Export(keep func(nodeID string) bool) []Remembered
	// Import gives the memory the entries a previous run exported. An entry
	// of a subject the memory already holds is ignored.
	Import(entries []Remembered)
}

// Remembering is a provider whose clients keep a Memory: NewMemory makes one
// for a host, which the client is given in HostConfig.Memory and the core
// keeps across a restart.
type Remembering interface {
	NewMemory() Memory
}
