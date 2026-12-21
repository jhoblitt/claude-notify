package daemon

import "github.com/jhoblitt/claude-notify/internal/forge"

// SameKey reports whether inference remembers a and b under one key.
func SameKey(a, b forge.ThreadRef) bool { return keyOf(a) == keyOf(b) }

// CompareRefs orders a and b as inference orders the references it holds.
func CompareRefs(a, b forge.ThreadRef) int { return compareKeys(keyOf(a), keyOf(b)) }

// SubscribedByName exposes subscribedByName to the specs.
var SubscribedByName = subscribedByName
