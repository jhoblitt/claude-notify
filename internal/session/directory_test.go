package session_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/session"
)

const secretToken = "tok-5f1c9e-secret"

func registration(id string, pid int, socket string) session.Registration {
	return session.Registration{
		ID:           id,
		Socket:       socket,
		Token:        secretToken,
		Cwd:          "/home/u/src/repo",
		Mode:         "default",
		PID:          pid,
		RegisteredAt: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
	}
}

var _ = Describe("Directory", func() {
	var dir *session.Directory

	BeforeEach(func() {
		dir = session.NewDirectory()
	})

	It("returns a registered session by id", func() {
		r := registration("s1", 4242, "/run/user/1000/cc-socks/4242.sock")
		Expect(dir.Register(r, session.SourceStartup)).To(BeEmpty())

		got, ok := dir.Get("s1")
		Expect(ok).To(BeTrue(), "session s1 should be registered")
		Expect(got).To(Equal(r))
	})

	It("reports an unknown id as absent", func() {
		got, ok := dir.Get("nobody")
		Expect(ok).To(BeFalse())
		Expect(got).To(Equal(session.Registration{}))
	})

	It("moves the id when clear arrives from a pid registered under another id", func() {
		dir.Register(registration("old", 4242, "/run/user/1000/cc-socks/4242.sock"), session.SourceStartup)
		dir.Register(registration("other", 5151, "/run/user/1000/cc-socks/5151.sock"), session.SourceStartup)

		moved := dir.Register(registration("new", 4242, "/run/user/1000/cc-socks/4242.sock"), session.SourceClear)

		Expect(moved).To(Equal("old"))
		_, oldKept := dir.Get("old")
		Expect(oldKept).To(BeFalse(), "the cleared id should be dropped")
		got, _ := dir.Get("new")
		Expect(got.ID).To(Equal("new"))
		other, _ := dir.Get("other")
		Expect(other.PID).To(Equal(5151), "an unrelated session must stay")
	})

	It("moves the most recent id when a reused pid left several", func() {
		stale := registration("stale", 4242, "/s/4242.sock")
		recent := registration("recent", 4242, "/s/4242.sock")
		recent.RegisteredAt = stale.RegisteredAt.Add(time.Hour)
		dir.Register(recent, session.SourceStartup)
		dir.Register(stale, session.SourceStartup)

		Expect(dir.Register(registration("new", 4242, "/s/4242.sock"), session.SourceClear)).To(Equal("recent"))
		_, staleKept := dir.Get("stale")
		Expect(staleKept).To(BeTrue())
	})

	It("moves nothing when clear arrives from an unknown pid", func() {
		dir.Register(registration("old", 4242, "/s/4242.sock"), session.SourceStartup)

		Expect(dir.Register(registration("new", 7777, "/s/7777.sock"), session.SourceClear)).To(BeEmpty())
		_, oldKept := dir.Get("old")
		Expect(oldKept).To(BeTrue())
	})

	It("moves nothing when clear repeats the id already registered for the pid", func() {
		dir.Register(registration("same", 4242, "/s/4242.sock"), session.SourceStartup)

		Expect(dir.Register(registration("same", 4242, "/s/4242.sock"), session.SourceClear)).To(BeEmpty())
	})

	It("moves nothing when clear arrives with no pid, even from another session with none", func() {
		dir.Register(registration("old", 0, ""), session.SourceStartup)

		Expect(dir.Register(registration("new", 0, ""), session.SourceClear)).To(BeEmpty())
		_, oldKept := dir.Get("old")
		Expect(oldKept).To(BeTrue(), "a session with no pid must not be taken for the clearing one")
	})

	It("moves nothing when a non-clear source reuses a pid", func() {
		dir.Register(registration("old", 4242, "/s/4242.sock"), session.SourceStartup)

		Expect(dir.Register(registration("new", 4242, "/s/4242.sock"), session.SourceStartup)).To(BeEmpty())
		_, oldKept := dir.Get("old")
		Expect(oldKept).To(BeTrue())
	})

	It("keeps the id and replaces the socket on resume", func() {
		dir.Register(registration("s1", 4242, "/s/4242.sock"), session.SourceStartup)

		moved := dir.Register(registration("s1", 6060, "/s/6060.sock"), session.SourceResume)

		Expect(moved).To(BeEmpty())
		got, _ := dir.Get("s1")
		Expect(got.Socket).To(Equal("/s/6060.sock"))
		Expect(got.PID).To(Equal(6060))
	})

	Describe("keeping the token out of every rendering", func() {
		var r session.Registration

		BeforeEach(func() {
			r = registration("s1", 4242, "/s/4242.sock")
			dir.Register(r, session.SourceStartup)
		})

		DescribeTable("a registration",
			func(render func(session.Registration) string) {
				out := render(r)
				Expect(out).NotTo(ContainSubstring(secretToken))
				Expect(out).To(ContainSubstring("s1"), "the rendering should still name the session")
			},
			Entry("%v", func(r session.Registration) string { return fmt.Sprintf("%v", r) }),
			Entry("%+v", func(r session.Registration) string { return fmt.Sprintf("%+v", r) }),
			Entry("%#v", func(r session.Registration) string { return fmt.Sprintf("%#v", r) }),
			Entry("a pointer", func(r session.Registration) string { return fmt.Sprint(&r) }),
			Entry("JSON", func(r session.Registration) string {
				b, err := json.Marshal(r)
				Expect(err).NotTo(HaveOccurred())
				return string(b)
			}),
			Entry("a slog attribute", func(r session.Registration) string {
				var buf bytes.Buffer
				slog.New(slog.NewJSONHandler(&buf, nil)).Info("registered", slog.Any("session", r))
				return buf.String()
			}),
		)

		DescribeTable("the directory",
			func(render func(*session.Directory) string) {
				Expect(render(dir)).NotTo(ContainSubstring(secretToken))
			},
			Entry("%v", func(d *session.Directory) string { return fmt.Sprintf("%v", d) }),
			Entry("%+v", func(d *session.Directory) string { return fmt.Sprintf("%+v", d) }),
			Entry("%#v", func(d *session.Directory) string { return fmt.Sprintf("%#v", d) }),
			Entry("a slog attribute", func(d *session.Directory) string {
				var buf bytes.Buffer
				slog.New(slog.NewJSONHandler(&buf, nil)).Info("sessions", slog.Any("directory", d))
				return buf.String()
			}),
		)
	})
})

var _ = Describe("PIDFromSocket", func() {
	It("reads the pid from the socket file name", func() {
		pid, err := session.PIDFromSocket("/run/user/1000/cc-socks/4242.sock")
		Expect(err).NotTo(HaveOccurred())
		Expect(pid).To(Equal(4242))
	})

	DescribeTable("refuses a name that is not <pid>.sock",
		func(path string) {
			_, err := session.PIDFromSocket(path)
			Expect(err).To(HaveOccurred(), "path %q", path)
		},
		Entry("another extension", "/run/user/1000/cc-socks/4242.txt"),
		Entry("a non-numeric stem", "/run/user/1000/cc-socks/abc.sock"),
		Entry("a zero pid", "/run/user/1000/cc-socks/0.sock"),
		Entry("a negative pid", "/run/user/1000/cc-socks/-5.sock"),
		Entry("a signed pid", "/run/user/1000/cc-socks/+5.sock"),
		Entry("an empty stem", "/run/user/1000/cc-socks/.sock"),
	)
})
