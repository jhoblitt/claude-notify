package daemon_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/differ"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/pace"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/policy"
	"github.com/jhoblitt/claude-notify/internal/registry"
)

// lookupToy makes the toy declare member lookups, answered "none" when one
// fails, and withdraw an "aye" by absence as a "nay".
func lookupToy(d *forge.Declaration) {
	d.Lookup = &forge.MemberLookup{None: "none"}
	d.Withdrawal = &forge.Withdrawal{Of: []string{"aye"}, As: "nay"}
}

// members returns r's Member calls, in order.
func members(r *toy.Reader) []string {
	return slices.DeleteFunc(r.Calls(), func(c string) bool { return !strings.HasPrefix(c, "Member:") })
}

var _ = Describe("member lookups", func() {
	var (
		h    *harness
		tr   *toy.Reader
		decl forge.Declaration
	)

	// usePolicy decides with github.com's rules and toyHost's, whose wake
	// list is wake, for the account toy-me there.
	usePolicy := func(wake ...string) {
		h.real = policy.New([]policy.Host{
			policy.HostFromConfig("github.com", "https://github.com", github.Declaration(), realPolicyConfig()),
			{Name: toyHost, Web: "https://toy.test", Decl: decl, WakeList: wake},
		}, policy.Budgets{}, nil)
		h.real.SetViewer(toyHost, "toy-me")
	}

	now := func() time.Time {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.now
	}

	// bindOn binds s1 as subscriber to toy proposal n on path on host, read
	// through r, the account's when own, with no items and its check arrived.
	bindOn := func(r *toy.Reader, host, path string, n int, own bool) {
		b := toySubscriber(s1, n)
		b.Thread.Host, b.Thread.Repo, b.Own = host, path, own
		h.mu.Lock()
		h.bindings = append(h.bindings, b)
		h.mu.Unlock()
		det := toyDetection(n)
		det.Ref.Host, det.Ref.Repo, det.ViewerIsAuthor = host, path, own
		r.Put(det, content())
		r.PutChecks(toyNode(n), forge.HeadChecks{
			HeadOID: head2, Checks: []forge.Check{{Name: "voyage", Status: "DOCKED", Conclusion: "ARRIVED"}},
		})
	}
	bind := func(n int, own bool) { bindOn(tr, toyHost, "octo/repo", n, own) }

	// changeOn moves the clock on a minute and puts toy proposal n on path on
	// host, read through r, the account's when own, updated now, as edit
	// edits it, with c.
	changeOn := func(r *toy.Reader, host, path string, n int, own bool, edit func(*forge.Detection), c forge.Content) {
		h.advance(time.Minute)
		det := toyDetection(n)
		det.Ref.Host, det.Ref.Repo, det.ViewerIsAuthor, det.UpdatedAt = host, path, own, now()
		if edit != nil {
			edit(&det)
		}
		r.Put(det, c)
	}
	change := func(n int, own bool, edit func(*forge.Detection), c forge.Content) {
		changeOn(tr, toyHost, "octo/repo", n, own, edit, c)
	}
	closed := func(d *forge.Detection) { d.State = "done" }

	vote := func(id, login, state string) forge.Item {
		return forge.Item{
			ID: id, Kind: forge.Review, Actor: forge.Actor{Login: login}, CreatedAt: now(), ReviewState: state,
		}
	}
	withEvents := func(c forge.Content, es ...forge.Event) forge.Content {
		c.Events = es
		return c
	}

	// last returns the decisions of the last offer to s1.
	last := func() []policy.Decision {
		GinkgoHelper()
		offers := h.offered(s1)
		Expect(offers).NotTo(BeEmpty())
		return offers[len(offers)-1]
	}
	// only returns the one decision of kind in decided.
	only := func(decided []policy.Decision, kind differ.FactKind) policy.Decision {
		GinkgoHelper()
		found := slices.DeleteFunc(slices.Clone(decided), func(d policy.Decision) bool { return d.Fact.Kind != kind })
		Expect(found).To(HaveLen(1), "decisions of kind %d", kind)
		return found[0]
	}
	reviewsOf := func(decided []policy.Decision) []forge.Actor {
		var out []forge.Actor
		for _, d := range decided {
			if d.Fact.Kind == differ.ReviewStateChanged {
				out = append(out, d.Fact.Actor)
			}
		}
		return out
	}

	BeforeEach(func() {
		h = newHarness()
		var host daemon.Host
		host, tr = toyAt(toyHost, lookupToy)
		decl = host.Provider.Declaration()
		h.extra = []daemon.Host{host}
		h.rebuild()
		usePolicy("captain")
	})

	It("decides a vote by alice, reported with no standing, as a captain after one lookup, answers from the cache "+
		"for ten minutes on the daemon's clock, and applies a changed answer only once it looks her up again",
		func(ctx SpecContext) {
			bind(1, true)
			tr.PutMember("octo/repo", "alice", forge.Membership{Standing: "captain"})
			h.cycle(ctx)
			Expect(members(tr)).To(BeEmpty(), "a baseline names no actor")

			change(1, true, nil, content(vote("v1", "alice", "aye")))
			h.cycle(ctx)
			Expect(members(tr)).To(Equal([]string{"Member:octo/repo@alice"}))
			ayed := only(last(), differ.ReviewStateChanged)
			Expect(ayed.Fact.Actor).To(Equal(forge.Actor{Login: "alice", Standing: "captain"}))
			Expect(ayed.Disposition).To(Equal(policy.Wake))

			tr.PutMember("octo/repo", "alice", forge.Membership{Standing: "deckhand"})
			h.advance(8 * time.Minute)
			change(1, true, nil, content(vote("v1", "alice", "aye"), vote("v2", "alice", "nay")))
			h.cycle(ctx)
			Expect(members(tr)).To(HaveLen(1), "9 minutes after the lookup")
			Expect(only(last(), differ.ReviewStateChanged).Fact.Actor.Standing).To(Equal("captain"))

			change(1, true, nil, content(vote("v1", "alice", "aye"), vote("v2", "alice", "nay"), vote("v3", "alice", "aye")))
			h.cycle(ctx)
			Expect(members(tr)).To(HaveLen(2), "10 minutes after the lookup")
			Expect(only(last(), differ.ReviewStateChanged).Fact.Actor.Standing).To(Equal("deckhand"))
		})

	DescribeTable("counts a lookup that was made and failed as none for that sweep, never cached, with bot-ness "+
		"unknown where the read said so, so a close by such an actor wakes through ANY only beside BOT",
		func(ctx SpecContext, err error, wake []string, want policy.Disposition) {
			usePolicy(wake...)
			bind(1, false)
			if err != nil {
				tr.FailMember(err)
			}
			h.cycle(ctx)

			change(1, false, closed, withEvents(content(),
				forge.Event{Kind: forge.Closed, Actor: forge.Actor{Login: "bob", BotUnknown: true}}))
			h.cycle(ctx)
			closing := only(last(), differ.StateChanged)
			Expect(closing.Fact.Actor).To(Equal(forge.Actor{Login: "bob", Standing: "none", BotUnknown: true}))
			Expect(closing.Disposition).To(Equal(want))
			Expect(members(tr)).To(Equal([]string{"Member:octo/repo@bob"}))

			change(1, false, closed, content(vote("v1", "bob", "aye")))
			h.cycle(ctx)
			Expect(members(tr)).To(HaveLen(2), "looked up again the next sweep")
			Expect(only(last(), differ.ReviewStateChanged).Fact.Actor.Standing).To(Equal("none"))
		},
		Entry("a failed read, with ANY", errors.New("member read failed"), []string{policy.AnyAccount}, policy.Hold),
		Entry("a failed read, with ANY and BOT", errors.New("member read failed"),
			[]string{policy.AnyAccount, policy.AnyBot}, policy.Wake),
		Entry("a user that no longer exists, with ANY", nil, []string{policy.AnyAccount}, policy.Hold),
		Entry("a user that no longer exists, with ANY and BOT", nil, []string{policy.AnyAccount, policy.AnyBot}, policy.Wake),
	)

	It("decides nothing of a thread in a sweep whose lookup panicked, never counting it no membership, and "+
		"decides it the next sweep", func(ctx SpecContext) {
		bind(1, true)
		tr.PutMember("octo/repo", "alice", forge.Membership{Standing: "captain"})
		h.cycle(ctx)
		baselines := len(h.offered(s1))
		tr.Gate(panicIn("Member"))

		change(1, true, nil, content(vote("v1", "alice", "aye")))
		h.cycle(ctx)
		Expect(h.offered(s1)).To(HaveLen(baselines), "nothing decided")
		Expect(members(tr)).To(HaveLen(1))

		tr.Gate(nil)
		h.cycle(ctx)
		Expect(members(tr)).To(HaveLen(2))
		Expect(only(last(), differ.ReviewStateChanged).Fact.Actor).To(Equal(forge.Actor{Login: "alice", Standing: "captain"}))
		Expect(h.logs.String()).NotTo(ContainSubstring("IGNORE"))
	})

	It("defers only the thread whose lookup panicked: the host's next thread is read and decided in the same "+
		"sweep, and the first the next sweep", func(ctx SpecContext) {
		bind(1, true)
		bind(2, true)
		tr.PutMember("octo/repo", "alice", forge.Membership{Standing: "captain"})
		tr.PutMember("octo/repo", "bob", forge.Membership{Standing: "captain"})
		h.cycle(ctx)
		panicked := false
		tr.Gate(func(_ context.Context, method, _ string) error {
			if method == "Member" && !panicked {
				panicked = true
				panic(panicText)
			}
			return nil
		})
		change(1, true, nil, content(vote("v1", "alice", "aye")))
		change(2, true, nil, content(vote("v2", "bob", "aye")))

		h.cycle(ctx)
		Expect(members(tr)).To(Equal([]string{"Member:octo/repo@alice", "Member:octo/repo@bob"}))
		Expect(toldOn(h, s1, toyRef(1))).NotTo(ContainElement(differ.ReviewStateChanged))
		Expect(toldOn(h, s1, toyRef(2))).To(ContainElement(differ.ReviewStateChanged), "decided in the same sweep")

		h.cycle(ctx)
		Expect(members(tr)).To(HaveLen(3))
		Expect(toldOn(h, s1, toyRef(1))).To(ContainElement(differ.ReviewStateChanged), "decided the next sweep")
		Expect(h.logs.String()).NotTo(ContainSubstring("IGNORE"))
	})

	It("keeps a bot the read marked a bot, and described as one, when its lookup fails", func(ctx SpecContext) {
		usePolicy(policy.AnyAccount)
		bind(1, true)
		tr.FailMember(errors.New("member read failed"))
		h.cycle(ctx)

		approval := vote("v1", "ci-robot", "aye")
		approval.Actor.IsBot = true
		change(1, true, nil, content(approval))
		h.cycle(ctx)

		decided := only(last(), differ.ReviewStateChanged)
		Expect(decided.Fact.Actor).To(Equal(forge.Actor{Login: "ci-robot", IsBot: true, Standing: "none"}))
		Expect(h.real.Class(decided.Fact.Actor, toyHost, "octo/repo")).To(Equal(policy.Bot))
		Expect(decided.Disposition).To(Equal(policy.Hold))
	})

	It("looks nobody up for a newly bound thread with labels and votes", func(ctx SpecContext) {
		bind(1, true)
		det := toyDetection(1)
		det.Labels = []string{"storm"}
		tr.Put(det, withEvents(content(vote("v1", "alice", "aye")),
			forge.Event{Kind: forge.Labeled, Name: "storm", Actor: forge.Actor{Login: "bob"}}))

		h.cycle(ctx)

		Expect(h.stored(s1, toyRef(1))).To(BeTrue())
		Expect(members(tr)).To(BeEmpty())
	})

	DescribeTable("decides a close by a member the lookup answers is a captain and a bot as a bot, waking only with "+
		"BOT in the host's wake list",
		func(ctx SpecContext, wake []string, want policy.Disposition) {
			usePolicy(wake...)
			bind(1, false)
			tr.PutMember("octo/repo", "deploy", forge.Membership{Standing: "captain", Bot: true})
			h.cycle(ctx)

			change(1, false, closed, withEvents(content(),
				forge.Event{Kind: forge.Closed, Actor: forge.Actor{Login: "deploy"}}))
			h.cycle(ctx)

			closing := only(last(), differ.StateChanged)
			Expect(closing.Fact.Actor).To(Equal(forge.Actor{Login: "deploy", Standing: "captain", IsBot: true}))
			Expect(closing.Disposition).To(Equal(want))
		},
		Entry("captain", []string{"captain"}, policy.Hold),
		Entry("captain and BOT", []string{"captain", policy.AnyBot}, policy.Wake),
	)

	It("looks up no past labeler or closer while the state and labels are as recorded, and only the latest "+
		"labeler of a label added since the record", func(ctx SpecContext) {
		bind(1, true)
		det := toyDetection(1)
		det.Labels = []string{"storm"}
		tr.Put(det, content())
		h.cycle(ctx)

		history := []forge.Event{
			{Kind: forge.Labeled, Name: "storm", Actor: forge.Actor{Login: "l1"}},
			{Kind: forge.Closed, Actor: forge.Actor{Login: "c1"}},
			{Kind: forge.Unlabeled, Name: "calm", Actor: forge.Actor{Login: "l2"}},
			{Kind: forge.Labeled, Name: "storm", Actor: forge.Actor{Login: "l3"}},
			{Kind: forge.ConvertedToDraft, Actor: forge.Actor{Login: "d1"}},
		}
		labels := func(names ...string) func(*forge.Detection) {
			return func(d *forge.Detection) { d.Labels = names }
		}
		change(1, true, labels("storm"), withEvents(content(), history...))
		h.cycle(ctx)
		Expect(members(tr)).To(BeEmpty())

		change(1, true, labels("storm", "squall"), withEvents(content(), append(slices.Clone(history),
			forge.Event{Kind: forge.Labeled, Name: "squall", Actor: forge.Actor{Login: "l4"}},
			forge.Event{Kind: forge.Labeled, Name: "squall", Actor: forge.Actor{Login: "l5"}})...))
		h.cycle(ctx)
		Expect(members(tr)).To(Equal([]string{"Member:octo/repo@l5"}))
	})

	It("looks a voter up under the path the detection reports for a renamed project", func(ctx SpecContext) {
		bind(1, true)
		tr.PutMember("octo/renamed", "alice", forge.Membership{Standing: "captain"})
		h.cycle(ctx)

		change(1, true, func(d *forge.Detection) { d.Ref.Repo = "octo/renamed" }, content(vote("v1", "alice", "aye")))
		h.cycle(ctx)

		Expect(members(tr)).To(Equal([]string{"Member:octo/renamed@alice"}))
		Expect(only(last(), differ.ReviewStateChanged).Fact.Actor.Standing).To(Equal("captain"))
	})

	It("never looks up, or overwrites, an author whose item carried a standing", func(ctx SpecContext) {
		bind(1, true)
		tr.PutMember("octo/repo", "alice", forge.Membership{Standing: "captain"})
		h.cycle(ctx)

		note := func(id, login string) forge.Item {
			return forge.Item{
				ID: id, Kind: forge.Comment, Actor: forge.Actor{Login: login, Standing: "deckhand"}, CreatedAt: now(),
			}
		}
		change(1, true, nil, content(note("n1", "bob"), note("n2", "alice"), vote("v1", "alice", "aye")))
		h.cycle(ctx)

		Expect(members(tr)).To(Equal([]string{"Member:octo/repo@alice"}))
		var noted []forge.Actor
		for _, d := range last() {
			if d.Fact.Kind == differ.ItemsAdded && d.Fact.ItemKind == forge.Comment {
				noted = append(noted, d.Fact.Actor)
			}
		}
		Expect(noted).To(ConsistOf(
			forge.Actor{Login: "bob", Standing: "deckhand"}, forge.Actor{Login: "alice", Standing: "deckhand"}))
		Expect(only(last(), differ.ReviewStateChanged).Fact.Actor.Standing).To(Equal("captain"))
	})

	It("makes at most MaxMemberLookups lookups a sweep, deferring the thread that needs more, which is neither "+
		"delivered nor counted skipped, and decides every vote the next sweep", func(ctx SpecContext) {
		bind(1, true)
		h.cycle(ctx)
		offers := len(h.offered(s1))
		var votes []forge.Item
		for i := 1; i <= 31; i++ {
			login := fmt.Sprintf("voter%02d", i)
			tr.PutMember("octo/repo", login, forge.Membership{Standing: "captain"})
			votes = append(votes, vote("v"+login, login, "aye"))
		}

		change(1, true, nil, content(votes...))
		h.cycle(ctx)
		Expect(members(tr)).To(HaveLen(30))
		Expect(h.offered(s1)).To(HaveLen(offers), "nothing delivered")
		Expect(statusOf(ctx, h.d).Hosts[1].Skipped).To(BeZero())
		Expect(h.logs.String()).To(ContainSubstring(`"msg":"member lookups not made; their threads are read again next sweep"`))
		Expect(h.logs.String()).NotTo(ContainSubstring("reads were skipped"))

		h.advance(time.Minute)
		h.cycle(ctx)
		Expect(members(tr)).To(HaveLen(31))
		Expect(members(tr)[30]).To(Equal("Member:octo/repo@voter31"))
		decided := reviewsOf(last())
		Expect(decided).To(HaveLen(31))
		Expect(decided).To(HaveEach(HaveField("Standing", "captain")))
	})

	It("on a host whose pace serves four content or member reads a sweep, decides each of five changed threads, four "+
		"of them needing a lookup, within three sweeps, reading no thread's content twice before every one once",
		func(ctx SpecContext) {
			for n := 1; n <= 5; n++ {
				bind(n, true)
			}
			h.cycle(ctx)
			var (
				mu     sync.Mutex
				served int
				read   []string // the node of each content read served, in order
			)
			tr.Gate(func(_ context.Context, method, node string) error {
				if method != "Content" && method != "Member" {
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				if served == 4 {
					return fmt.Errorf("%w: the next is at a later minute", pace.ErrNoSlot)
				}
				served++
				if method == "Content" {
					read = append(read, node)
				}
				return nil
			})
			for n := 1; n <= 5; n++ {
				voter := forge.Item{
					ID: "v1", Kind: forge.Review, Actor: forge.Actor{Login: "mate", Standing: "captain"}, CreatedAt: now(),
					ReviewState: "aye",
				}
				if n != 2 {
					login := fmt.Sprintf("voter%d", n)
					tr.PutMember("octo/repo", login, forge.Membership{Standing: "captain"})
					voter = vote("v1", login, "aye")
				}
				change(n, true, nil, content(voter))
			}

			for range 3 {
				mu.Lock()
				served = 0
				mu.Unlock()
				h.advance(time.Minute)
				h.cycle(ctx)
			}

			for n := 1; n <= 5; n++ {
				Expect(toldOn(h, s1, toyRef(n))).To(ContainElement(differ.ReviewStateChanged), "proposal %d", n)
			}
			mu.Lock()
			defer mu.Unlock()
			first := map[string]bool{}
			for i, node := range read {
				Expect(first[node] && len(first) < 5).To(BeFalse(), "content read %d of %s, before every thread's first", i, node)
				first[node] = true
			}
		})

	It("delivers nothing in the sweep in which a maintainer's close found no pace slot for its lookup, and decides "+
		"it as the maintainer's the next sweep", func(ctx SpecContext) {
		bind(1, false)
		tr.PutMember("octo/repo", "bob", forge.Membership{Standing: "captain"})
		h.cycle(ctx)
		offers := len(h.offered(s1))
		tr.Gate(func(_ context.Context, method, _ string) error {
			if method != "Member" {
				return nil
			}
			return fmt.Errorf("%w: the next is at a later minute", pace.ErrNoSlot)
		})

		change(1, false, closed, withEvents(content(), forge.Event{Kind: forge.Closed, Actor: forge.Actor{Login: "bob"}}))
		h.cycle(ctx)
		Expect(h.offered(s1)).To(HaveLen(offers), "nothing delivered")
		Expect(statusOf(ctx, h.d).Hosts[1].Skipped).To(Equal(1))

		tr.Gate(nil)
		h.advance(time.Minute)
		h.cycle(ctx)
		closing := only(last(), differ.StateChanged)
		Expect(closing.Fact.Actor).To(Equal(forge.Actor{Login: "bob", Standing: "captain"}))
		Expect(closing.Disposition).To(Equal(policy.Wake))
	})

	// toyOnly makes a daemon whose one host is the toy.
	toyOnly := func() {
		GinkgoHelper()
		h.rebuildHosts(func(hs []daemon.Host) []daemon.Host { return hs[1:] })
	}
	// waitOut makes a read of method wait for the end of its context.
	waitOut := func(method string) func(context.Context, string, string) error {
		return func(gctx context.Context, m, _ string) error {
			if m != method {
				return nil
			}
			<-gctx.Done()
			return gctx.Err()
		}
	}

	DescribeTable("delivers nothing in the sweep in which a maintainer's close was looked up under a context that "+
		"ended, and decides it as the maintainer's the next sweep",
		func(ctx SpecContext, build func(), gate func(context.Context, string, string) error, made int) {
			build()
			bind(1, false)
			tr.PutMember("octo/repo", "bob", forge.Membership{Standing: "captain"})
			h.cycle(ctx)
			offers := len(h.offered(s1))
			interval, timeout := h.cfg.Interval, h.cfg.SweepTimeout
			// Long enough that the toy's other reads finish within its share
			// of the sweep, which the gate then waits out.
			h.cfg.Interval, h.cfg.SweepTimeout = 200*time.Millisecond, 400*time.Millisecond
			build()
			tr.Gate(gate)

			change(1, false, closed, withEvents(content(), forge.Event{Kind: forge.Closed, Actor: forge.Actor{Login: "bob"}}))
			h.cycle(ctx)
			Expect(members(tr)).To(HaveLen(made))
			Expect(h.offered(s1)).To(HaveLen(offers), "nothing delivered")
			hosts := statusOf(ctx, h.d).Hosts
			Expect(hosts[len(hosts)-1].Skipped).To(Equal(1))

			tr.Gate(nil)
			h.cfg.Interval, h.cfg.SweepTimeout = interval, timeout
			build()
			h.advance(time.Minute)
			h.cycle(ctx)
			closing := only(last(), differ.StateChanged)
			Expect(closing.Fact.Actor).To(Equal(forge.Actor{Login: "bob", Standing: "captain"}))
			Expect(closing.Disposition).To(Equal(policy.Wake))
		},
		Entry("two hosts, the lookup cut by the host's share", func() { h.rebuild() }, waitOut("Member"), 1),
		Entry("one host, the lookup cut by the sweep's deadline", toyOnly, waitOut("Member"), 1),
		Entry("one host, the sweep's deadline passed during the content read before the lookup", toyOnly,
			func(gctx context.Context, m, _ string) error {
				switch m {
				case "Content":
					<-gctx.Done()
				case "Member":
					return gctx.Err()
				}
				return nil
			}, 0),
	)

	It("leaves the provider's stored content unfilled, so a voter is looked up again once her answer expires",
		func(ctx SpecContext) {
			bind(1, true)
			tr.PutMember("octo/repo", "alice", forge.Membership{Standing: "captain"})
			h.cycle(ctx)
			change(1, true, nil, withEvents(content(vote("v1", "alice", "aye")),
				forge.Event{Kind: forge.Labeled, Name: "storm", Actor: forge.Actor{Login: "alice"}}))
			h.cycle(ctx)
			Expect(only(last(), differ.ReviewStateChanged).Fact.Actor.Standing).To(Equal("captain"))

			stored, err := tr.Content(ctx, toyDetection(1), 50)
			Expect(err).NotTo(HaveOccurred())
			Expect(stored.Items[0].Actor).To(Equal(forge.Actor{Login: "alice"}))
			Expect(stored.Events[0].Actor).To(Equal(forge.Actor{Login: "alice"}))

			tr.PutMember("octo/repo", "alice", forge.Membership{Standing: "deckhand"})
			h.advance(9 * time.Minute)
			stored.Items = slices.Clone(stored.Items)
			stored.Items[0].ReviewState = "nay"
			change(1, true, nil, stored)
			h.cycle(ctx)
			Expect(members(tr)).To(HaveLen(2))
			Expect(only(last(), differ.ReviewStateChanged).Fact.Actor.Standing).To(Equal("deckhand"))
		})

	It("never looks up the account's own vote", func(ctx SpecContext) {
		bind(1, true)
		h.cycle(ctx)

		change(1, true, nil, content(vote("v1", "Toy-Me", "aye")))
		h.cycle(ctx)

		Expect(members(tr)).To(BeEmpty())
		Expect(only(last(), differ.ReviewStateChanged).Disposition).To(Equal(policy.Hold))
	})

	It("looks alice up apart on two paths of one host and on two hosts", func(ctx SpecContext) {
		other, tr2 := toyAt("toy2.test", lookupToy)
		h.extra = append(h.extra, other)
		h.rebuild()
		bind(1, true)
		bindOn(tr, toyHost, "octo/other", 2, true)
		bindOn(tr2, other.Name, "octo/repo", 1, true)
		h.cycle(ctx)

		change(1, true, nil, content(vote("v1", "alice", "aye")))
		changeOn(tr, toyHost, "octo/other", 2, true, nil, content(vote("v1", "alice", "aye")))
		changeOn(tr2, other.Name, "octo/repo", 1, true, nil, content(vote("v1", "alice", "aye")))
		h.cycle(ctx)

		Expect(members(tr)).To(ConsistOf("Member:octo/repo@alice", "Member:octo/other@alice"))
		Expect(members(tr2)).To(Equal([]string{"Member:octo/repo@alice"}))
	})

	Describe("a withdrawal", func() {
		// withdraw records alice's aye, looking her up, then reads every vote
		// with hers gone ten minutes later, when her answer has expired.
		withdraw := func(ctx context.Context) policy.Decision {
			GinkgoHelper()
			bind(1, true)
			h.cycle(ctx)
			change(1, true, nil, content(vote("v1", "alice", "aye")))
			h.cycle(ctx)
			h.advance(9 * time.Minute)
			all := content()
			all.ReviewsComplete = true
			change(1, true, nil, all)
			h.cycle(ctx)
			Expect(members(tr)).To(HaveLen(2))
			return only(last(), differ.ReviewStateChanged)
		}

		It("carries the looked-up standing of the reviewer withdrawn", func(ctx SpecContext) {
			tr.PutMember("octo/repo", "alice", forge.Membership{Standing: "deckhand"})
			nay := withdraw(ctx)
			Expect(nay.Fact.Value).To(Equal("nay"))
			Expect(nay.Fact.Actor).To(Equal(forge.Actor{Login: "alice", Standing: "deckhand"}))
		})

		It("of a user that no longer exists is decided as none, with bot-ness unknown", func(ctx SpecContext) {
			nay := withdraw(ctx)
			Expect(nay.Fact.Value).To(Equal("nay"))
			Expect(nay.Fact.Actor).To(Equal(forge.Actor{Login: "alice", Standing: "none", BotUnknown: true}))
		})
	})

	It("lets a binding command complete while a lookup is held", func(ctx SpecContext) {
		bind(1, true)
		h.cycle(ctx)
		change(1, true, nil, content(vote("v1", "alice", "aye")))
		release := tr.BlockMember()
		DeferCleanup(release)
		h.forge.ResolveReturns(detection(2), nil)

		swept := make(chan error, 1)
		go func() { swept <- h.d.Cycle(ctx) }()
		Eventually(func() []string { return members(tr) }).Should(ContainElement("Member:octo/repo@alice"))

		Expect(h.d.Handle(ctx, threadReq(control.OpBind, s2, 2))).To(HaveField("OK", true))
		Expect(h.store.BindArgsForCall(0)).To(HaveField("Session", s2))
		release()
		Eventually(swept).Should(Receive(BeNil()))
	})

	It("never asks a host that declares no lookup", func(ctx SpecContext) {
		plain, pr := toyAt(toyHost)
		h.extra = []daemon.Host{plain}
		h.rebuild()
		h.bind(s1, 1, registry.Subscriber)
		bindOn(pr, toyHost, "octo/repo", 1, true)
		h.cycle(ctx)

		changeOn(pr, toyHost, "octo/repo", 1, true, nil, content(vote("v1", "alice", "aye")))
		h.cycle(ctx)

		Expect(members(pr)).To(BeEmpty())
		Expect(h.forge.MemberCallCount()).To(BeZero())
		Expect(toldOn(h, s1, toyRef(1))).To(ContainElement(differ.ReviewStateChanged))
	})
})

var _ = Describe("member lookup configuration", func() {
	It("looks an actor up again after ten minutes, and makes at most 30 lookups of a host a sweep, by default", func() {
		cfg := daemon.Defaults()
		Expect(cfg.MemberTTL).To(Equal(10 * time.Minute))
		Expect(cfg.MaxMemberLookups).To(Equal(30))
	})

	DescribeTable("is refused when not positive",
		func(edit func(*daemon.Config), want string) {
			cfg := daemon.Defaults()
			edit(&cfg)
			err := cfg.Validate()
			Expect(err).To(MatchError(daemon.ErrInvalidConfig))
			Expect(err).To(MatchError(ContainSubstring(want)))
		},
		Entry("the time an answer is used", func(c *daemon.Config) { c.MemberTTL = 0 }, "member ttl 0s is not positive"),
		Entry("the lookups a sweep makes", func(c *daemon.Config) { c.MaxMemberLookups = 0 },
			"member lookups per sweep 0 is not positive"),
	)
})
