package lookup_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/lookup"
)

const (
	liveID   = "11111111-1111-1111-1111-111111111111"
	exitedID = "22222222-2222-2222-2222-222222222222"
)

// transcript is a session that linked octo/repo#7, created octo/repo#9 and
// octo/Other#3 with gh pr create, linked a GitLab merge request, created
// octo/lab#5, whose recorded link is a GitLab merge request's, and linked a
// pull request on another GitHub host.
const transcript = `{"type":"pr-link","prNumber":7,"prRepository":"octo/repo","prUrl":"https://github.com/octo/repo/pull/7"}
{"type":"pr-link","prNumber":4,"prRepository":"octo/ent","prUrl":"https://ghe.example.com/octo/ent/pull/4"}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","id":"tu1","input":{"command":"gh pr create --fill"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"https://github.com/octo/repo/pull/9\n"}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","id":"tu2","input":{"command":"cd x && gh pr create --draft"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu2","content":"https://github.com/octo/Other/pull/3\n"}]}}
{"type":"pr-link","prNumber":12,"prRepository":"grp/sub/proj","prUrl":"https://gitlab.example.com/grp/sub/proj/-/merge_requests/12"}
{"type":"pr-link","prNumber":5,"prRepository":"octo/lab","prUrl":"https://gitlab.example.com/octo/lab/-/merge_requests/5"}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","id":"tu3","input":{"command":"gh pr create"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu3","content":"https://github.com/octo/lab/pull/5\n"}]}}
`

var _ = Describe("Transcripts", func() {
	var root string

	write := func(name, body string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(name), 0o700)).To(Succeed())
		Expect(os.WriteFile(name, []byte(body), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		config := GinkgoT().TempDir()
		root = filepath.Join(config, "projects")
		project := filepath.Join(root, "-home-me-work")
		write(filepath.Join(project, liveID+".jsonl"), transcript)
		write(filepath.Join(project, exitedID+".jsonl"), transcript)
		// The live session is registered under this test's own pid, which
		// is alive; the exited one has no registry entry.
		write(filepath.Join(config, "sessions", "1.json"),
			`{"sessionId":"`+liveID+`","status":"idle","pid":`+strconv.Itoa(os.Getpid())+`}`)
	})

	It("returns the GitHub pull requests each live session links, those it created told apart, from one read",
		func(ctx SpecContext) {
			got, err := lookup.New([]string{root}).Linked(ctx)

			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(map[string][]lookup.Reference{
				liveID: {
					{Ref: forge.ThreadRef{Host: "github.com", Repo: "octo/Other", Number: 3}, Created: true},
					{Ref: forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 7}},
					{Ref: forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 9}, Created: true},
				},
			}), "the exited session, both GitLab references and the other host's pull request are left out")
		})

	It("returns nothing for roots that hold no sessions", func(ctx SpecContext) {
		got, err := lookup.New([]string{filepath.Join(GinkgoT().TempDir(), "projects")}).Linked(ctx)

		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeEmpty())
	})

	It("reads nothing for a context that has ended", func(ctx SpecContext) {
		done, cancel := context.WithCancel(ctx)
		cancel()

		got, err := lookup.New([]string{root}).Linked(done)

		Expect(err).To(MatchError(context.Canceled))
		Expect(got).To(BeNil())
	})

	It("gives up on a read that outlasts its context, and lets the next call wait on it rather than start another",
		func(ctx SpecContext) {
			// The live session's transcript is a FIFO: reading it blocks
			// until something writes it.
			fifo := filepath.Join(root, "-home-me-work", liveID+".jsonl")
			Expect(os.Remove(fifo)).To(Succeed())
			Expect(syscall.Mkfifo(fifo, 0o600)).To(Succeed())
			DeferCleanup(func() {
				// Ends a read still blocked, should the spec fail early.
				if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					Expect(w.Close()).To(Succeed())
				}
			})
			t := lookup.New([]string{root})

			short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			_, err := t.Linked(short)
			Expect(err).To(MatchError(context.DeadlineExceeded))

			type result struct {
				got map[string][]lookup.Reference
				err error
			}
			waited := make(chan result, 1)
			go func() {
				got, readErr := t.Linked(ctx)
				waited <- result{got, readErr}
			}()
			// Ending the read before the call has joined it would let the call
			// start a second read, which blocks on the FIFO for ever.
			Eventually(t.Waiting).WithTimeout(5*time.Second).WithPolling(time.Millisecond).Should(Equal(1),
				"the second call waits on the read the first one gave up on")
			w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
			Expect(err).NotTo(HaveOccurred())
			_, err = w.WriteString(transcript)
			Expect(err).NotTo(HaveOccurred())
			Expect(w.Close()).To(Succeed())

			var r result
			Eventually(waited).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Receive(&r))
			Expect(r.err).NotTo(HaveOccurred())
			Expect(r.got).To(HaveKeyWithValue(liveID, ContainElement(lookup.Reference{
				Ref: forge.ThreadRef{Host: "github.com", Repo: "octo/repo", Number: 9}, Created: true,
			})),
				"the waiting call got the first read's result: a second read would have blocked on the FIFO")
		})
})
