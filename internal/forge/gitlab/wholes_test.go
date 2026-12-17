package gitlab_test

import (
	"net/http"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jhoblitt/claude-notify/internal/forge"
)

// Whole answers no read can use: each read fails on every one of them as
// malformed, and never panics, whatever a server sends.
var (
	graphQLWholes = []string{
		`{"data": null}`, `{"data": null, "errors": []}`, `{}`, `{"data": {}}`, `null`, ``, `[]`,
		`{"data": []}`, `{"data": "x"}`,
	}
	restWholes = []string{`null`, `{}`, `"x"`, `[null]`, `[[]]`, `[1]`}
)

var _ = Describe("a whole answer no read can use", func() {
	for name, rc := range requiredCases {
		rest := strings.HasPrefix(name, "the ") && strings.HasSuffix(name, " events")
		wholes := graphQLWholes
		if rest {
			wholes = restWholes
		}
		for _, body := range wholes {
			It("fails "+name+" as malformed on "+strings.ReplaceAll("`"+body+"`", "\n", ""), func(ctx SpecContext) {
				w := newWorld()
				rc.setup(w)
				w.onRequest(func(c call, _ int) *answer {
					if !rc.matches(c) {
						return nil
					}
					return &answer{Status: http.StatusOK, Body: []byte(body)}
				})

				_, err := rc.read(ctx, w.client())

				Expect(err).To(MatchError(forge.ErrMalformed))
			})
		}
	}
})
