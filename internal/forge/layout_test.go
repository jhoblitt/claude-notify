package forge_test

import (
	"os/exec"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const module = "github.com/jhoblitt/claude-notify/"

// providers are the packages a neutral package must not depend on.
var providers = []string{module + "internal/forge/github", module + "internal/forge/gitlab", module + "internal/forge/toy"}

// The lint rules forbid these imports too, but a lint rule whose file glob
// matches nothing passes silently; this spec does not depend on them.
var _ = DescribeTable("the neutral packages import no provider",
	func(ctx SpecContext, pkg string) {
		out, err := exec.CommandContext(ctx, "go", "list", "-deps", module+pkg).Output()
		Expect(err).NotTo(HaveOccurred())

		deps := strings.Fields(string(out))

		for _, p := range providers {
			Expect(deps).NotTo(ContainElement(p), "%s depends on %s", pkg, p)
		}
	},
	Entry(nil, "internal/forge"),
	Entry(nil, "internal/forge/boundary"),
	Entry(nil, "internal/forge/pace"),
	Entry(nil, "internal/differ"),
	Entry(nil, "internal/policy"),
	Entry(nil, "internal/digest"),
	Entry(nil, "internal/registry"),
	Entry(nil, "internal/deliver"),
	Entry(nil, "internal/daemon"),
	Entry(nil, "internal/session"),
	Entry(nil, "internal/control"),
)

// The toy is for specs alone: no binary the module builds, the program and
// its tools, may depend on it.
var _ = DescribeTable("no binary depends on the toy",
	func(ctx SpecContext, pattern string) {
		out, err := exec.CommandContext(ctx, "go", "list", "-deps", module+pattern).Output()
		Expect(err).NotTo(HaveOccurred())

		Expect(strings.Fields(string(out))).NotTo(ContainElement(module+"internal/forge/toy"), "%s", pattern)
	},
	Entry(nil, "cmd/..."),
	Entry(nil, "tools/..."),
)
