package gitlab_test

import (
	"fmt"
	"net/http"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

func member(login string, level int) map[string]any {
	return map[string]any{
		"accessLevel": map[string]any{"integerValue": level},
		"user":        map[string]any{"username": login},
	}
}

func user(bot bool) map[string]any { return map[string]any{"bot": bot} }

var _ = Describe("Member", func() {
	var w *world

	BeforeEach(func() {
		w = newWorld()
		w.members["grp/sub/app"] = nil
	})

	DescribeTable("maps a member's access level to its standing",
		func(ctx SpecContext, level int, standing string) {
			w.members["grp/sub/app"] = []map[string]any{member("alice", level)}
			w.users["alice"] = user(false)

			m, err := w.client().Member(ctx, "grp/sub/app", "alice")

			Expect(err).NotTo(HaveOccurred())
			Expect(m).To(Equal(forge.Membership{Standing: standing}))
		},
		Entry(nil, 50, "OWNER"), Entry(nil, 40, "MAINTAINER"), Entry(nil, 30, "DEVELOPER"),
		Entry(nil, 20, "REPORTER"), Entry(nil, 15, "PLANNER"), Entry(nil, 10, "GUEST"),
		Entry("minimal access", 5, "NONE"), Entry("no access", 0, "NONE"), Entry("a level not known", 60, "NONE"),
	)

	It("reads the recorded answers: a direct, an inherited and a shared member, a bot and a non-member", func(ctx SpecContext) {
		var members []map[string]any
		for _, login := range []string{"alice", "olivia", "sharon", "project_1_bot_ed33d1981bda7030dba1dfa16ae68026"} {
			members = append(members, nodesAt("09-members.json", "search", login, "body", "data", "project", "projectMembers", "nodes")...)
		}
		w.members["grp/sub/app"] = members
		for _, login := range []string{"alice", "adam", "project_1_bot_ed33d1981bda7030dba1dfa16ae68026"} {
			w.users[login] = as[map[string]any](recordedAt("09-members.json", "user_by_username", login, "body", "data", "user"))
		}
		w.users["olivia"], w.users["sharon"], w.users["dave"] = user(false), user(false), user(false)
		c := w.client()

		for login, want := range map[string]forge.Membership{
			"alice":  {Standing: "DEVELOPER"},
			"olivia": {Standing: "OWNER"},
			"sharon": {Standing: "DEVELOPER"},
			"adam":   {Standing: "NONE"},
			"dave":   {Standing: "NONE"},
			"project_1_bot_ed33d1981bda7030dba1dfa16ae68026": {Standing: "MAINTAINER", Bot: true},
		} {
			m, err := c.Member(ctx, "grp/sub/app", login)
			Expect(err).NotTo(HaveOccurred(), login)
			Expect(m).To(Equal(want), login)
		}
	})

	It("asks every relation, with the path and login only in variables", func(ctx SpecContext) {
		w.users["alice"] = user(false)

		_, err := w.client().Member(ctx, "grp/sub/app", "alice")

		Expect(err).NotTo(HaveOccurred())
		q := w.seen()[0]
		Expect(q.Document).To(ContainSubstring("relations: [DIRECT, INHERITED, DESCENDANTS, INVITED_GROUPS, SHARED_INTO_ANCESTORS]"))
		Expect(q.Document).NotTo(ContainSubstring("alice"))
		Expect(q.Variables).To(Equal(map[string]any{"path": "grp/sub/app", "login": "alice"}))
	})

	It("matches the login without regard to case, never a name it is part of", func(ctx SpecContext) {
		w.members["grp/sub/app"] = []map[string]any{member("alice", 50), member("Ali", 30)}
		w.users["ali"], w.users["alic"] = user(false), user(false)
		c := w.client()

		m, err := c.Member(ctx, "grp/sub/app", "ALI")
		Expect(err).NotTo(HaveOccurred())
		Expect(m.Standing).To(Equal("DEVELOPER"))

		m, err = c.Member(ctx, "grp/sub/app", "alic")
		Expect(err).NotTo(HaveOccurred())
		Expect(m.Standing).To(Equal("NONE"))
	})

	It("finds a member on a later page", func(ctx SpecContext) {
		var members []map[string]any
		for i := range 150 {
			members = append(members, member(fmt.Sprintf("bob%d", i), 50))
		}
		members[120] = member("bob", 40)
		w.members["grp/sub/app"] = members
		w.users["bob"] = user(false)

		m, err := w.client().Member(ctx, "grp/sub/app", "bob")

		Expect(err).NotTo(HaveOccurred())
		Expect(m.Standing).To(Equal("MAINTAINER"))
		Expect(w.kinds()).To(Equal([]string{"member", "member-page"}))
		Expect(w.seen()[1].Variables["after"]).To(Equal("c100"))
	})

	It("fails a search that needs a fourth page", func(ctx SpecContext) {
		var members []map[string]any
		for i := range 301 {
			members = append(members, member(fmt.Sprintf("xbob%d", i), 50))
		}
		w.members["grp/sub/app"] = members
		w.users["bob"] = user(false)

		_, err := w.client().Member(ctx, "grp/sub/app", "bob")

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("bob"))
		Expect(w.kinds()).To(Equal([]string{"member", "member-page", "member-page"}))
	})

	It("finds a user that no longer exists as forge.ErrNotFound", func(ctx SpecContext) {
		w.members["grp/sub/app"] = []map[string]any{member("gone", 30)}
		Expect(recordedAt("09-members.json", "user_by_username", "gone", "body", "data", "user")).To(BeNil())

		_, err := w.client().Member(ctx, "grp/sub/app", "gone")

		Expect(err).To(MatchError(forge.ErrNotFound))
	})

	It("finds a project it is not shown as forge.ErrNotFound", func(ctx SpecContext) {
		w.users["alice"] = user(false)

		_, err := w.client().Member(ctx, "grp/hidden", "alice")

		Expect(err).To(MatchError(forge.ErrNotFound))
	})

	It("fails a read that failed, naming no login", func(ctx SpecContext) {
		w.onRequest(func(call, int) *answer { return status(http.StatusInternalServerError) })

		_, err := w.client().Member(ctx, "grp/sub/app", "alice")

		Expect(err).To(MatchError(ContainSubstring("status 500")))
		Expect(err.Error()).NotTo(Or(ContainSubstring("alice"), ContainSubstring(injected)))
		Expect(strings.Count(err.Error(), "grp")).To(BeZero())
	})
})
