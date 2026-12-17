package cli

import "github.com/jhoblitt/claude-notify/internal/forge"

// ScannedEvent is what the post-tool-use hook keeps of an event, and how
// many bytes of it its decoder was given.
type ScannedEvent struct {
	Session, Agent string
	Threads        []forge.ThreadRef
	Decoded        int64
}

// ScanToolEvent scans data, a PostToolUse event, as the hook does, over reg
// and hosts.
func ScanToolEvent(data []byte, reg *forge.Registry, hosts []forge.Host) ScannedEvent {
	ev := scanToolEvent(data, func(s string) (forge.ThreadRef, bool) { return reg.Recognize(s, hosts) })
	return ScannedEvent{Session: ev.session, Agent: ev.agent, Threads: ev.refs, Decoded: ev.decoded}
}
