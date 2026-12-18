package session

// maxID bounds a session id: a Claude Code session's id is a UUID, 36
// characters.
const maxID = 128

// ValidID reports whether id can be a session's id: 1 to 128 characters of
// [A-Za-z0-9._-], as every Claude Code session's id is. An id that passes
// is safe to print, so the daemon checks every id where it comes in: a
// request, the registrations file, the bindings file.
func ValidID(id string) bool {
	if id == "" || len(id) > maxID {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != '-' {
			return false
		}
	}
	return true
}
