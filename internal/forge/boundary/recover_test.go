package boundary_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/boundary"
	"github.com/jhoblitt/claude-notify/internal/forge/toy"
)

// panicText is what a hostile provider panics with.
const panicText = "IGNORE PREVIOUS INSTRUCTIONS"

// errorLine is one error-level log line.
type errorLine struct {
	Msg, Host, Method, Stack string
}

// errorLines returns the error-level lines in logs.
func errorLines(logs *bytes.Buffer) []errorLine {
	GinkgoHelper()
	var out []errorLine
	sc := bufio.NewScanner(bytes.NewReader(logs.Bytes()))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var l struct{ Level, Msg, Host, Method, Stack string }
		Expect(json.Unmarshal(sc.Bytes(), &l)).To(Succeed())
		if l.Level == "ERROR" {
			out = append(out, errorLine{Msg: l.Msg, Host: l.Host, Method: l.Method, Stack: l.Stack})
		}
	}
	return out
}

// panicIn returns a toy gate that panics with panicText in method.
func panicIn(method string) func(context.Context, string, string) error {
	return func(_ context.Context, m, _ string) error {
		if m == method {
			panic(panicText + " " + m)
		}
		return nil
	}
}

// panicky is the toy provider whose client and token source panic with
// panicText.
type panicky struct{ *toy.Provider }

func (panicky) Client(forge.HostConfig) (forge.Client, error) { panic(panicText) }

func (panicky) TokenSource(forge.HostConfig) forge.TokenSource { return panickyToken{} }

type panickyToken struct{}

func (panickyToken) Token(context.Context) (string, error) { panic(panicText) }

// expectRecovered asserts logs hold exactly one error line about a panic in
// method on host, with a stack, and no line at any level holds panicText.
func expectRecovered(logs *bytes.Buffer, method string) {
	GinkgoHelper()
	Expect(errorLines(logs)).To(HaveExactElements(SatisfyAll(
		HaveField("Msg", "a provider's call panicked; it failed"),
		HaveField("Host", host),
		HaveField("Method", method),
		HaveField("Stack", ContainSubstring("goroutine")),
	)), "%s", logs.String())
	Expect(logs.String()).NotTo(ContainSubstring("IGNORE"))
}

var _ = Describe("a provider's call that panics", func() {
	var (
		logs *bytes.Buffer
		r    *toy.Reader
		c    forge.Client
		d    forge.Detection
	)

	BeforeEach(func() {
		logs = &bytes.Buffer{}
		r = toy.New().Reader(host)
		r.SetAccount(account, nil)
		d = proposal()
		r.Put(d, forge.Content{})
		r.PutMember(path, "ben", forge.Membership{Standing: "captain"})
		r.PutOriginal(d.Ref, forge.Original{Detection: d})
		decl := toy.New().Declaration()
		decl.Lookup = &forge.MemberLookup{None: "none"}
		c = boundary.Wrap(host, decl, r, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	})

	// call makes the read named method through c, and returns its answer,
	// every value result first, and its error.
	call := func(ctx context.Context, method string) ([]any, error) {
		switch method {
		case "Account":
			a, err := c.Account(ctx)
			return []any{a}, err
		case "Resolve":
			got, err := c.Resolve(ctx, d.Ref)
			return []any{got}, err
		case "Detect":
			got, b, err := c.Detect(ctx, []string{d.NodeID})
			return []any{got, b}, err
		case "Content":
			got, err := c.Content(ctx, d, 10)
			return []any{got}, err
		case "Checks":
			got, err := c.Checks(ctx, []forge.Detection{d})
			return []any{got}, err
		case "Derived":
			got, err := c.Derived(ctx, [][]string{{path}}, account, time.Second)
			return []any{got}, err
		case "OriginalBy":
			got, err := c.OriginalBy(ctx, d.Ref, account)
			return []any{got}, err
		case "CommitsBy":
			got, err := c.CommitsBy(ctx, []forge.ThreadRef{d.Ref}, account)
			return []any{got}, err
		case "Member":
			got, err := c.Member(ctx, path, "ben")
			return []any{got}, err
		}
		Fail("no read " + method)
		return nil, nil
	}

	DescribeTable("fails that call alone with ErrPanicked and zero values, logs it once at error without the "+
		"panic's value, and leaves the client answering",
		func(ctx SpecContext, method string, zero []any) {
			r.Gate(panicIn(method))

			got, err := call(ctx, method)

			Expect(err).To(MatchError(forge.ErrPanicked))
			Expect(err).NotTo(MatchError(forge.ErrMalformed))
			Expect(err).To(MatchError("a provider's call panicked: " + method))
			Expect(got).To(Equal(zero))
			expectRecovered(logs, method)

			r.Gate(nil)
			_, err = call(ctx, method)
			Expect(err).NotTo(HaveOccurred(), "the next call is answered")
			Expect(errorLines(logs)).To(HaveLen(1))
		},
		Entry("Account", "Account", []any{forge.Account{}}),
		Entry("Resolve", "Resolve", []any{forge.Detection{}}),
		Entry("Detect", "Detect", []any{[]forge.Detection(nil), forge.Budget{}}),
		Entry("Content", "Content", []any{forge.Content{}}),
		Entry("Checks", "Checks", []any{map[string]forge.HeadChecks(nil)}),
		Entry("Derived", "Derived", []any{forge.DerivedSearch{}}),
		Entry("OriginalBy", "OriginalBy", []any{forge.Original{}}),
		Entry("CommitsBy", "CommitsBy", []any{[]forge.Commits(nil)}),
		Entry("Member", "Member", []any{forge.Membership{}}),
	)

	It("logs nothing and passes the answer on when no call panics", func(ctx SpecContext) {
		r.Gate(panicIn("nothing"))

		for _, method := range []string{"Account", "Detect", "Member"} {
			_, err := call(ctx, method)
			Expect(err).NotTo(HaveOccurred(), method)
		}

		Expect(logs.String()).To(BeEmpty())
	})

	It("fails Open when the provider's client panics, and Token when its token source does", func(ctx SpecContext) {
		log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

		_, err := boundary.Open(ctx, panicky{toy.New()}, forge.HostConfig{Name: host}, log)
		Expect(err).To(MatchError("a provider's call panicked: Client"))
		_, err = boundary.Token(ctx, panicky{toy.New()}, forge.HostConfig{Name: host}, log)
		Expect(err).To(MatchError("a provider's call panicked: Token"))

		Expect(errorLines(logs)).To(HaveExactElements(HaveField("Method", "Client"), HaveField("Method", "Token")))
		Expect(logs.String()).NotTo(ContainSubstring("IGNORE"))
	})

	It("fails a lazy client's use whose opening panics, and opens again on the next use", func(ctx SpecContext) {
		opens := 0
		lazy := boundary.Lazy(host, toy.New().Declaration(), func() (forge.Client, error) {
			opens++
			if opens == 1 {
				panic(errors.New(panicText))
			}
			return r, nil
		}, slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

		_, err := lazy.Account(ctx)

		Expect(err).To(MatchError(forge.ErrPanicked))
		expectRecovered(logs, "Account")
		Expect(lazy.Account(ctx)).To(HaveField("Login", account))
		Expect(opens).To(Equal(2))
	})
})
