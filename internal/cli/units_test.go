package cli_test

import (
	"bufio"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	defaultUnit  = "../../contrib/systemd/claude-notify.service"
	templateUnit = "../../contrib/systemd/claude-notify@.service"
	readmeFile   = "../../README.md"
)

// unitSettings returns the values the unit file at name sets for key, in
// order, its comments left out.
func unitSettings(name, key string) []string {
	GinkgoHelper()
	f, err := os.Open(name)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(f.Close)
	var out []string
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(lines.Text()), key+"="); ok {
			out = append(out, v)
		}
	}
	Expect(lines.Err()).NotTo(HaveOccurred())
	return out
}

// asWritten is a unit's path as the README writes it for an instance named
// NAME of a user who sets no XDG_CONFIG_HOME.
func asWritten(unitPath string) string {
	return strings.NewReplacer("%E", "~/.config", "%h", "~", "%i", "NAME").Replace(unitPath)
}

var _ = Describe("the systemd units", func() {
	It("run the binary where go install puts it, the template on its instance's configuration file", func() {
		Expect(unitSettings(defaultUnit, "ExecStart")).To(Equal([]string{"%h/go/bin/claude-notify daemon"}))
		Expect(unitSettings(templateUnit, "ExecStart")).To(Equal(
			[]string{"%h/go/bin/claude-notify daemon --config %E/claude-notify/%i.yaml"}))
		Expect(unitSettings(templateUnit, "EnvironmentFile")).To(Equal([]string{"-%E/claude-notify/%i.env"}),
			"an optional file, its absence no error")
	})

	It("are what the README's steps for a second account quote", func() {
		readme, err := os.ReadFile(readmeFile)
		Expect(err).NotTo(HaveOccurred())
		_, section, found := strings.Cut(string(readme), "\n### A second account\n")
		Expect(found).To(BeTrue(), "the README has the section")
		section, _, _ = strings.Cut(section, "\n## ")

		command := strings.Fields(unitSettings(templateUnit, "ExecStart")[0])
		Expect(section).To(ContainSubstring("`" + asWritten(command[len(command)-1]) + "`"))
		Expect(section).To(ContainSubstring("`" + asWritten(strings.TrimPrefix(unitSettings(templateUnit, "EnvironmentFile")[0], "-")) + "`"))
		Expect(section).To(ContainSubstring("install -D -m 0644 contrib/systemd/claude-notify@.service " +
			"~/.config/systemd/user/claude-notify@.service\n"))
		Expect(section).To(ContainSubstring("systemctl --user enable --now claude-notify@NAME\n"))
		Expect(section).To(ContainSubstring("claude-notify doctor --config " + asWritten("%E/claude-notify/%i.yaml") + "\n"))
	})
})
