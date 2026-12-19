package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/session"
	"github.com/jhoblitt/claude-notify/internal/session/sessionfakes"
)

// loadWarning is the one line a file that does not load is logged with.
const loadWarning = "session registrations file did not load; removed"

// fileLines are the JSON lines a logger wrote.
type fileLines struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *fileLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *fileLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

var _ = Describe("a directory kept in a file", func() {
	var (
		run  string
		path string
		logs *fileLines
	)

	BeforeEach(func() {
		run = filepath.Join(GinkgoT().TempDir(), "run")
		Expect(os.Mkdir(run, 0o700)).To(Succeed())
		path = filepath.Join(run, session.RegistrationsFile)
		logs = &fileLines{}
	})

	open := func() *session.Directory {
		return session.OpenDirectory(path, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	}

	// listen makes a socket named for pid in the run directory, as a
	// session's inbox socket is named, open until the spec ends.
	listen := func(pid int) string {
		GinkgoHelper()
		socket := filepath.Join(run, strconv.Itoa(pid)+".sock")
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "unix", socket)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(ln.Close)
		return socket
	}

	listed := func(id string, pid int) []session.Live {
		return []session.Live{{PID: pid, SessionID: id, Status: session.StatusIdle}}
	}

	inode := func() uint64 {
		GinkgoHelper()
		fi, err := os.Lstat(path)
		Expect(err).NotTo(HaveOccurred())
		st, ok := fi.Sys().(*syscall.Stat_t)
		Expect(ok).To(BeTrue())
		return st.Ino
	}

	It("starts with nothing restored and writes nothing when there is no file", func() {
		dir := open()

		Expect(dir.Unconfirmed()).To(BeZero())
		Expect(path).NotTo(BeAnExistingFile())
		Expect(logs.String()).To(BeEmpty())
	})

	It("writes a registration to a file of mode 0600 in its 0700 directory, the token in that file and nowhere else",
		func() {
			dir := open()
			r := registration("s1", 4242, listen(4242))

			dir.Register(r, session.SourceStartup)

			fi, err := os.Lstat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(fi.Mode()).To(Equal(fs.FileMode(0o600)), "a regular file of mode 0600")
			di, err := os.Lstat(run)
			Expect(err).NotTo(HaveOccurred())
			Expect(di.Mode().Perm()).To(Equal(fs.FileMode(0o700)))
			raw, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Contains(string(raw), secretToken)).To(BeTrue(), "the file holds the token")
			entries, err := os.ReadDir(run)
			Expect(err).NotTo(HaveOccurred())
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			Expect(names).To(ConsistOf(session.RegistrationsFile, "4242.sock"), "no temporary file is left")
			Expect(strings.Contains(logs.String(), secretToken)).To(BeFalse(), "the token is in it")
		})

	It("restores a registration that is not used until a listing confirms it", func() {
		r := registration("s1", 4242, listen(4242))
		open().Register(r, session.SourceStartup)

		dir := open()

		Expect(dir.Unconfirmed()).To(Equal(1))
		_, ok := dir.Get("s1")
		Expect(ok).To(BeFalse(), "an unconfirmed registration is not a registration")

		Expect(dir.Confirm(listed("s1", 4242))).To(Equal([]string{"s1"}))

		got, ok := dir.Get("s1")
		Expect(ok).To(BeTrue())
		expectSame(got, r)
		Expect(dir.Unconfirmed()).To(BeZero())
		Expect(strings.Contains(logs.String(), secretToken)).To(BeFalse(), "the token is in it")
	})

	It("keeps a confirmed registration in the file, so a second restart restores it again", func() {
		open().Register(registration("s1", 4242, listen(4242)), session.SourceStartup)
		dir := open()
		dir.Confirm(listed("s1", 4242))

		Expect(open().Unconfirmed()).To(Equal(1))
	})

	// plant writes a file holding s1 with pid 4242 and socket.
	plant := func(socket string) {
		GinkgoHelper()
		raw, err := json.Marshal(map[string]any{"version": 1, "sessions": []map[string]any{{
			"id": "s1", "socket": socket, "token": secretToken, "cwd": "/w", "mode": "default", "pid": 4242,
			"registered_at": time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
		}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(path, raw, 0o600)).To(Succeed())
	}

	DescribeTable("drops, from memory and from the file, a restored registration a listing does not confirm",
		func(live []session.Live, after func(socket string)) {
			socket := listen(4242)
			plant(socket)
			dir := open()
			Expect(dir.Unconfirmed()).To(Equal(1))
			after(socket)

			confirmed, dropped := dir.Confirm(live)

			Expect(confirmed).To(BeEmpty())
			Expect(dropped).To(Equal(1))
			_, ok := dir.Get("s1")
			Expect(ok).To(BeFalse())
			Expect(dir.Unconfirmed()).To(BeZero())
			Expect(strings.Contains(fileText(path), secretToken)).To(BeFalse(), "the file no longer holds it")
			Expect(strings.Contains(logs.String(), secretToken)).To(BeFalse(), "the token is in it")
		},
		Entry("the listing does not show the session", listed("other", 4242), func(string) {}),
		Entry("the listing shows the session with another pid", listed("s1", 5151), func(string) {}),
		Entry("its socket is gone by the time the listing is read", listed("s1", 4242), func(socket string) {
			Expect(os.Remove(socket)).To(Succeed())
		}),
	)

	DescribeTable("drops at start, with no listing, a restored registration whose socket is not there",
		func(socketOf func() string) {
			plant(socketOf())

			dir := open()

			Expect(dir.Unconfirmed()).To(BeZero())
			Expect(strings.Contains(fileText(path), secretToken)).To(BeFalse(), "the file no longer holds it")
			Expect(strings.Contains(logs.String(), secretToken)).To(BeFalse(), "the token is in it")
		},
		Entry("its socket is gone", func() string { return filepath.Join(run, "4242.sock") }),
		Entry("its socket's name gives another pid", func() string { return listen(5151) }),
		Entry("its socket path is not a socket", func() string {
			p := filepath.Join(run, "4242.sock")
			Expect(os.WriteFile(p, nil, 0o600)).To(Succeed())
			return p
		}),
		Entry("its socket path is a symlink to a socket", func() string {
			target := listen(5151)
			p := filepath.Join(run, "4242.sock")
			Expect(os.Symlink(target, p)).To(Succeed())
			return p
		}),
	)

	DescribeTable("leaves a restored registration whose pid or socket a hook gave another id since the listing "+
		"unregistered, whichever comes first, the hook or the confirmation",
		func(newPID int, hookFirst bool) {
			socket := listen(4242)
			open().Register(registration("old", 4242, socket), session.SourceStartup)
			dir := open()
			live := listed("old", 4242)
			hook := func() { dir.Register(registration("new", newPID, socket), session.SourceClear) }

			if hookFirst {
				hook()
				confirmed, dropped := dir.Confirm(live)
				Expect(confirmed).To(BeEmpty())
				Expect(dropped).To(Equal(1))
			} else {
				Expect(dir.Confirm(live)).To(Equal([]string{"old"}))
				hook()
			}

			_, ok := dir.Get("old")
			Expect(ok).To(BeFalse())
			_, ok = dir.Get("new")
			Expect(ok).To(BeTrue())
			Expect(dir.Unconfirmed()).To(BeZero())
		},
		Entry("a shared pid, the hook first", 4242, true),
		Entry("a shared pid, the confirmation first", 4242, false),
		Entry("a shared socket, the hook first", 5151, true),
	)

	It("keeps out of the file the sessions that ended, however many, and keeps a live one's", func() {
		dir := open()
		live := registration("live", 4242, listen(4242))
		dir.Register(live, session.SourceStartup)
		for i := range 64 {
			pid := 10000 + i
			socket := filepath.Join(run, strconv.Itoa(pid)+".sock")
			var lc net.ListenConfig
			ln, err := lc.Listen(context.Background(), "unix", socket)
			Expect(err).NotTo(HaveOccurred())
			dir.Register(registration(fmt.Sprintf("ended-%d", i), pid, socket), session.SourceStartup)
			Expect(ln.Close()).To(Succeed(), "the session ends and its socket goes")
		}
		dir.Register(registration("last", 5151, listen(5151)), session.SourceStartup)

		raw, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(len(raw)).To(BeNumerically("<", 2048), "the file holds the two sessions running, not all 66, over 10 KiB")
		restarted := open()
		Expect(restarted.Confirm(append(listed("live", 4242), listed("last", 5151)...))).
			To(ConsistOf("last", "live"))
		got, _ := restarted.Get("live")
		expectSame(got, live)
	})

	Describe("a listing read after a registration's last hook", func() {
		// gone is a socket path named for pid where no socket is any more.
		gone := func(pid int) string {
			GinkgoHelper()
			socket := filepath.Join(run, strconv.Itoa(pid)+".sock")
			var lc net.ListenConfig
			ln, err := lc.Listen(context.Background(), "unix", socket)
			Expect(err).NotTo(HaveOccurred())
			Expect(ln.Close()).To(Succeed())
			return socket
		}
		at := func(r session.Registration, t time.Time) session.Registration {
			r.RegisteredAt = t
			return r
		}

		It("forgets, in memory too, only a registration whose socket is gone that the listing does not show",
			func() {
				dir := open()
				dir.Register(at(registration("ended", 5151, gone(5151)), t0), session.SourceStartup)
				dir.Register(at(registration("running", 4242, listen(4242)), t0), session.SourceStartup)
				dir.Register(at(registration("listed", 6060, gone(6060)), t0), session.SourceStartup)
				dir.Register(at(registration("socketless", 0, ""), t0), session.SourceStartup)
				dir.Register(at(registration("since", 7070, gone(7070)), t0.Add(2*time.Second)), session.SourceStartup)
				before := fileText(path)

				dir.Listed(listed("listed", 6060), t0.Add(time.Second))

				_, ok := dir.Get("ended")
				Expect(ok).To(BeFalse(), "its socket is gone and the listing does not show it")
				for _, id := range []string{"running", "listed", "socketless", "since"} {
					_, ok := dir.Get(id)
					Expect(ok).To(BeTrue(), "%s is kept", id)
				}
				Expect(fileText(path)).To(Equal(before), "the file never held it")
			})

		It("is wanted while a write found a registration it could forget, and not once it has forgotten it",
			func() {
				dir := open()
				Expect(dir.Gone()).To(BeZero())

				dir.Register(at(registration("ended", 5151, gone(5151)), t0), session.SourceStartup)
				dir.Register(at(registration("socketless", 0, ""), t0), session.SourceStartup)
				dir.Register(at(registration("running", 4242, listen(4242)), t0), session.SourceStartup)
				Expect(dir.Gone()).To(Equal(1), "only the one whose socket is gone")

				dir.Listed(listed("running", 4242), t0.Add(time.Second))
				Expect(dir.Gone()).To(BeZero())
			})

		It("is passed on by the lister a directory reads through, once it is read", func(ctx SpecContext) {
			dir := open()
			dir.Register(at(registration("ended", 5151, gone(5151)), t0), session.SourceStartup)
			lister := &sessionfakes.FakeLister{}
			lister.LiveReturnsOnCall(0, nil, errors.New("no claude"))
			lister.LiveReturnsOnCall(1, listed("other", 4242), nil)
			through := dir.ListedThrough(lister, func() time.Time { return t0.Add(time.Second) })

			_, err := through.Live(ctx)
			Expect(err).To(HaveOccurred())
			_, ok := dir.Get("ended")
			Expect(ok).To(BeTrue(), "a listing that could not be read forgets nothing")

			Expect(through.Live(ctx)).To(Equal(listed("other", 4242)))
			_, ok = dir.Get("ended")
			Expect(ok).To(BeFalse())
		})
	})

	It("lets a hook's registration replace a restored one, whatever the file said", func() {
		open().Register(registration("s1", 4242, listen(4242)), session.SourceStartup)
		dir := open()
		resumed := registration("s1", 6060, listen(6060))

		dir.Register(resumed, session.SourceResume)

		Expect(dir.Unconfirmed()).To(BeZero())
		Expect(dir.Confirm(listed("s1", 4242))).To(BeEmpty())
		got, _ := dir.Get("s1")
		Expect(got.PID).To(Equal(6060))
		restarted := open()
		restarted.Confirm(listed("s1", 6060))
		got, _ = restarted.Get("s1")
		Expect(got.Socket).To(Equal(resumed.Socket), "the file holds the hook's registration")
	})

	It("moves nothing for a clear while the cleared session's registration is unconfirmed", func() {
		socket := listen(4242)
		open().Register(registration("old", 4242, socket), session.SourceStartup)
		dir := open()

		Expect(dir.Register(registration("new", 4242, socket), session.SourceClear)).To(BeEmpty())
	})

	It("follows a clear from a confirmed registration, and so does the file", func() {
		socket := listen(4242)
		open().Register(registration("old", 4242, socket), session.SourceStartup)
		dir := open()
		dir.Confirm(listed("old", 4242))

		Expect(dir.Register(registration("new", 4242, socket), session.SourceClear)).To(Equal("old"))

		restarted := open()
		Expect(restarted.Unconfirmed()).To(Equal(1))
		Expect(restarted.Confirm(listed("new", 4242))).To(Equal([]string{"new"}))
	})

	It("rewrites the file only when a registration changes", func() {
		dir := open()
		r := registration("s1", 4242, listen(4242))
		dir.Register(r, session.SourceStartup)
		first := inode()

		later := r
		later.RegisteredAt = r.RegisteredAt.Add(time.Minute)
		dir.Register(later, session.SourceStartup)
		Expect(inode()).To(Equal(first), "a hook that changes nothing but the time writes nothing")

		later.Mode = "plan"
		dir.Register(later, session.SourceStartup)
		Expect(inode()).NotTo(Equal(first), "a changed mode is written")
	})

	It("does not write a registration whose socket names no pid, which no listing could confirm", func() {
		dir := open()

		dir.Register(registration("s1", 0, ""), session.SourceStartup)

		Expect(path).NotTo(BeAnExistingFile())
		_, ok := dir.Get("s1")
		Expect(ok).To(BeTrue(), "it is still registered in memory")
	})

	It("replaces a symlink planted at its path without following it", func() {
		target := filepath.Join(GinkgoT().TempDir(), "elsewhere")
		Expect(os.WriteFile(target, []byte("untouched"), 0o600)).To(Succeed())
		dir := open()
		Expect(os.Symlink(target, path)).To(Succeed())

		dir.Register(registration("s1", 4242, listen(4242)), session.SourceStartup)

		fi, err := os.Lstat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(fi.Mode().IsRegular()).To(BeTrue())
		Expect(os.ReadFile(target)).To(Equal([]byte("untouched")))
	})

	It("writes nothing into a directory others may enter, and warns without the token", func() {
		dir := open()
		Expect(os.Chmod(run, 0o755)).To(Succeed()) //nolint:gosec // the spec loosens the directory on purpose

		dir.Register(registration("s1", 4242, listen(4242)), session.SourceStartup)

		Expect(path).NotTo(BeAnExistingFile())
		Expect(logs.String()).To(ContainSubstring(`"level":"WARN"`))
		Expect(strings.Contains(logs.String(), secretToken)).To(BeFalse(), "the token is in it")
	})

	DescribeTable("removes a file that does not load, with one warning that quotes nothing from it, and starts empty",
		func(plant func()) {
			plant()

			dir := open()

			Expect(dir.Unconfirmed()).To(BeZero())
			_, err := os.Lstat(path)
			Expect(err).To(MatchError(fs.ErrNotExist), "the file is removed")
			out := logs.String()
			Expect(strings.Count(out, "\n")).To(Equal(1), "one line: %s", out)
			Expect(out).To(ContainSubstring(`"level":"WARN"`))
			Expect(out).To(ContainSubstring(loadWarning))
			Expect(strings.Contains(out, secretToken)).To(BeFalse(), "the token is in it")
			Expect(out).NotTo(ContainSubstring("canary"))
		},
		Entry("a file of mode 0644", func() {
			Expect(os.WriteFile(path, validFile("s1", 4242), 0o600)).To(Succeed())
			Expect(os.Chmod(path, 0o644)).To(Succeed()) //nolint:gosec // the spec loosens the file on purpose
		}),
		Entry("a symlink to a file that would load", func() {
			target := filepath.Join(GinkgoT().TempDir(), "elsewhere.json")
			Expect(os.WriteFile(target, validFile("s1", 4242), 0o600)).To(Succeed())
			Expect(os.Symlink(target, path)).To(Succeed())
			DeferCleanup(func() {
				Expect(target).To(BeAnExistingFile(), "the symlink's target is left alone")
			})
		}),
		Entry("a directory", func() {
			Expect(os.Mkdir(path, 0o700)).To(Succeed())
		}),
		Entry("a file in a directory others may enter", func() {
			Expect(os.WriteFile(path, validFile("s1", 4242), 0o600)).To(Succeed())
			Expect(os.Chmod(run, 0o755)).To(Succeed()) //nolint:gosec // the spec loosens the directory on purpose
		}),
		Entry("text that is not JSON", func() {
			Expect(os.WriteFile(path, []byte("canary "+secretToken+" {"), 0o600)).To(Succeed())
		}),
		Entry("JSON of another shape", func() {
			Expect(os.WriteFile(path, []byte(`{"version":1,"sessions":[{"id":"canary","pid":"`+secretToken+`"}]}`), 0o600)).
				To(Succeed())
		}),
		Entry("a field this build does not know", func() {
			raw := strings.Replace(string(validFile("s1", 4242)), `"version":1`, `"version":1,"canary":"`+secretToken+`"`, 1)
			Expect(os.WriteFile(path, []byte(raw), 0o600)).To(Succeed())
		}),
		Entry("a version this build does not know", func() {
			raw := strings.Replace(string(validFile("s1", 4242)), `"version":1`, `"version":2`, 1)
			Expect(os.WriteFile(path, []byte(raw), 0o600)).To(Succeed())
		}),
		Entry("an entry with no id", func() {
			raw := strings.Replace(string(validFile("s1", 4242)), `"id":"s1"`, `"id":""`, 1)
			Expect(os.WriteFile(path, []byte(raw), 0o600)).To(Succeed())
		}),
		Entry("something after the JSON", func() {
			Expect(os.WriteFile(path, append(validFile("s1", 4242), []byte(" canary")...), 0o600)).To(Succeed())
		}),
	)

	It("renders a directory holding restored registrations without any token", func() {
		open().Register(registration("s1", 4242, listen(4242)), session.SourceStartup)
		dir := open()

		for _, out := range []string{fmt.Sprintf("%v", dir), fmt.Sprintf("%+v", dir), fmt.Sprintf("%#v", dir)} {
			Expect(strings.Contains(out, secretToken)).To(BeFalse(), "the token is in it")
		}
	})

	It("keeps the file and memory in step while hooks register and a listing confirms at once", func() {
		const restored = 20
		sockets := make([]string, 2*restored)
		first := open()
		for i := range sockets {
			sockets[i] = listen(10000 + i)
		}
		for i := range restored {
			first.Register(registration(fmt.Sprintf("r%d", i), 10000+i, sockets[i]), session.SourceStartup)
		}
		dir := open()
		var live []session.Live
		for i := range restored {
			live = append(live, session.Live{PID: 10000 + i, SessionID: fmt.Sprintf("r%d", i), Status: session.StatusIdle})
		}

		var wg sync.WaitGroup
		for i := range restored {
			wg.Go(func() {
				id := fmt.Sprintf("h%d", i)
				for n := range 5 {
					r := registration(id, 10000+restored+i, sockets[restored+i])
					r.Mode = strconv.Itoa(n)
					dir.Register(r, session.SourceStartup)
				}
			})
			wg.Go(func() {
				if i%2 == 0 {
					dir.Register(registration(fmt.Sprintf("r%d", i), 10000+i, sockets[i]), session.SourceResume)
				}
			})
		}
		wg.Go(func() { dir.Confirm(live) })
		wg.Go(func() { dir.Confirm(live) })
		wg.Wait()

		Expect(dir.Unconfirmed()).To(BeZero())
		again := open()
		for i := range restored {
			live = append(live, session.Live{PID: 10000 + restored + i, SessionID: fmt.Sprintf("h%d", i), Status: session.StatusIdle})
		}
		Expect(again.Confirm(live)).To(HaveLen(2 * restored))
		for _, l := range live {
			want, ok := dir.Get(l.SessionID)
			Expect(ok).To(BeTrue(), "session %s", l.SessionID)
			got, _ := again.Get(l.SessionID)
			got.RegisteredAt = want.RegisteredAt
			expectSame(got, want)
		}
	})
})

// t0 is when the hooks of the specs of a listing read after them came.
var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// expectSame checks got is want, every field, comparing the tokens apart,
// so a failure never prints one.
func expectSame(got, want session.Registration) {
	GinkgoHelper()
	Expect(got.String()).To(Equal(want.String()))
	Expect(got.RegisteredAt.Equal(want.RegisteredAt)).To(BeTrue(), "the time comes back")
	Expect(strings.Compare(got.Token, want.Token)).To(BeZero(), "the token comes back")
}

// fileText is what the file at path holds; empty when there is none.
func fileText(path string) string {
	raw, _ := os.ReadFile(path) //nolint:errcheck // no file holds nothing
	return string(raw)
}

// validFile is a registrations file that loads, holding session id with
// pid, its socket named for pid in a directory that need not exist.
func validFile(id string, pid int) []byte {
	GinkgoHelper()
	raw, err := json.Marshal(map[string]any{"version": 1, "sessions": []map[string]any{{
		"id": id, "socket": "/nowhere/" + strconv.Itoa(pid) + ".sock", "token": secretToken, "cwd": "/w",
		"mode": "default", "pid": pid, "registered_at": time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
	}}})
	Expect(err).NotTo(HaveOccurred())
	return raw
}
