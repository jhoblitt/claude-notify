package gitlab_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
	"github.com/jhoblitt/claude-notify/internal/forge/gitlab"
)

// replaceOnce rewrites the first answer of kind w gives, replacing old with
// new in its body as sent, so a body can hold what a map cannot: a key
// twice.
func replaceOnce(w *world, kind, old, new string) {
	w.onRequest(func(c call, _ int) *answer {
		if c.Kind != kind {
			return nil
		}
		w.mu.Lock()
		a := w.answer(c)
		w.mu.Unlock()
		body := string(a.Body)
		Expect(body).To(ContainSubstring(old))
		return &answer{Status: a.Status, Header: a.Header, Body: []byte(strings.Replace(body, old, new, 1))}
	})
}

// An answer whose keys the presence check and the decoder would read
// differently is refused.
var _ = Describe("keys the decoder would read otherwise", func() {
	var (
		w  *world
		id string
	)

	BeforeEach(func() {
		w = newWorld()
		id = w.add("grp/app", &mergeRequest{Project: 1, IID: 7, Head: head, Labels: labelsOf(150)})
	})

	detect := func(ctx SpecContext) error {
		GinkgoHelper()
		ds, _, err := w.client().Detect(ctx, []string{id})
		if err != nil {
			return err
		}
		return ds[0].Err
	}

	It("refuses a key that is a selected one in another case, naming neither", func(ctx SpecContext) {
		const hostile = "HASNEXTPAGE"
		w.rewrite("snapshot", func(d map[string]any) { pageInfoOf(firstMR(d, "a0")["labels"])[hostile] = false })

		err := detect(ctx)

		Expect(err).To(MatchError(forge.ErrMalformed))
		Expect(err.Error()).NotTo(ContainSubstring(hostile))
	})

	It("refuses a key answered twice, quoting neither value", func(ctx SpecContext) {
		replaceOnce(w, "snapshot", `"endCursor":"c100"`, `"endCursor":"c100","endCursor":"`+injected+`"`)

		err := detect(ctx)

		Expect(err).To(MatchError(forge.ErrMalformed))
		Expect(err.Error()).NotTo(ContainSubstring(injected))
	})

	It("refuses a paging flag answered twice", func(ctx SpecContext) {
		replaceOnce(w, "snapshot", `"hasNextPage":true`, `"hasNextPage":true,"hasNextPage":false`)

		Expect(detect(ctx)).To(MatchError(forge.ErrMalformed))
	})

	DescribeTable("refuses an envelope whose errors or data are answered twice or in another case",
		func(ctx SpecContext, kind, old, new string) {
			mr := &mergeRequest{
				Project: 2, IID: 1, Head: head, Pipeline: detached(head, "FAILED"),
				Jobs: []map[string]any{job("failing", "FAILED", false)},
			}
			other := w.add("grp/b", mr)
			replaceOnce(w, kind, old, new)

			var err error
			if kind == "checks" {
				var res map[string]forge.HeadChecks
				res, err = w.client().Checks(ctx, []forge.Detection{{NodeID: other}})
				if err == nil {
					err = res[other].Err
				}
			} else {
				_, _, err = w.client().Detect(ctx, []string{other})
			}

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).NotTo(ContainSubstring(injected))
		},
		Entry("errors twice, the second empty", "snapshot", `{"data":`, `{"errors":[{"message":"`+injected+`"}],"errors":[],"data":`),
		Entry("data twice", "snapshot", `{"data":`, `{"data":null,"data":`),
		Entry("data in another case", "snapshot", `{"data":`, `{"DATA":null,"data":`),
		Entry("an alias of checks twice", "checks", `{"a0":`, `{"a0":{"nodes":[]},"a0":`),
	)
})

// Small types the walk cannot check completely: each is refused on its
// first answer, healthy or not.
type (
	noTag struct {
		A string
	}
	Inner struct {
		X string `json:"x"`
	}
	embeddedPointer struct {
		*Inner
	}
	withMap struct {
		M map[string]string `json:"m"`
	}
	withInterface struct {
		I any `json:"i"`
	}
	withArray struct {
		A [2]string `json:"a"`
	}
	withNullableMap struct {
		M *map[string]string `json:"m"`
	}
)

var _ = Describe("an answer type the walk cannot check", func() {
	DescribeTable("is refused, as the program's fault, before any value is read",
		func(raw string, v any) {
			err := gitlab.Decode([]byte(raw), v)

			Expect(err).To(MatchError(gitlab.ErrUnwalkable))
			Expect(err).NotTo(MatchError(forge.ErrMalformed))
		},
		Entry("an exported field with no json tag", `{"A": "x"}`, &noTag{}),
		Entry("an embedded pointer", `{"x": "y"}`, &embeddedPointer{}),
		Entry("a map", `{"m": {}}`, &withMap{}),
		Entry("an interface", `{"i": 1}`, &withInterface{}),
		Entry("an array, a kind it has no case for", `{"a": ["x", "y"]}`, &withArray{}),
		Entry("a map behind a pointer, absent from the answer", `{}`, &withNullableMap{}),
		Entry("a map at the root", `{}`, &map[string]string{}),
	)
})
