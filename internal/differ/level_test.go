package differ_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
)

var _ = Describe("Level", func() {
	DescribeTable("states the level a baseline of the same thread states",
		func(mutate func(*differ.Input)) {
			in := input(func(in *differ.Input) {
				in.HavePrev = false
				if mutate != nil {
					mutate(in)
				}
			})
			facts, next := diff(in)
			Expect(facts).To(HaveLen(1))

			Expect(differ.Level(ref, next)).To(Equal(facts[0]))
		},
		Entry("no CI read yet", nil),
		Entry("a draft with checks running", func(in *differ.Input) {
			in.Cur.Draft = true
			in.Checks = []forge.Check{running("unit")}
		}),
		Entry("a head with no checks at all", func(in *differ.Input) {
			in.Checks = []forge.Check{}
		}),
		Entry("a head with a check queued", func(in *differ.Input) {
			in.Checks = []forge.Check{queued("unit")}
		}),
		Entry("a head with a check awaiting approval", func(in *differ.Input) {
			in.Checks = []forge.Check{awaitApproval("deploy")}
		}),
		Entry("checks failing, none running", func(in *differ.Input) {
			in.Checks = []forge.Check{failed("unit"), failed("lint"), passed("build")}
		}),
		Entry("checks green", func(in *differ.Input) {
			in.Cur.ReviewDecision = "APPROVED"
			in.Checks = []forge.Check{passed("unit")}
		}),
		Entry("checks green but the rollup failing", func(in *differ.Input) {
			in.Cur.Rollup = "FAILURE"
			in.Checks = []forge.Check{passed("unit")}
		}),
		Entry("checks green but not every check read", func(in *differ.Input) {
			in.ChecksIncomplete = true
			in.Checks = []forge.Check{passed("unit")}
		}),
		Entry("merged, with no head", func(in *differ.Input) {
			in.Cur.State = "MERGED"
			in.Cur.HeadOID = ""
			in.ChecksHeadOID = ""
		}),
	)

	It("states pending, not green, while checks run again after green was reported", func() {
		d := differ.Delivered{
			State: "OPEN", HeadOID: "head2", GreenReported: true, HeadChecks: []string{"unit"},
		}
		Expect(differ.Level(ref, d).CI).To(Equal(differ.CIStatePending))
	})

	It("states that no check has reported on a read head with none, though green was reported", func() {
		d := differ.Delivered{
			State: "OPEN", HeadOID: "head2", GreenReported: true,
			SettledSince: now.Add(-time.Hour),
		}
		Expect(differ.Level(ref, d).CI).To(Equal(differ.CIStateNoChecks))
	})

	It("states green while the head holds green, before it is reported", func() {
		d := differ.Delivered{
			State: "OPEN", HeadOID: "head2", HeadChecks: []string{"unit"},
			GreenSince: now, SettledSince: now,
		}
		Expect(differ.Level(ref, d).CI).To(Equal(differ.CIStateGreen))
	})

	It("shares no slice with the record", func() {
		d := differ.Delivered{State: "OPEN", HeadOID: "head1", FailingChecks: []string{"unit"}}
		f := differ.Level(ref, d)
		f.Names[0] = "changed"
		Expect(d.FailingChecks).To(Equal([]string{"unit"}))
	})

	It("never marks the level a wake fact", func() {
		Expect(differ.Level(ref, differ.Delivered{State: "OPEN"}).Wake).To(BeFalse())
	})
})
