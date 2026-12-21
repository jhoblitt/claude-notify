package daemon_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// cadence is one row of the read-cadence table. before runs ahead of a
// first sweep at t0, after between it and the sweeps counted; the clock
// moves on by step before each of those sweeps, and the reads of the last
// are compared with the row's. The harness sweeps every minute, reads CI at
// once for 5 min after a change, every 15 min otherwise, and waits up to
// 2 min for green, reading every sweep until a minute past that.
type cadence struct {
	before, after func(h *harness)
	sweeps        int // after the first; zero checks the first sweep itself
	step          time.Duration
	content, ci   bool
}

var (
	stuck   = forge.Check{Name: "unit", Status: "IN_PROGRESS"}
	queued  = forge.Check{Name: "unit", Status: "QUEUED"}
	waiting = forge.Check{Name: "deploy", Status: "WAITING"}
)

var _ = Describe("read cadence", func() {
	DescribeTable("which reads a sweep makes for an observed pull request",
		func(ctx SpecContext, c cadence) {
			h := newHarness()
			h.bind(s1, 1, registry.Subscriber)
			h.observe(s1, 1)
			if c.before != nil {
				c.before(h)
			}
			h.cycle(ctx)
			if c.after != nil {
				c.after(h)
			}
			for range c.sweeps {
				h.mu.Lock()
				h.calls = nil
				h.mu.Unlock()
				h.advance(c.step)
				h.cycle(ctx)
			}
			calls := h.called()
			contentRead, ciRead := count(calls, "content:") > 0, count(calls, "checks") > 0
			Expect(contentRead).To(Equal(c.content), "content read; calls %v", calls)
			Expect(ciRead).To(Equal(c.ci), "ci read; calls %v", calls)
		},
		Entry("the first sweep after start reads both", cadence{content: true, ci: true}),
		Entry("the first sweep after a restart reads both", cadence{
			after: func(h *harness) { h.rebuild() }, sweeps: 1, step: time.Minute, content: true, ci: true,
		}),
		Entry("updatedAt moved reads content", cadence{
			after:  func(h *harness) { moveDetection(h, func(d *forge.Detection) { d.UpdatedAt = t0 }) },
			sweeps: 1, step: time.Minute, content: true,
		}),
		Entry("a head change reads CI at once", cadence{
			after:  func(h *harness) { moveDetection(h, func(d *forge.Detection) { d.HeadOID = head2 }) },
			sweeps: 1, step: time.Minute, ci: true,
		}),
		Entry("a rollup change reads CI at once", cadence{
			after:  func(h *harness) { moveDetection(h, func(d *forge.Detection) { d.Rollup = "FAILURE" }) },
			sweeps: 1, step: time.Minute, ci: true,
		}),
		Entry("a head change keeps CI read every sweep through the fast window", cadence{
			after: func(h *harness) {
				moveDetection(h, func(d *forge.Detection) { d.HeadOID = head2 })
				setChecks(h, queued)
			},
			sweeps: 4, step: time.Minute, ci: true,
		}),
		Entry("past the fast window a head waiting on a queued check is read slowly", cadence{
			after: func(h *harness) {
				moveDetection(h, func(d *forge.Detection) { d.HeadOID = head2 })
				setChecks(h, queued)
			},
			sweeps: 6, step: time.Minute,
		}),
		Entry("a reported-green head on its slow cycle reads nothing", cadence{
			sweeps: 1, step: 20 * time.Minute,
		}),
		Entry("a failing head off its slow cycle reads nothing", cadence{
			before: failingHead, sweeps: 1, step: 14 * time.Minute,
		}),
		Entry("a failing head on its slow cycle reads CI", cadence{
			before: failingHead, sweeps: 1, step: 15 * time.Minute, ci: true,
		}),
		Entry("a record waiting out its green grace reads CI every sweep", cadence{
			after: func(h *harness) {
				rec := h.records[recordKey{s1, ref(1)}]
				rec.GreenReported, rec.GreenSince, rec.SettledSince = false, t0, t0
				h.records[recordKey{s1, ref(1)}] = rec
			},
			sweeps: 1, step: 30 * time.Second, ci: true,
		}),
		Entry("a head with no checks reads CI every sweep while its wait lasts", cadence{
			before: func(h *harness) { settledAt(h, t0) }, sweeps: 1, step: time.Minute, ci: true,
		}),
		Entry("a head with no checks reads CI on the sweep its wait ends", cadence{
			before: func(h *harness) { settledAt(h, t0) }, sweeps: 2, step: time.Minute, ci: true,
		}),
		Entry("a head with no checks reads CI on the first sweep after its wait ends", cadence{
			before: func(h *harness) { settledAt(h, t0) }, sweeps: 2, step: 90 * time.Second, ci: true,
		}),
		Entry("a head with no checks reads CI slowly once its wait is over", cadence{
			before: func(h *harness) { settledAt(h, t0) }, sweeps: 4, step: time.Minute,
		}),
		Entry("a head whose only check awaits approval reads CI slowly once its wait is over", cadence{
			before: func(h *harness) { settledAt(h, t0, waiting) }, sweeps: 4, step: time.Minute,
		}),
		Entry("a check running reads CI every sweep", cadence{
			before: func(h *harness) { failingWith(h, stuck) }, sweeps: 1, step: time.Minute, ci: true,
		}),
		Entry("a check stuck running past the bound reads CI slowly", cadence{
			before: func(h *harness) { failingWith(h, stuck) },
			after:  func(h *harness) { h.advance(2 * time.Hour) },
			sweeps: 2, step: time.Minute,
		}),
		Entry("a queued check does not read CI every sweep", cadence{
			before: func(h *harness) { failingWith(h, queued) }, sweeps: 1, step: time.Minute,
		}),
		Entry("a sweep below the budget floor reads neither, even when due", cadence{
			after: func(h *harness) {
				moveDetection(h, func(d *forge.Detection) { d.UpdatedAt, d.HeadOID = t0, head2 })
				h.budget.Remaining = 0
			},
			sweeps: 1, step: time.Minute,
		}),
	)
})

var _ = Describe("content cadence a provider declares", func() {
	var (
		h  *harness
		tr *toy.Reader
	)

	// withToy adds a toy host, its declaration amended by each of amend,
	// with proposal 1 bound, detected as det makes it.
	withToy := func(det func(*forge.Detection), amend ...func(*forge.Declaration)) {
		var host daemon.Host
		host, tr = toyAt(toyHost, amend...)
		h.extra = []daemon.Host{host}
		h.rebuild()
		h.bindOn(tr, toyHost, s1, 1)
		if det != nil {
			redetect(tr, det)
		}
	}

	// sweepEach sweeps once a minute for minutes, and returns how many
	// content reads the toy host had after each sweep.
	sweepEach := func(ctx context.Context, minutes int) []int {
		GinkgoHelper()
		out := make([]int, minutes)
		for i := range out {
			h.advance(time.Minute)
			h.cycle(ctx)
			out[i] = count(tr.Calls(), "Content")
		}
		return out
	}

	rereadEveryTen := func(d *forge.Declaration) { d.Reread = 10 * time.Minute }

	BeforeEach(func() {
		h = newHarness()
	})

	It("reads content at the first sweep, not nine minutes later, and again at ten with a Reread of ten minutes",
		func(ctx SpecContext) {
			withToy(nil, rereadEveryTen)
			h.cycle(ctx)

			Expect(sweepEach(ctx, 10)).To(Equal([]int{1, 1, 1, 1, 1, 1, 1, 1, 1, 2}))
		})

	It("never reads unchanged content again without a Reread", func(ctx SpecContext) {
		withToy(nil)
		h.cycle(ctx)

		Expect(sweepEach(ctx, 10)).To(HaveEach(1))
	})

	DescribeTable("reads content again on a fingerprint",
		func(ctx SpecContext, from, to string, again bool) {
			withToy(func(d *forge.Detection) { d.Fingerprint = from }, rereadEveryTen)
			h.cycle(ctx)
			redetect(tr, func(d *forge.Detection) { d.Fingerprint = to })

			h.advance(time.Minute)
			h.cycle(ctx)

			want := 1
			if again {
				want = 2
			}
			Expect(count(tr.Calls(), "Content")).To(Equal(want))
		},
		Entry("that moved, alone", "aa", "bb", true),
		Entry("that appeared", "", "bb", true),
		Entry("never when it is gone", "aa", "", false),
		Entry("never when it stayed", "aa", "aa", false),
	)

	It("makes the reads of an unmetered host whatever budget it reports, and logs no floor", func(ctx SpecContext) {
		withToy(nil, func(d *forge.Declaration) { d.Unmetered = true })
		tr.SetBudget(forge.Budget{})

		h.cycle(ctx)

		Expect(tr.Calls()).To(ContainElements("Content", "Checks:"+toyNode(1)))
		Expect(h.logs.String()).NotTo(ContainSubstring("below the floor"))
	})
})

// redetect changes how r detects toy proposal 1.
func redetect(r *toy.Reader, change func(*forge.Detection)) {
	det := toyDetection(1)
	change(&det)
	r.Put(det, content())
}

func moveDetection(h *harness, change func(*forge.Detection)) {
	d := h.dets[node(1)]
	change(&d)
	h.dets[node(1)] = d
	h.checks[node(1)] = forge.HeadChecks{HeadOID: d.HeadOID, Checks: green}
}

func setChecks(h *harness, checks ...forge.Check) {
	d := h.dets[node(1)]
	h.checks[node(1)] = forge.HeadChecks{HeadOID: d.HeadOID, Checks: checks}
}

// failingHead gives thread 1 a record and checks failing on head1, so it is
// never reported green.
func failingHead(h *harness) {
	failingWith(h)
}

// failingWith is failingHead with more checks beside the failing one.
func failingWith(h *harness, more ...forge.Check) {
	checks := append([]forge.Check{{Name: "lint", Status: "COMPLETED", Conclusion: "FAILURE"}}, more...)
	h.records[recordKey{s1, ref(1)}] = baselinedWith(1, checks, t0.Add(-time.Hour))
	setChecks(h, checks...)
}

// settledAt gives thread 1 a record settled at at, never green: no checks,
// or only checks that pass nothing.
func settledAt(h *harness, at time.Time, checks ...forge.Check) {
	if checks == nil {
		checks = []forge.Check{}
	}
	h.records[recordKey{s1, ref(1)}] = baselinedWith(1, checks, at)
	setChecks(h, checks...)
}
