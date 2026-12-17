package differ_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
)

func ciFailing(inProgress int, names ...string) differ.Fact {
	return differ.Fact{Kind: differ.CIFailing, Thread: ref, Names: names, Count: inProgress, HeadOID: "head1"}
}

// unidentified is a failure GitHub's rollup reports and no check read names.
var unidentified = differ.Fact{Kind: differ.CIFailing, Thread: ref, HeadOID: "head1"}

func ciPassed() differ.Fact {
	return differ.Fact{Kind: differ.CIPassed, Thread: ref, HeadOID: "head1"}
}

var _ = Describe("Diff on CI results", func() {
	DescribeTable("reports failures and passes for the current head",
		func(mutate func(*differ.Input), want []differ.Fact) {
			got, _ := diff(input(mutate))

			Expect(got).To(Equal(want))
		},
		Entry("first failure at once, with what is still in progress", func(in *differ.Input) {
			in.Checks = []forge.Check{failed("unit"), running("e2e"), running("build"), queued("docs")}
		}, []differ.Fact{ciFailing(2, "unit")}),
		Entry("failing set grows", func(in *differ.Input) {
			in.Prev.FailingChecks = []string{"unit"}
			in.Checks = []forge.Check{failed("unit"), failed("lint")}
		}, []differ.Fact{ciFailing(0, "lint", "unit")}),
		Entry("failing set shrinks", func(in *differ.Input) {
			in.Prev.FailingChecks = []string{"lint", "unit"}
			in.Checks = []forge.Check{failed("unit"), passed("lint")}
		}, []differ.Fact{ciFailing(0, "unit")}),
		Entry("failing set unchanged as other checks finish", func(in *differ.Input) {
			in.Prev.FailingChecks = []string{"unit"}
			in.Checks = []forge.Check{failed("unit"), passed("lint"), running("e2e")}
		}, []differ.Fact(nil)),
		Entry("every failing conclusion counts as failing", func(in *differ.Input) {
			in.Checks = []forge.Check{
				check("a", "COMPLETED", "TIMED_OUT"),
				check("b", "COMPLETED", "CANCELLED"), //nolint:misspell // GitHub's CheckConclusionState spelling
				check("c", "COMPLETED", "STARTUP_FAILURE"),
				check("d", "COMPLETED", "ERROR"),
				check("e", "COMPLETED", "ACTION_REQUIRED"),
				check("f", "COMPLETED", "NEUTRAL"),
				check("g", "COMPLETED", "SKIPPED"),
			}
		}, []differ.Fact{ciFailing(0, "a", "b", "c", "d")}),
		Entry("a check awaiting approval does not block a failing-set report", func(in *differ.Input) {
			in.Checks = []forge.Check{failed("unit"), awaitApproval("deploy")}
		}, []differ.Fact{ciFailing(0, "unit")}),
		Entry("the latest result for a check name wins while the rollup does not fail", func(in *differ.Input) {
			in.Checks = []forge.Check{failed("unit"), passed("unit"), failed("lint")}
		}, []differ.Fact{ciFailing(0, "lint")}),
		Entry("pending is never reported", func(in *differ.Input) {
			in.Checks = []forge.Check{running("unit"), queued("lint"), awaitApproval("deploy")}
		}, []differ.Fact(nil)),
		Entry("a re-run clearing the failing set to pending is not reported", func(in *differ.Input) {
			in.Prev.FailingChecks = []string{"unit"}
			in.Checks = []forge.Check{running("unit"), passed("lint")}
		}, []differ.Fact(nil)),
		Entry("results for a commit that is no longer the head are discarded", func(in *differ.Input) {
			in.ChecksHeadOID = "head0"
			in.Checks = []forge.Check{failed("unit")}
		}, []differ.Fact(nil)),
		Entry("green first observed", func(in *differ.Input) {
			in.Checks = []forge.Check{passed("unit")}
		}, []differ.Fact(nil)),
		Entry("green held less than the grace period", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-grace + time.Second)
			in.Checks = []forge.Check{passed("unit")}
		}, []differ.Fact(nil)),
		Entry("green held for the grace period", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-grace)
			in.Prev.PrevHeadChecks = []string{"unit"}
			in.Checks = []forge.Check{passed("unit"), check("docs", "COMPLETED", "SKIPPED")}
		}, []differ.Fact{ciPassed()}),
		Entry("green already reported for this head", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-time.Hour)
			in.Prev.GreenReported = true
			in.Checks = []forge.Check{passed("unit")}
		}, []differ.Fact(nil)),
		Entry("checks waiting for a person do not block green, and are counted", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-time.Hour)
			in.Checks = []forge.Check{passed("unit"), awaitApproval("deploy"), check("env", "COMPLETED", "ACTION_REQUIRED")}
		}, []differ.Fact{{Kind: differ.CIPassed, Thread: ref, HeadOID: "head1", Count: 2}}),
		Entry("only checks awaiting approval is not green", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-time.Hour)
			in.Checks = []forge.Check{awaitApproval("deploy")}
		}, []differ.Fact(nil)),
		Entry("a queued check blocks green", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-time.Hour)
			in.Checks = []forge.Check{passed("unit"), queued("lint")}
		}, []differ.Fact(nil)),
		Entry("a requested check blocks green", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-time.Hour)
			in.Checks = []forge.Check{passed("unit"), check("lint", "REQUESTED", "")}
		}, []differ.Fact(nil)),
		Entry("a pending check run blocks green", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-time.Hour)
			in.Checks = []forge.Check{passed("unit"), check("lint", "PENDING", "")}
		}, []differ.Fact(nil)),
		Entry("a stale conclusion blocks green without failing", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-time.Hour)
			in.Checks = []forge.Check{passed("unit"), check("lint", "COMPLETED", "STALE")}
		}, []differ.Fact(nil)),
		Entry("green missing a previous head's check, before the longer wait", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-fewerWait + time.Second)
			in.Prev.SettledSince = now.Add(-fewerWait + time.Second)
			in.Prev.PrevHeadChecks = []string{"e2e", "unit"}
			in.Checks = []forge.Check{passed("unit")}
		}, []differ.Fact(nil)),
		Entry("only checks awaiting approval, missing a previous head's check, after the longer wait", func(in *differ.Input) {
			in.Prev.SettledSince = now.Add(-fewerWait)
			in.Prev.PrevHeadChecks = []string{"e2e", "unit"}
			in.Checks = []forge.Check{awaitApproval("deploy")}
		}, []differ.Fact(nil)),
		Entry("green first seen now, missing a previous head's check, past the longer wait", func(in *differ.Input) {
			in.Prev.SettledSince = now.Add(-fewerWait)
			in.Prev.PrevHeadChecks = []string{"e2e", "unit"}
			in.Checks = []forge.Check{passed("unit")}
		}, []differ.Fact(nil)),
		Entry("green missing a previous head's check, after the longer wait", func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-grace)
			in.Prev.SettledSince = now.Add(-fewerWait)
			in.Prev.PrevHeadChecks = []string{"e2e", "unit"}
			in.Checks = []forge.Check{passed("unit")}
		}, []differ.Fact{{
			Kind: differ.CIPassed, Thread: ref, HeadOID: "head1",
			Value: differ.ValueFewerChecks, Names: []string{"e2e"},
		}}),
		Entry("a new head discards the old head's CI state", func(in *differ.Input) {
			in.Prev.HeadOID = "head0"
			in.Prev.FailingChecks = []string{"unit"}
			in.Prev.GreenReported = true
			in.Checks = []forge.Check{failed("unit")}
		}, []differ.Fact{
			{Kind: differ.HeadChanged, Thread: ref, Value: differ.ValuePushed, HeadOID: "head1"},
			ciFailing(0, "unit"),
		}),
	)

	Describe("against the rollup GitHub reports for the head", func() {
		var in differ.Input
		cycle := func(at time.Time, rollup string, checks ...forge.Check) []differ.Fact {
			in.Now = at
			in.Cur.Rollup = rollup
			in.Checks = append([]forge.Check{}, checks...)
			facts, next := diff(in)
			in.Prev = next
			return facts
		}

		BeforeEach(func() {
			in = input(nil)
		})

		It("reports no pass while the rollup fails, and one failure without names", func() {
			// Two workflows each with a job named "build": the later pass hides
			// the earlier failure in the set read by name.
			in.Prev.GreenSince = now.Add(-time.Hour)

			Expect(cycle(now, "FAILURE", failed("build"), passed("build"))).To(Equal([]differ.Fact{unidentified}))
			Expect(cycle(now.Add(grace), "FAILURE", failed("build"), passed("build"))).To(BeEmpty())
			Expect(cycle(now.Add(fewerWait), "FAILURE", failed("build"), passed("build"))).To(BeEmpty())
			Expect(in.Prev.GreenReported).To(BeFalse())
		})

		It("reports the failure without names again when the rollup changes", func() {
			Expect(cycle(now, "FAILURE", passed("build"))).To(Equal([]differ.Fact{unidentified}))
			Expect(cycle(now.Add(time.Minute), "ERROR", passed("build"))).To(Equal([]differ.Fact{unidentified}))
			Expect(cycle(now.Add(2*time.Minute), "PENDING", passed("build"), running("e2e"))).To(BeEmpty())
			Expect(cycle(now.Add(3*time.Minute), "FAILURE", passed("build"), passed("e2e"))).To(Equal([]differ.Fact{unidentified}))
		})

		It("reports the named set once it is known, then the unnamed failure if the names go again", func() {
			Expect(cycle(now, "FAILURE", passed("build"))).To(Equal([]differ.Fact{unidentified}))
			Expect(cycle(now.Add(time.Minute), "FAILURE", passed("build"), failed("lint"))).To(Equal([]differ.Fact{ciFailing(0, "lint")}))
			Expect(cycle(now.Add(2*time.Minute), "FAILURE", passed("build"), passed("lint"))).To(Equal([]differ.Fact{unidentified}))
		})

		It("still reports the pass after the grace period when the rollup succeeds", func() {
			Expect(cycle(now, "SUCCESS", passed("build"))).To(BeEmpty())
			Expect(cycle(now.Add(grace-time.Second), "SUCCESS", passed("build"))).To(BeEmpty())
			Expect(cycle(now.Add(grace), "SUCCESS", passed("build"))).To(Equal([]differ.Fact{ciPassed()}))
		})

		It("starts the grace period when the rollup stops failing", func() {
			Expect(cycle(now, "FAILURE", passed("build"))).To(Equal([]differ.Fact{unidentified}))
			Expect(cycle(now.Add(time.Minute), "SUCCESS", passed("build"))).To(BeEmpty())
			Expect(cycle(now.Add(time.Minute+grace), "SUCCESS", passed("build"))).To(Equal([]differ.Fact{ciPassed()}))
		})

		It("reports no fewer-checks pass for a head with no checks while the rollup fails", func() {
			in.Prev.PrevHeadChecks = []string{"unit"}
			in.Prev.SettledSince = now.Add(-time.Hour)

			Expect(cycle(now, "ERROR")).To(Equal([]differ.Fact{unidentified}))
			Expect(cycle(now.Add(fewerWait), "ERROR")).To(BeEmpty())
		})
	})

	Describe("with a set that is not every check of the head", func() {
		It("never reports green", func() {
			in := input(func(in *differ.Input) {
				in.Prev.GreenSince = now.Add(-time.Hour)
				in.Prev.SettledSince = now.Add(-time.Hour)
				in.ChecksIncomplete = true
				in.Checks = []forge.Check{passed("unit")}
			})

			got, next := diff(in)

			Expect(got).To(BeEmpty())
			Expect(next.GreenSince).To(BeZero())
			Expect(next.GreenReported).To(BeFalse())
		})

		It("says so in a failure report", func() {
			in := input(func(in *differ.Input) {
				in.ChecksIncomplete = true
				in.Checks = []forge.Check{failed("unit")}
			})

			got, _ := diff(in)

			want := ciFailing(0, "unit")
			want.Value = differ.ValueIncomplete
			Expect(got).To(Equal([]differ.Fact{want}))
		})
	})

	It("reports a pass again after green, a failure and a re-run on one head", func() {
		in := input(nil)
		cycle := func(at time.Time, checks ...forge.Check) []differ.Fact {
			in.Now = at
			in.Checks = checks
			facts, next := diff(in)
			in.Prev = next
			return facts
		}

		Expect(cycle(now, passed("unit"), awaitApproval("deploy"))).To(BeEmpty())
		Expect(cycle(now.Add(grace), passed("unit"), awaitApproval("deploy"))).To(Equal([]differ.Fact{
			{Kind: differ.CIPassed, Thread: ref, HeadOID: "head1", Count: 1},
		}))
		Expect(cycle(now.Add(2*grace), passed("unit"), failed("deploy"))).To(Equal([]differ.Fact{ciFailing(0, "deploy")}))
		Expect(cycle(now.Add(3*grace), passed("unit"), passed("deploy"))).To(BeEmpty(), "green seen again, grace not yet over")
		Expect(cycle(now.Add(4*grace), passed("unit"), passed("deploy"))).To(Equal([]differ.Fact{ciPassed()}))
	})

	It("reports green missing a previous check only after the longer wait, then once", func() {
		in := input(func(in *differ.Input) {
			in.Prev.HeadOID = "head0"
			in.Prev.HeadChecks = []string{"e2e", "unit"}
			in.Checks = []forge.Check{passed("unit")}
		})
		cycle := func(at time.Time) []differ.Fact {
			in.Now = at
			facts, next := diff(in)
			in.Prev = next
			return facts
		}

		Expect(cycle(now)).To(HaveExactElements(HaveField("Kind", differ.HeadChanged)))
		Expect(in.Prev.PrevHeadChecks).To(Equal([]string{"e2e", "unit"}))
		Expect(cycle(now.Add(grace))).To(BeEmpty(), "past grace, e2e not yet seen")
		Expect(cycle(now.Add(fewerWait))).To(Equal([]differ.Fact{{
			Kind: differ.CIPassed, Thread: ref, HeadOID: "head1",
			Value: differ.ValueFewerChecks, Names: []string{"e2e"},
		}}))
		Expect(cycle(now.Add(2*fewerWait))).To(BeEmpty(), "green is reported once per head")
	})

	It("restarts the grace period when green is broken", func() {
		in := input(func(in *differ.Input) { in.Checks = []forge.Check{passed("unit")} })
		cycle := func(at time.Time, checks ...forge.Check) []differ.Fact {
			in.Now = at
			in.Checks = checks
			facts, next := diff(in)
			in.Prev = next
			return facts
		}

		Expect(cycle(now, passed("unit"))).To(BeEmpty())
		Expect(cycle(now.Add(time.Minute), passed("unit"), running("e2e"))).To(BeEmpty())
		Expect(in.Prev.GreenSince).To(BeZero())
		Expect(cycle(now.Add(2*time.Minute), passed("unit"), passed("e2e"))).To(BeEmpty())
		Expect(cycle(now.Add(2*time.Minute+grace), passed("unit"), passed("e2e"))).To(Equal([]differ.Fact{ciPassed()}))
	})

	It("keeps the CI state when no CI read happened", func() {
		in := input(func(in *differ.Input) {
			in.Prev.FailingChecks = []string{"unit"}
			in.Prev.HeadChecks = []string{"lint", "unit"}
			in.Prev.GreenSince = now.Add(-time.Minute)
		})

		got, next := diff(in)

		Expect(got).To(BeEmpty())
		Expect(next.FailingChecks).To(Equal([]string{"unit"}))
		Expect(next.HeadChecks).To(Equal([]string{"lint", "unit"}))
		Expect(next.GreenSince).To(Equal(now.Add(-time.Minute)))
	})

	It("takes the previous head's checks from the head before it when that head was never read", func() {
		in := input(func(in *differ.Input) {
			in.Prev.HeadOID = "head0"
			in.Prev.PrevHeadChecks = []string{"e2e", "unit"}
		})

		_, next := diff(in)

		Expect(next.PrevHeadChecks).To(Equal([]string{"e2e", "unit"}))
		Expect(next.HeadChecks).To(BeEmpty())
	})

	It("reports fewer checks after the longer wait when a new head has no checks at all", func() {
		in := input(func(in *differ.Input) {
			in.Prev.HeadOID = "head0"
			in.Prev.HeadChecks = []string{"unit"}
			in.Checks = []forge.Check{}
		})
		cycle := func(at time.Time) []differ.Fact {
			in.Now = at
			facts, next := diff(in)
			in.Prev = next
			return facts
		}

		Expect(cycle(now)).To(HaveExactElements(HaveField("Kind", differ.HeadChanged)))
		Expect(cycle(now.Add(fewerWait - time.Second))).To(BeEmpty())
		Expect(cycle(now.Add(fewerWait))).To(Equal([]differ.Fact{{
			Kind: differ.CIPassed, Thread: ref, HeadOID: "head1",
			Value: differ.ValueFewerChecks, Names: []string{"unit"},
		}}))
	})

	It("reports nothing for a head with no checks when the previous head had none", func() {
		in := input(func(in *differ.Input) {
			in.Prev.GreenSince = now.Add(-time.Hour)
			in.Checks = []forge.Check{}
		})

		got, _ := diff(in)

		Expect(got).To(BeEmpty())
	})

	It("does not share the failing set between the fact and the recorded state", func() {
		in := input(func(in *differ.Input) { in.Checks = []forge.Check{failed("unit")} })

		got, next := diff(in)
		Expect(got).To(HaveExactElements(HaveField("Kind", differ.CIFailing)))
		got[0].Names[0] = "changed"

		Expect(next.FailingChecks).To(Equal([]string{"unit"}))
	})

	It("starts the grace period at the first green read, not the first settled one", func() {
		in := input(nil)
		cycle := func(at time.Time, checks ...forge.Check) []differ.Fact {
			in.Now = at
			in.Checks = append([]forge.Check{}, checks...) // a CI read, even when empty
			facts, next := diff(in)
			in.Prev = next
			return facts
		}

		Expect(cycle(now)).To(BeEmpty(), "no checks yet")
		Expect(in.Prev.SettledSince).To(Equal(now))
		Expect(in.Prev.GreenSince).To(BeZero())
		Expect(cycle(now.Add(grace), passed("unit"))).To(BeEmpty(), "green first seen")
		Expect(cycle(now.Add(2*grace-time.Second), passed("unit"))).To(BeEmpty())
		Expect(cycle(now.Add(2*grace), passed("unit"))).To(Equal([]differ.Fact{ciPassed()}))
	})
})

var _ = Describe("Running", func() {
	DescribeTable("tells a check that has started and not finished",
		func(c forge.Check, want bool) {
			Expect(github.Declaration().CI.Running(c)).To(Equal(want), "check %+v", c)
		},
		Entry("in progress", forge.Check{Status: "IN_PROGRESS"}, true),
		Entry("queued", forge.Check{Status: "QUEUED"}, false),
		Entry("requested", forge.Check{Status: "REQUESTED"}, false),
		Entry("pending", forge.Check{Status: "PENDING"}, false),
		Entry("waiting for approval", forge.Check{Status: "WAITING"}, false),
		Entry("completed", forge.Check{Status: "COMPLETED", Conclusion: "SUCCESS"}, false),
		Entry("in progress with a conclusion already", forge.Check{Status: "IN_PROGRESS", Conclusion: "FAILURE"}, false),
	)
})

var _ = Describe("Diff on CI results under a neutral rollup", func() {
	var in differ.Input
	cycle := func(at time.Time, rollup string, checks ...forge.Check) []differ.Fact {
		in.Now = at
		in.Cur.Rollup = rollup
		in.Checks = append([]forge.Check{}, checks...)
		facts, next := diff(in)
		in.Prev = next
		return facts
	}
	arrived := func(name string) forge.Check { return check(name, "DOCKED", "ARRIVED") }
	sunk := func(name string) forge.Check { return check(name, "DOCKED", "SUNK") }
	toyPassed := func(awaiting int) differ.Fact {
		return differ.Fact{Kind: differ.CIPassed, Thread: toyRef, HeadOID: "head1", Count: awaiting}
	}
	toyFailing := func(names ...string) differ.Fact {
		return differ.Fact{Kind: differ.CIFailing, Thread: toyRef, Names: names, HeadOID: "head1"}
	}

	// The toy, amended with BECALMED, a rollup under which its proposal is
	// neither green nor failing.
	BeforeEach(func() {
		in = toyInput(func(in *differ.Input) {
			amendToy(in, func(d *forge.Declaration) {
				d.CI.Rollups = append(d.CI.Rollups, "BECALMED")
				d.CI.NeutralRollups = []string{"BECALMED"}
			})
		})
	})

	It("reports no pass however long every check passes, and judges afresh once the rollup leaves it", func() {
		Expect(cycle(now, "BECALMED", arrived("crew"))).To(BeEmpty())
		Expect(cycle(now.Add(grace), "BECALMED", arrived("crew"))).To(BeEmpty())
		Expect(cycle(now.Add(fewerWait), "BECALMED", arrived("crew"))).To(BeEmpty())
		Expect(in.Prev.HeadChecks).To(BeNil(), "HeadChecks")
		Expect(in.Prev.GreenSince).To(BeZero(), "GreenSince")
		Expect(in.Prev.SettledSince).To(BeZero(), "SettledSince")

		calm := now.Add(fewerWait + time.Minute)
		Expect(cycle(calm, "CALM", arrived("crew"))).To(BeEmpty(), "green first seen")
		Expect(cycle(calm.Add(grace), "CALM", arrived("crew"))).To(Equal([]differ.Fact{toyPassed(0)}))
	})

	It("reports no failure under it, and the same failure once the rollup fails", func() {
		Expect(cycle(now, "BECALMED", sunk("hull"), arrived("crew"))).To(BeEmpty())
		Expect(in.Prev.FailingChecks).To(BeEmpty())
		Expect(cycle(now.Add(time.Minute), "STORM", sunk("hull"), arrived("crew"))).To(Equal([]differ.Fact{toyFailing("hull")}))
	})

	It("keeps the level last judged when a failed run is followed by a canceled one", func() {
		Expect(cycle(now, "STORM", sunk("hull"))).To(Equal([]differ.Fact{toyFailing("hull")}))
		judged := in.Prev.Clone()

		Expect(cycle(now.Add(time.Minute), "BECALMED", check("hull", "SAILING", ""))).To(BeEmpty())

		Expect(in.Prev).To(Equal(judged))
		Expect(differ.Level(toyRef, in.Prev)).To(SatisfyAll(
			HaveField("CI", differ.CIStateFailing),
			HaveField("Names", []string{"hull"}),
		))
	})

	It("still resets the record on a new head", func() {
		Expect(cycle(now, "STORM", sunk("hull"))).To(Equal([]differ.Fact{toyFailing("hull")}))
		in.Cur.HeadOID, in.ChecksHeadOID = "head2", "head2"

		Expect(cycle(now.Add(time.Minute), "BECALMED", sunk("hull"))).To(Equal([]differ.Fact{
			{Kind: differ.HeadChanged, Thread: toyRef, Value: differ.ValuePushed, HeadOID: "head2"},
		}))
		Expect(in.Prev.FailingChecks).To(BeNil(), "FailingChecks")
		Expect(in.Prev.PrevHeadChecks).To(Equal([]string{"hull"}), "PrevHeadChecks")
		Expect(differ.Level(toyRef, in.Prev).CI).To(Equal(differ.CIStateUnknown))
	})

	DescribeTable("a baseline under it records no judgement and states CI pending",
		func(checks []forge.Check) {
			in.HavePrev = false
			in.Prev = differ.Delivered{}

			Expect(cycle(now, "BECALMED", checks...)).To(Equal([]differ.Fact{{
				Kind: differ.LevelStated, Thread: toyRef, Value: "active", HeadOID: "head1", CI: differ.CIStatePending,
			}}))
			Expect(in.Prev.HeadChecks).To(BeNil(), "HeadChecks")
			Expect(in.Prev.FailingChecks).To(BeNil(), "FailingChecks")
			Expect(in.Prev.FailingRollup).To(BeEmpty(), "FailingRollup")
			Expect(in.Prev.GreenSince).To(BeZero(), "GreenSince")
			Expect(in.Prev.SettledSince).To(BeZero(), "SettledSince")
			Expect(in.Prev.GreenReported).To(BeFalse(), "GreenReported")
		},
		Entry("with every check passing", []forge.Check{arrived("crew")}),
		Entry("with a failing check", []forge.Check{sunk("hull"), arrived("crew")}),
	)

	Describe("with GitLab's CI shape", func() {
		BeforeEach(func() {
			amendToy(&in, func(d *forge.Declaration) {
				statuses := []string{
					"CREATED", "WAITING_FOR_RESOURCE", "PREPARING", "WAITING_FOR_CALLBACK", "PENDING", "RUNNING",
					"FAILED", "SUCCESS", "CANCELED", "CANCELING", "SKIPPED", "MANUAL", "SCHEDULED",
				}
				d.CI = &forge.CI{
					Statuses:       statuses,
					Rollups:        append([]string{""}, statuses...),
					Conclusions:    []string{"SUCCESS", "FAILED", "ALLOWED_FAILURE", "CANCELED", "SKIPPED", "OPTIONAL"},
					Passing:        []string{"SUCCESS", "ALLOWED_FAILURE", "SKIPPED", "OPTIONAL"},
					Failing:        []string{"FAILED"},
					FailingRollups: []string{"FAILED"},
					NeutralRollups: []string{"CANCELED", "SKIPPED"},
					RunningStatuses: []string{
						"CREATED", "WAITING_FOR_RESOURCE", "PREPARING", "WAITING_FOR_CALLBACK",
						"PENDING", "RUNNING", "SCHEDULED", "CANCELING",
					},
					AwaitingStatuses: []string{"MANUAL"},
					Awaiting:         forge.Nouns{One: "manual job waiting to be started", Many: "manual jobs waiting to be started"},
				}
			})
		})

		It("passes beside an optional manual job, counting nothing awaiting", func() {
			checks := []forge.Check{check("build", "SUCCESS", "SUCCESS"), check("deploy", "SKIPPED", "OPTIONAL")}

			Expect(cycle(now, "SUCCESS", checks...)).To(BeEmpty())
			Expect(cycle(now.Add(grace), "SUCCESS", checks...)).To(Equal([]differ.Fact{toyPassed(0)}))
		})

		It("passes under a pipeline waiting on a blocking manual job, counting it awaiting", func() {
			checks := []forge.Check{check("build", "SUCCESS", "SUCCESS"), check("deploy", "MANUAL", "")}

			Expect(cycle(now, "MANUAL", checks...)).To(BeEmpty())
			Expect(cycle(now.Add(grace), "MANUAL", checks...)).To(Equal([]differ.Fact{toyPassed(1)}))
		})
	})
})
