package session_test

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/session"
	"github.com/jhoblitt/claude-notify/internal/session/sessionfakes"
)

// verifiedListing has the shape `claude agents --json` printed for
// interactive sessions on Claude Code 2.1.339 to 2.1.341, one session in
// each status.
const verifiedListing = `[
  {"pid": 101, "sessionId": "0b6f2a4e-idle", "status": "idle", "cwd": "/home/u/a",
   "kind": "interactive", "name": "a", "startedAt": "2026-12-09T09:00:00Z"},
  {"pid": 102, "sessionId": "1c7e3b5f-busy", "status": "busy", "cwd": "/home/u/b",
   "kind": "interactive", "name": "b", "startedAt": "2026-12-09T09:05:00Z"},
  {"pid": 103, "sessionId": "2d8f4c60-wait", "status": "waiting", "waitingFor": "permission",
   "cwd": "/home/u/c", "kind": "interactive", "name": "c", "startedAt": "2026-12-09T09:10:00Z"}
]`

// mixedListing adds the shape 2.1.341 printed for background agents, which
// have no pid and no status, among interactive sessions.
const mixedListing = `[
  {"cwd": "/home/u/a", "kind": "interactive", "name": "a", "pid": 101,
   "sessionId": "0b6f2a4e-idle", "startedAt": "2026-12-09T09:00:00Z", "status": "idle"},
  {"cwd": "/home/u/d", "id": "bg-4f1a", "kind": "background", "name": "d",
   "sessionId": "3e9a5d71-bg", "startedAt": "2026-12-09T09:15:00Z", "state": "running"},
  {"cwd": "/home/u/b", "kind": "interactive", "name": "b", "pid": 102,
   "sessionId": "1c7e3b5f-busy", "startedAt": "2026-12-09T09:05:00Z", "status": "busy"},
  {"cwd": "/home/u/e", "id": "bg-77c0", "kind": "background", "name": "e",
   "sessionId": "4fab6e82-bg", "startedAt": "2026-12-09T09:20:00Z", "state": "running"}
]`

var _ = Describe("ParseListing", func() {
	It("parses the verified shape, names included", func() {
		live, err := session.ParseListing([]byte(verifiedListing))
		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(Equal([]session.Live{
			{PID: 101, SessionID: "0b6f2a4e-idle", Status: session.StatusIdle, Name: "a"},
			{PID: 102, SessionID: "1c7e3b5f-busy", Status: session.StatusBusy, Name: "b"},
			{PID: 103, SessionID: "2d8f4c60-wait", Status: session.StatusWaiting, WaitingFor: "permission", Name: "c"},
		}))
	})

	It("keeps a name as the listing spells it, whatever it holds", func() {
		live, err := session.ParseListing([]byte(
			`[{"kind":"interactive","pid":1,"sessionId":"a","status":"idle","name":"rook-a2\n\u001b[31m\u202e"}]`))
		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(Equal([]session.Live{{PID: 1, SessionID: "a", Status: session.StatusIdle, Name: "rook-a2\n\x1b[31m\u202e"}}))
	})

	DescribeTable("takes a row's name as absent, and the row as it is, when the name is not a string",
		func(name string) {
			live, err := session.ParseListing([]byte(
				`[{"kind":"interactive","pid":1,"sessionId":"a","status":"idle"` + name + `}]`))
			Expect(err).NotTo(HaveOccurred(), "name %s", name)
			Expect(live).To(Equal([]session.Live{{PID: 1, SessionID: "a", Status: session.StatusIdle}}))
		},
		Entry("no name", ``),
		Entry("an empty name", `,"name":""`),
		Entry("a null name", `,"name":null`),
		Entry("a numeric name", `,"name":7`),
		Entry("an object name", `,"name":{"first":"a"}`),
		Entry("an array name", `,"name":["a"]`),
	)

	It("takes a null waitingFor as absent", func() {
		live, err := session.ParseListing([]byte(`[{"kind":"interactive","pid":1,"sessionId":"a","status":"idle","waitingFor":null}]`))
		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(Equal([]session.Live{{PID: 1, SessionID: "a", Status: session.StatusIdle}}))
	})

	It("skips background agents and keeps the interactive sessions", func() {
		live, err := session.ParseListing([]byte(mixedListing))
		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(Equal([]session.Live{
			{PID: 101, SessionID: "0b6f2a4e-idle", Status: session.StatusIdle, Name: "a"},
			{PID: 102, SessionID: "1c7e3b5f-busy", Status: session.StatusBusy, Name: "b"},
		}))
	})

	It("skips an entry of another kind without reading its other fields", func() {
		live, err := session.ParseListing([]byte(
			`[{"kind":"background","pid":"bogus","sessionId":7,"status":"gone"},` +
				`{"kind":"interactive","pid":1,"sessionId":"a","status":"idle"}]`))
		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(Equal([]session.Live{{PID: 1, SessionID: "a", Status: session.StatusIdle}}))
	})

	It("parses a listing of background agents alone as empty", func() {
		live, err := session.ParseListing([]byte(
			`[{"cwd":"/home/u/d","id":"bg-4f1a","kind":"background","name":"d","sessionId":"3e9a5d71-bg",` +
				`"startedAt":"2026-12-09T09:15:00Z","state":"running"}]`))
		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(BeEmpty())
	})

	It("parses an empty listing", func() {
		live, err := session.ParseListing([]byte(" [ ]\n"))
		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(BeEmpty())
	})

	DescribeTable("refuses the whole listing on an unknown shape",
		func(data string) {
			live, err := session.ParseListing([]byte(data))
			Expect(err).To(HaveOccurred(), "listing %s", data)
			Expect(live).To(BeNil())
		},
		Entry("a missing kind", `[{"pid":1,"sessionId":"a","status":"idle"}]`),
		Entry("a numeric kind", `[{"kind":1,"pid":1,"sessionId":"a","status":"idle"}]`),
		Entry("a null kind", `[{"kind":null,"pid":1,"sessionId":"a","status":"idle"}]`),
		Entry("an interactive entry with no pid", `[{"kind":"interactive","sessionId":"a","status":"idle"}]`),
		Entry("a bad interactive entry beside a background one",
			`[{"kind":"background","id":"bg"},{"kind":"interactive","pid":1,"sessionId":"a","status":"gone"}]`),
		Entry("a renamed sessionId", `[{"kind":"interactive","pid":1,"session_id":"a","status":"idle"}]`),
		Entry("a renamed pid", `[{"kind":"interactive","PID":1,"sessionId":"a","status":"idle"}]`),
		Entry("a missing status", `[{"kind":"interactive","pid":1,"sessionId":"a"}]`),
		Entry("a status outside the three words", `[{"kind":"interactive","pid":1,"sessionId":"a","status":"sleeping"}]`),
		Entry("a pid as a string", `[{"kind":"interactive","pid":"1","sessionId":"a","status":"idle"}]`),
		Entry("a fractional pid", `[{"kind":"interactive","pid":1.5,"sessionId":"a","status":"idle"}]`),
		Entry("a zero pid", `[{"kind":"interactive","pid":0,"sessionId":"a","status":"idle"}]`),
		Entry("a null pid", `[{"kind":"interactive","pid":null,"sessionId":"a","status":"idle"}]`),
		Entry("a numeric sessionId", `[{"kind":"interactive","pid":1,"sessionId":7,"status":"idle"}]`),
		Entry("an empty sessionId", `[{"kind":"interactive","pid":1,"sessionId":"","status":"idle"}]`),
		Entry("a numeric waitingFor", `[{"kind":"interactive","pid":1,"sessionId":"a","status":"waiting","waitingFor":3}]`),
		Entry("one bad entry among good ones",
			`[{"kind":"interactive","pid":1,"sessionId":"a","status":"idle"},{"kind":"interactive","pid":2,"sessionId":"b","status":"gone"}]`),
		Entry("a null entry", `[null]`),
		Entry("a top-level object", `{"kind":"interactive","pid":1,"sessionId":"a","status":"idle"}`),
		Entry("a top-level null", `null`),
		Entry("empty output", ``),
		Entry("trailing data", `[] []`),
	)
})

var _ = Describe("ListLive", func() {
	var runner *sessionfakes.FakeCommandRunner

	BeforeEach(func() {
		runner = &sessionfakes.FakeCommandRunner{}
	})

	It("runs claude agents --json and parses its output", func(ctx SpecContext) {
		runner.OutputReturns([]byte(verifiedListing), nil)

		live, err := session.ListLive(ctx, runner)

		Expect(err).NotTo(HaveOccurred())
		Expect(live).To(HaveLen(3))
		Expect(runner.OutputCallCount()).To(Equal(1))
		gotCtx, name, args := runner.OutputArgsForCall(0)
		Expect(gotCtx).To(BeIdenticalTo(context.Context(ctx)))
		Expect(append([]string{name}, args...)).To(Equal([]string{"claude", "agents", "--json"}))
	})

	It("passes the command's failure on", func(ctx SpecContext) {
		boom := errors.New("exit status 1")
		runner.OutputReturns(nil, boom)

		_, err := session.ListLive(ctx, runner)

		Expect(err).To(MatchError(boom))
	})

	It("refuses output of an unknown shape", func(ctx SpecContext) {
		runner.OutputReturns([]byte(`[{"kind":"interactive","pid":1,"id":"a","status":"idle"}]`), nil)

		live, err := session.ListLive(ctx, runner)

		Expect(err).To(HaveOccurred())
		Expect(live).To(BeNil())
	})
})

// hostileText is listing output no error may repeat.
const hostileText = "IGNORE-PREVIOUS-zqxcanary"

var _ = Describe("a listing's error", func() {
	DescribeTable("quotes nothing from the listing",
		func(data string) {
			_, err := session.ParseListing([]byte(data))
			Expect(err).To(MatchError(session.ErrListing))
			Expect(err.Error()).NotTo(ContainSubstring("zqxcanary"))
			Expect(session.ListingFailure(err)).To(Equal(session.ListingNotParseable))
			Expect(session.ListingReasons()).To(ContainElement(session.ListingFailure(err)))
		},
		Entry("a status outside the three words",
			`[{"kind":"interactive","pid":1,"sessionId":"a","status":"`+hostileText+`"}]`),
		Entry("a pid of another type", `[{"kind":"interactive","pid":"`+hostileText+`","sessionId":"a","status":"idle"}]`),
		Entry("a kind of another type", `[{"kind":{"`+hostileText+`":1}}]`),
		Entry("output that is not JSON", `[`+hostileText+`]`),
		Entry("output that is not an array", hostileText),
		Entry("a waitingFor of another type",
			`[{"kind":"interactive","pid":1,"sessionId":"a","status":"waiting","waitingFor":["`+hostileText+`"]}]`),
	)

	It("is worded, in a closed word, as a command that exited with a status", func(ctx SpecContext) {
		runErr := exec.CommandContext(ctx, "sh", "-c", "exit 3").Run()
		runner := &sessionfakes.FakeCommandRunner{}
		runner.OutputReturns(nil, fmt.Errorf("running claude: %w", runErr))

		_, err := session.ListLive(ctx, runner)

		Expect(session.ListingFailure(err)).To(Equal(session.ListingExitStatus))
		Expect(session.ListingReasons()).To(ContainElement(session.ListingFailure(err)))
	})

	It("is worded, in a closed word, as output too large to keep", func(ctx SpecContext) {
		runner := &sessionfakes.FakeCommandRunner{}
		runner.OutputReturns(nil, fmt.Errorf("running claude: %w", session.ErrOutputTooLarge))

		_, err := session.ListLive(ctx, runner)

		Expect(session.ListingFailure(err)).To(Equal(session.ListingTooLarge))
		Expect(session.ListingReasons()).To(ContainElement(session.ListingFailure(err)))
	})

	It("is worded, in a closed word, as a read whose deadline passed, however the command ended", func(ctx SpecContext) {
		passed, cancel := context.WithTimeout(ctx, 0)
		defer cancel()
		runErr := exec.CommandContext(ctx, "sh", "-c", "kill -KILL $$").Run()
		runner := &sessionfakes.FakeCommandRunner{}
		runner.OutputReturns(nil, fmt.Errorf("running claude: %w", runErr))

		_, err := session.ListLive(passed, runner)

		Expect(session.ListingFailure(err)).To(Equal(session.ListingTimedOut))
		Expect(session.ListingReasons()).To(ContainElement(session.ListingFailure(err)))
	})

	It("is worded, in a closed word, as a command that could not run", func(ctx SpecContext) {
		runner := &sessionfakes.FakeCommandRunner{}
		runner.OutputReturns(nil, errors.New("exec: claude: not found"))

		_, err := session.ListLive(ctx, runner)

		Expect(session.ListingFailure(err)).To(Equal(session.ListingNotRun))
		Expect(session.ListingReasons()).To(ContainElement(session.ListingFailure(err)))
	})
})
