package deliver

import "time"

// retry is one of a session's two socket retry counts: undelivered frames,
// or turns that ended without a stop. After the first fault one more frame
// may go after the retry gap; after the second, none until the count is
// cleared.
type retry struct {
	faults int
	at     time.Time // when the one retry may go
}

func (r *retry) allows(now time.Time) bool {
	return r.faults == 0 || (r.faults == 1 && !now.Before(r.at))
}

func (r *retry) fault(now time.Time, gap time.Duration) {
	r.faults = min(r.faults+1, 2)
	if r.faults == 1 {
		r.at = now.Add(gap)
	}
}

func (r *retry) reset() {
	*r = retry{}
}
