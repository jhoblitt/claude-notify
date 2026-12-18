package deliver

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jhoblitt/claude-notify/internal/registry"
)

// viaWords are the words the store keeps a digest's path in.
var viaWords = map[via]string{viaSocket: "socket", viaPrompt: "prompt", viaStart: "session-start"}

// KeepInFlight gives the store, with each session's queue, its digests in
// flight, for the deliverer of the next start to take back: every open
// digest but a hook reply not acknowledged, whose acknowledgement token is
// not kept, so its facts wait again. The daemon calls it once it has
// stopped, before the store is closed. A session whose digests cannot be
// kept is logged; its facts wait after the start.
func (d *Deliverer) KeepInFlight(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(d.sessions)) {
		s := d.sessions[id]
		var open []registry.OpenDigest
		for _, od := range s.digests {
			if od.state == DigestOffered {
				continue
			}
			kept := registry.OpenDigest{
				Token: od.token, Via: viaWords[od.kind], State: string(od.state), At: od.at, TurnBegun: od.turnBegun,
			}
			for i := range s.queue {
				if s.queue[i].in == od {
					kept.Facts = append(kept.Facts, i)
				}
			}
			if len(kept.Facts) > 0 {
				open = append(open, kept)
			}
		}
		if len(open) == 0 {
			continue
		}
		if err := d.deps.Store.SetInFlight(id, factsOf(s.queue), open); err != nil {
			d.log.ErrorContext(ctx, "keeping digests in flight failed; their facts wait after the start",
				slog.String("session", id), slog.Any("error", err))
		}
	}
}

// takeInFlight opens again, in s, the digests in flight the store kept for
// it at the last clean stop, marking each restored, and opens s's turn when
// one of them is in it, as the prompt that began it did. A digest kept in a
// state its path cannot be in, one whose time is after now, which would put
// its deadlines off by as much, or one that carries no fact of the queue, is
// not opened, and its facts wait. d.mu must be held.
func (d *Deliverer) takeInFlight(id string, s *sessionState) {
	now := d.deps.Clock.Now()
	for _, kept := range d.deps.Store.TakeInFlight(id) {
		od, ok := restoredDigest(kept, now)
		if !ok {
			continue
		}
		carried := false
		for _, i := range kept.Facts {
			if i >= 0 && i < len(s.queue) && s.queue[i].waiting() {
				s.queue[i].in, carried = od, true
			}
		}
		if carried {
			s.digests = append(s.digests, od)
		}
	}
	s.turnOpen = slices.ContainsFunc(s.digests, (*openDigest).inThisTurn)
}

// restoredDigest is the open digest kept describes, and false when its time
// is after now or its path and state do not go together: a frame is written
// or delivered, a hook reply kept only once acknowledged.
func restoredDigest(kept registry.OpenDigest, now time.Time) (*openDigest, bool) {
	var kind via
	for v, word := range viaWords {
		if word == kept.Via {
			kind = v
		}
	}
	state := DigestState(kept.State)
	switch {
	case kept.Token == "", kept.At.After(now):
		return nil, false
	case kind == viaSocket && (state == DigestWritten || state == DigestDelivered),
		(kind == viaPrompt || kind == viaStart) && state == DigestAcknowledged:
	default:
		return nil, false
	}
	return &openDigest{
		kind: kind, state: state, token: kept.Token, at: kept.At,
		turnBegun: kind == viaStart && kept.TurnBegun, restored: true,
	}, true
}
