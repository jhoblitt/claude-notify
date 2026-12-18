package registry

import "github.com/jhoblitt/claude-notify/internal/session"

// validSessionID is session.ValidID, in a file of its own because this
// package names many a parameter session.
func validSessionID(id string) bool { return session.ValidID(id) }
