package forge_test

import (
	"context"
	"errors"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/forgefakes"
)

var _ = DescribeTable("ValidToken accepts 1 to 4096 bytes with no whitespace or control character",
	func(token string, want bool) {
		Expect(forge.ValidToken(token)).To(Equal(want), "a token of %d bytes", len(token))
	},
	Entry("a GitLab personal access token", "glpat-abc", true),
	Entry("4096 bytes", strings.Repeat("a", 4096), true),
	Entry("empty", "", false),
	Entry("4097 bytes", strings.Repeat("a", 4097), false),
	Entry("a space", "glpat abc", false),
	Entry("a newline", "glpat-abc\n", false),
	Entry("a NUL", "glpat-\x00abc", false),
)

var _ = Describe("CachedToken", func() {
	const ttl = time.Minute

	var (
		src *forgefakes.FakeTokenSource
		at  time.Time
	)

	BeforeEach(func() {
		src = &forgefakes.FakeTokenSource{}
		at = time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	})

	now := func() time.Time { return at }

	It("asks the source once within the interval and again after it", func(ctx SpecContext) {
		src.TokenReturnsOnCall(0, "first", nil)
		src.TokenReturnsOnCall(1, "second", nil)
		cached := forge.CachedToken(src, ttl, now)

		Expect(cached.Token(ctx)).To(Equal("first"))
		at = at.Add(ttl - time.Nanosecond)
		Expect(cached.Token(ctx)).To(Equal("first"))
		Expect(src.TokenCallCount()).To(Equal(1))

		at = at.Add(time.Nanosecond)
		Expect(cached.Token(ctx)).To(Equal("second"))
		Expect(src.TokenCallCount()).To(Equal(2))
	})

	It("keeps a token for the interval from when the source returned it", func(ctx SpecContext) {
		src.TokenStub = func(context.Context) (string, error) {
			at = at.Add(10 * time.Second)
			return "slow", nil
		}
		cached := forge.CachedToken(src, ttl, now)

		Expect(cached.Token(ctx)).To(Equal("slow"))
		at = at.Add(ttl - time.Second)
		Expect(cached.Token(ctx)).To(Equal("slow"))
		Expect(src.TokenCallCount()).To(Equal(1))
	})

	It("returns the source's error and keeps nothing", func(ctx SpecContext) {
		lookupErr := errors.New("no token for this host")
		src.TokenReturnsOnCall(0, "", lookupErr)
		src.TokenReturnsOnCall(1, "later", nil)
		cached := forge.CachedToken(src, ttl, now)

		_, err := cached.Token(ctx)
		Expect(err).To(BeIdenticalTo(lookupErr))

		Expect(cached.Token(ctx)).To(Equal("later"))
		Expect(src.TokenCallCount()).To(Equal(2))
	})

	It("runs the source once for ten concurrent first callers", func(ctx SpecContext) {
		release := make(chan struct{})
		src.TokenStub = func(context.Context) (string, error) {
			<-release
			return "shared", nil
		}
		cached := forge.CachedToken(src, ttl, now)

		got := make(chan string, 10)
		for range 10 {
			go func() {
				defer GinkgoRecover()
				tok, err := cached.Token(ctx)
				Expect(err).NotTo(HaveOccurred())
				got <- tok
			}()
		}
		Eventually(src.TokenCallCount).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Equal(1))
		Consistently(src.TokenCallCount).WithTimeout(200 * time.Millisecond).WithPolling(10 * time.Millisecond).Should(Equal(1))
		close(release)

		for range 10 {
			Eventually(got).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Receive(Equal("shared")))
		}
		Expect(src.TokenCallCount()).To(Equal(1))
	})

	It("returns a waiting caller's context error while another caller looks the token up", func(ctx SpecContext) {
		release := make(chan struct{})
		src.TokenStub = func(ctx context.Context) (string, error) {
			select {
			case <-release:
				return "late", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		cached := forge.CachedToken(src, ttl, now)
		first := make(chan string, 1)
		go func() {
			defer GinkgoRecover()
			tok, err := cached.Token(ctx)
			Expect(err).NotTo(HaveOccurred())
			first <- tok
		}()
		Eventually(src.TokenCallCount).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Equal(1))

		waitCtx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := cached.Token(waitCtx)
		Expect(err).To(MatchError(context.Canceled))

		close(release)
		Eventually(first).WithTimeout(5 * time.Second).WithPolling(10 * time.Millisecond).Should(Receive(Equal("late")))
		Expect(src.TokenCallCount()).To(Equal(1))
	})
})
