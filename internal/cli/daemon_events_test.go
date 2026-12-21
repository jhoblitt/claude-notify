package cli_test

import (
	"context"
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/cli"
	"github.com/jhoblitt/claude-notify/internal/control"
	"github.com/jhoblitt/claude-notify/internal/daemon"
	"github.com/jhoblitt/claude-notify/internal/deliver"
	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/github"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
	"github.com/jhoblitt/claude-notify/internal/monitor"
)

var _ = Describe("the daemon command's event log", func() {
	const (
		subscriber = "0024afcc-a85e-494f-828d-98ad458cf00b"
		target     = "77aa1234-0000-4000-8000-000000000000"
	)

	It("is the deliverer's too: a monitor sees a digest sent through a hook and completed", func(ctx SpecContext) {
		gh := newFakeGitHub(nil)
		p := toy.New()
		tr := p.Reader("toy.test")
		tr.SetAccount("toy-me", nil)
		thread := forge.ThreadRef{Host: "toy.test", Repo: "fleet/east", Space: "change", Number: 1}
		tr.Put(forge.Detection{
			Ref: thread, NodeID: "T_1", RepoID: "R_fleet", Kind: forge.Change, State: "active",
			UpdatedAt: time.Now().Add(-time.Hour), ViewerIsAuthor: true,
		}, forge.Content{Totals: map[forge.ItemKind]int{}})
		edges := cli.TestEdges{Run: fakeRunner(""), GitHubAPI: gh.URL, Providers: func() (*forge.Registry, []forge.Host) {
			reg, err := forge.NewRegistry(github.New(), p)
			Expect(err).NotTo(HaveOccurred())
			return reg, []forge.Host{
				{Name: "github.com", Provider: "github", Web: "https://github.com"},
				{Name: "toy.test", Provider: "toy", Web: "https://toy.test"},
			}
		}}
		socket := control.SocketPath(runtimeDir())
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- cli.RunWith(runCtx, edges, []string{"daemon"}, nil, &syncBuffer{}, &syncBuffer{}) }()
		DeferCleanup(func() {
			stop()
			Eventually(done).WithTimeout(timeout).WithPolling(polling).Should(Receive(BeNil()))
		})
		Eventually(func() error {
			_, err := control.Call(ctx, socket, control.Request{Op: control.OpStatus})
			return err
		}).WithTimeout(timeout).WithPolling(polling).Should(Succeed())
		call := func(op, session string, body any) control.Response {
			GinkgoHelper()
			raw, err := json.Marshal(body)
			Expect(err).NotTo(HaveOccurred())
			resp, err := control.Call(ctx, socket, control.Request{Op: op, Session: session, Body: raw})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.OK).To(BeTrue(), "%s: %s", op, resp.Outcome)
			return resp
		}
		ref := daemon.ThreadBody{Host: thread.Host, Repo: thread.Repo, Space: thread.Space, Number: thread.Number}
		call(control.OpBind, subscriber, ref)
		ref.Target = target
		call(control.OpAssign, "", ref)

		resp := call(control.OpHook, subscriber, daemon.HookBody{Event: deliver.EventPrompt, Prompt: "carry on"})
		var got daemon.HookResult
		Expect(json.Unmarshal(resp.Body, &got)).To(Succeed())
		Expect(got.Token).NotTo(BeEmpty(), "the prompt hook carried the binding change")
		call(control.OpHook, subscriber, daemon.HookBody{Event: deliver.EventAck, AckToken: got.Token})
		call(control.OpHook, subscriber, daemon.HookBody{Event: deliver.EventStop})

		raw, err := json.Marshal(daemon.MonitorBody{Replay: monitor.Keep})
		Expect(err).NotTo(HaveOccurred())
		readCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		_, st, err := control.Open(readCtx, socket, control.Request{Op: control.OpMonitor, Body: raw})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(st.Close)
		var kinds []string
		for !containsAll(kinds, "sent: 1 fact, through its prompt hook", "done: digest completed") {
			var fr daemon.MonitorFrame
			Expect(st.Next(&fr)).To(Succeed(), "lines so far: %v", kinds)
			kinds = append(kinds, fr.Kind+": "+fr.Text)
		}
	})
})

// containsAll reports whether every one of want is in got.
func containsAll(got []string, want ...string) bool {
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || g == w
		}
		if !found {
			return false
		}
	}
	return true
}
