package daemon

import "github.com/jhoblitt/claude-notify/internal/registry"

// inferredMarks are the marks of a subscriber binding no command made, by
// the stored word of how it was made.
var inferredMarks = map[string]string{
	registry.OriginCreation.String():   "inferred at creation",
	registry.OriginTranscript.String(): "inferred from the transcript",
	registry.OriginCommitted.String():  "inferred from commits",
	registry.OriginBackport.String():   "inferred as a backport",
	registry.OriginFork.String():       "inferred from a private fork",
}

// InferredMark is the mark status and a monitor give a subscriber binding
// no command made, whose origin's stored word is origin: one of a fixed set
// of words, and "inferred" for any origin it does not name, an empty one
// included, so that nothing of origin itself is ever shown.
func InferredMark(origin string) string {
	if m, ok := inferredMarks[origin]; ok {
		return m
	}
	return "inferred"
}
