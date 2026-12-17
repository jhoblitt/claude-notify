//go:build gitlab

package gitlab_test

import (
	"fmt"
	"net/http"
	"net/url"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

var _ = Describe("a merge request the account creates on the disposable GitLab", Label("integration", "gitlab"), func() {
	It("is resolved with a creation time within a minute of now", func(ctx SpecContext) {
		env := liveEnv()
		client, err := gitlab.New().Client(forge.HostConfig{
			Name: "localhost", Web: env["CLAUDE_NOTIFY_GITLAB_WEB"], API: env["CLAUDE_NOTIFY_GITLAB_API"],
			HTTP: liveHTTP(env["CLAUDE_NOTIFY_GITLAB_CA"]), Token: tokenFile(env["CLAUDE_NOTIFY_GITLAB_TOKEN_FILE_NOTIFY"]),
		})
		Expect(err).NotTo(HaveOccurred())
		// The account's own token only reads, so root's acts as it.
		notify := newActor(env, "ROOT")
		notify.sudo = env["CLAUDE_NOTIFY_GITLAB_ACCOUNT"]

		const path = "notify/own"
		var p struct {
			ID int64 `json:"id"`
		}
		notify.do(ctx, http.MethodGet, "/projects/"+url.PathEscape(path), nil, &p)
		branch := fmt.Sprintf("live-created-%d", time.Now().UnixNano())
		notify.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/repository/commits", p.ID), map[string]any{
			"branch": branch, "start_branch": "main", "commit_message": "a file for the creation-time spec",
			"actions": []map[string]any{{"action": "create", "file_path": branch + ".txt", "content": "one\n"}},
		}, nil)
		var mr struct {
			IID int `json:"iid"`
		}
		notify.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%d/merge_requests", p.ID), map[string]any{
			"source_branch": branch, "target_branch": "main", "title": "created now",
		}, &mr)
		DeferCleanup(func(ctx SpecContext) {
			notify.do(ctx, http.MethodPut, fmt.Sprintf("/projects/%d/merge_requests/%d", p.ID, mr.IID),
				map[string]any{"state_event": "close"}, nil)
		})

		d, err := client.Resolve(ctx, forge.ThreadRef{Host: "localhost", Repo: path, Space: gitlab.Space, Number: mr.IID})

		Expect(err).NotTo(HaveOccurred())
		Expect(d.ViewerIsAuthor).To(BeTrue())
		Expect(d.State).To(Equal("opened"))
		Expect(d.CreatedAt).To(BeTemporally("~", time.Now(), time.Minute))
		fmt.Fprintf(GinkgoWriter, "resolved creation time: %s\n", d.CreatedAt.Format(time.RFC3339Nano))
	})
})
