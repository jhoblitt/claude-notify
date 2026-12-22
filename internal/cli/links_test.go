package cli_test

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// repoRoot is the repository's root, seen from this package's directory.
const repoRoot = "../.."

// repoBlob begins a URL to a file on this repository's main branch on
// GitHub, which is checked against the local file of the same path.
const repoBlob = "https://github.com/jhoblitt/claude-notify/blob/main/"

// The Markdown read here is what the documents write. Left out: a target
// in angle brackets and an indented code block, which none writes; and a
// shortcut reference, `[label]` alone, which without a definition is plain
// text and so cannot be told from a word in brackets (its definition is
// still checked where it is defined). A footnote, whose label starts with
// `^`, is no link. Prose such as m[0][1] reads as a reference-style link
// with no definition and fails: such text belongs in a code span, since
// the spec cannot tell it from a link whose definition is missing.
var (
	// A fence is matched at any indentation, since one inside a list item
	// is indented past the three spaces CommonMark allows at the top level.
	fenceOpen   = regexp.MustCompile("^ *(`{3,}|~{3,})(.*)$")
	fenceClose  = regexp.MustCompile("^ *(`{3,}|~{3,}) *$")
	headingLine = regexp.MustCompile(`^#{1,6} +(.*?)(?: +#+)? *$`)
	itemStart   = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s|^\s*\|`)
	lineBreak   = regexp.MustCompile(`\s*\n\s*`)
	linkTitle   = `(?:\s+(?:"[^"]*"|'[^']*'|\([^()]*\)))?`
	inlineLink  = regexp.MustCompile(`\]\(\s*([^)\s]+)` + linkTitle + `\s*\)`)
	refLink     = regexp.MustCompile(`\[([^\[\]]+)\]\[([^\[\]]*)\]`)
	refDef      = regexp.MustCompile(`^ {0,3}\[([^\[\]]+)\]:\s*(\S+)` + linkTitle + `\s*$`)
	blobURL     = regexp.MustCompile(regexp.QuoteMeta(repoBlob) + "([^)\\s>#]+)(?:#([^)\\s>]*))?")
	urlScheme   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
)

// docLink is one link a document makes to a file of the repository.
type docLink struct {
	Line    int
	Written string
	// Path is relative to the linking document's directory, or to the
	// repository's root when FromRoot is set; empty for the document itself.
	Path     string
	FromRoot bool
	Anchor   string
	// Undefined marks a reference-style link whose label no definition has.
	Undefined bool
	// Unclosed marks a fence that the document never closes.
	Unclosed bool
}

// prose returns the lines of a Markdown document with each line of a
// fenced code block emptied, so no link or heading is found in one. A
// block closes on a fence of its opening character, at least as long, with
// no info string. unclosed is the index of the line that opens a block
// the document never closes, or -1.
func prose(text string) (lines []string, unclosed int) {
	lines = strings.Split(text, "\n")
	var fence string
	for i, line := range lines {
		if fence == "" {
			m := fenceOpen.FindStringSubmatch(line)
			if m == nil || (m[1][0] == '`' && strings.Contains(m[2], "`")) {
				continue
			}
			fence = m[1]
			unclosed = i
		} else if m := fenceClose.FindStringSubmatch(line); m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence) {
			fence = ""
		}
		lines[i] = ""
	}
	if fence == "" {
		unclosed = -1
	}
	return lines, unclosed
}

// block is a run of a document's lines that a code span can cross: a
// paragraph, a list item, a table row, or a heading alone. raw is its
// lines joined; text is raw with its code spans blanked, so an offset
// means the same in both.
type block struct {
	first int
	raw   string
	text  string
}

// line is the document's line, from 1, that offset in b's text is on.
func (b block) line(offset int) int {
	return b.first + strings.Count(b.text[:offset], "\n") + 1
}

// blocks splits the lines prose returns into blocks.
func blocks(lines []string) []block {
	var out []block
	var run []string
	first := 0
	flush := func() {
		if len(run) > 0 {
			raw := strings.Join(run, "\n")
			out = append(out, block{first: first, raw: raw, text: withoutCodeSpans(raw)})
			run = nil
		}
	}
	for i, line := range lines {
		switch {
		case strings.TrimSpace(line) == "":
			flush()
		case headingLine.MatchString(line):
			flush()
			out = append(out, block{first: i, raw: line, text: withoutCodeSpans(line)})
		case itemStart.MatchString(line):
			flush()
			first = i
			run = []string{line}
		default:
			if len(run) == 0 {
				first = i
			}
			run = append(run, line)
		}
	}
	flush()
	return out
}

// withoutCodeSpans blanks each inline code span of text, from a run of
// backticks to the next run of the same length, to spaces, keeping its
// line breaks so offsets keep their lines. A run that nothing closes is
// kept as text.
func withoutCodeSpans(text string) string {
	b := []byte(text)
	for i := 0; i < len(b); {
		if b[i] != '`' {
			i++
			continue
		}
		n := backticks(text[i:])
		end := closingRun(text[i+n:], n)
		if end < 0 {
			i += n
			continue
		}
		end += i + 2*n
		for j := i; j < end; j++ {
			if b[j] != '\n' {
				b[j] = ' '
			}
		}
		i = end
	}
	return string(b)
}

// backticks is the length of the run of backticks s begins with.
func backticks(s string) int {
	n := 0
	for n < len(s) && s[n] == '`' {
		n++
	}
	return n
}

// closingRun returns where in s a run of exactly n backticks begins, or -1.
func closingRun(s string, n int) int {
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		run := backticks(s[i:])
		if run == n {
			return i
		}
		i += run
	}
	return -1
}

// slug is the anchor GitHub gives a Markdown heading's text.
func slug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

// anchorsOf returns the anchors of a Markdown document's headings, in
// order, a repeated slug suffixed -1, -2 and on.
func anchorsOf(text string) []string {
	var anchors []string
	seen := map[string]int{}
	lines, _ := prose(text)
	for _, line := range lines {
		m := headingLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		s := slug(m[1])
		if n := seen[s]; n > 0 {
			anchors = append(anchors, fmt.Sprintf("%s-%d", s, n))
		} else {
			anchors = append(anchors, s)
		}
		seen[s]++
	}
	return anchors
}

// refLabel is a reference label as CommonMark matches it: case and runs of
// white space ignored.
func refLabel(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// relative is the docLink of a target written without a scheme.
func relative(line int, target string) docLink {
	p, anchor, _ := strings.Cut(target, "#")
	return docLink{Line: line, Written: target, Path: p, Anchor: anchor}
}

// linksOf returns the links a Markdown document makes to files of the
// repository, outside code, in the order of their lines: inline links and
// images, reference definitions, a reference-style link that no
// definition resolves, URLs into this repository, and a fence the document
// never closes.
func linksOf(text string) []docLink {
	lines, unclosed := prose(text)
	var links []docLink
	if unclosed >= 0 {
		opening := strings.TrimSpace(strings.Split(text, "\n")[unclosed])
		links = append(links, docLink{Line: unclosed + 1, Written: opening, Unclosed: true})
	}
	defined := map[string]bool{}
	for i, line := range lines {
		m := refDef.FindStringSubmatch(line)
		if m == nil || strings.HasPrefix(m[1], "^") {
			continue
		}
		defined[refLabel(m[1])] = true
		if !urlScheme.MatchString(m[2]) {
			links = append(links, relative(i+1, m[2]))
		}
	}
	for _, b := range blocks(lines) {
		for _, m := range inlineLink.FindAllStringSubmatchIndex(b.text, -1) {
			if target := b.text[m[2]:m[3]]; !urlScheme.MatchString(target) {
				links = append(links, relative(b.line(m[2]), target))
			}
		}
		for _, m := range refLink.FindAllStringSubmatchIndex(b.text, -1) {
			label := b.text[m[4]:m[5]]
			if label == "" {
				label = b.text[m[2]:m[3]]
			}
			if !strings.HasPrefix(label, "^") && !defined[refLabel(label)] {
				written := lineBreak.ReplaceAllString(b.raw[m[0]:m[1]], " ")
				links = append(links, docLink{Line: b.line(m[0]), Written: written, Undefined: true})
			}
		}
		for _, m := range blobURL.FindAllStringSubmatchIndex(b.text, -1) {
			l := docLink{Line: b.line(m[0]), Written: b.text[m[0]:m[1]], Path: b.text[m[2]:m[3]], FromRoot: true}
			if m[4] >= 0 {
				l.Anchor = b.text[m[4]:m[5]]
			}
			links = append(links, l)
		}
	}
	slices.SortStableFunc(links, func(a, b docLink) int { return cmp.Compare(a.Line, b.Line) })
	return links
}

// documents returns the repository's documents whose links are checked,
// by their paths from root.
func documents(root string) []string {
	GinkgoHelper()
	docs := []string{
		"README.md", "AGENTS.md",
		"plugins/claude-notify/skills/claude-notify/SKILL.md", "plugins/claude-notify/skills/claude-notify/commands.md",
	}
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".md" {
			return err
		}
		rel, err := filepath.Rel(root, p)
		docs = append(docs, filepath.ToSlash(rel))
		return err
	})
	Expect(err).NotTo(HaveOccurred())
	return docs
}

// brokenLinks returns one line for each link of docs, paths from root,
// that names no file of the repository, no heading or no definition, and
// for a fence the document never closes, giving the document, the line
// and the link or the fence as written.
func brokenLinks(root string, docs []string) []string {
	GinkgoHelper()
	var broken []string
	anchors := map[string][]string{}
	for _, doc := range docs {
		raw, err := os.ReadFile(filepath.Join(root, doc))
		Expect(err).NotTo(HaveOccurred(), "the document %s", doc)
		for _, l := range linksOf(string(raw)) {
			fail := func(why string) {
				broken = append(broken, fmt.Sprintf("%s:%d: %s (%s)", doc, l.Line, l.Written, why))
			}
			if l.Unclosed {
				fail("unclosed fence")
				continue
			}
			if l.Undefined {
				fail("no such definition")
				continue
			}
			target := doc
			switch {
			case l.FromRoot:
				target = path.Clean(l.Path)
			case l.Path != "":
				target = path.Join(path.Dir(doc), l.Path)
			}
			if target == ".." || strings.HasPrefix(target, "../") {
				fail("outside the repository")
				continue
			}
			if _, err := os.Stat(filepath.Join(root, target)); err != nil {
				fail("no such file")
				continue
			}
			if l.Anchor == "" {
				continue
			}
			if _, read := anchors[target]; !read {
				anchors[target] = nil
				// A directory does not read, and has no headings.
				if text, err := os.ReadFile(filepath.Join(root, target)); err == nil {
					anchors[target] = anchorsOf(string(text))
				}
			}
			if !slices.Contains(anchors[target], l.Anchor) {
				fail("no such heading")
			}
		}
	}
	return broken
}

var _ = Describe("the documents' links", func() {
	It("each name a file of the repository, and a heading in it when they name one", func() {
		docs := documents(repoRoot)
		Expect(docs).To(ContainElements("docs/demo.md", "docs/reference.md"), "the walk found the documents")
		Expect(brokenLinks(repoRoot, docs)).To(BeEmpty())
	})

	It("walk into docs/'s subdirectories", func() {
		root := GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(root, "docs", "a"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(root, "docs", "a", "b.md"), []byte("# B\n"), 0o600)).To(Succeed())
		Expect(documents(root)).To(ContainElement("docs/a/b.md"))
	})

	DescribeTable("a heading's anchor",
		func(text string, want []string) {
			Expect(anchorsOf(text)).To(Equal(want))
		},
		Entry("inline code loses its backticks", "### The `hosts` key\n", []string{"the-hosts-key"}),
		Entry("a slash and a dot are removed, their spaces kept", "## status / github.com\n", []string{"status--githubcom"}),
		Entry("a colon, a comma and an apostrophe are removed", "# Reference: status, monitor and github.com's list\n",
			[]string{"reference-status-monitor-and-githubcoms-list"}),
		Entry("equal headings are numbered from the second", "## Budgets\n\n## Budgets\n\n## Budgets\n",
			[]string{"budgets", "budgets-1", "budgets-2"}),
		Entry("a line in a fenced block is no heading", "## Real\n\n```sh\n# a comment\n```\n", []string{"real"}),
	)

	DescribeTable("a document's links",
		func(text string, want []docLink) {
			Expect(linksOf(text)).To(Equal(want))
		},
		Entry("a file and a heading in it", "See [the log](reference/daemon.md#the-log).\n",
			[]docLink{{Line: 1, Written: "reference/daemon.md#the-log", Path: "reference/daemon.md", Anchor: "the-log"}}),
		Entry("a heading of the same document", "\nSee [Budgets](#budgets).\n",
			[]docLink{{Line: 2, Written: "#budgets", Anchor: "budgets"}}),
		Entry("a link in a code span is no link", "Write `[x](gone.md)` there.\n", nil),
		Entry("a link in a fenced block is no link", "```md\n[x](gone.md)\n```\n", nil),
		Entry("a link to another host is not checked", "[a](https://example.com/x.md) [b](mailto:a@example.com)\n", nil),
		Entry("a URL to this repository's document is checked against the local file",
			"<"+repoBlob+"docs/reference.md#not-yet>\n",
			[]docLink{{
				Line: 1, Written: repoBlob + "docs/reference.md#not-yet",
				Path: "docs/reference.md", FromRoot: true, Anchor: "not-yet",
			}}),
		Entry("a link in a tilde fence is no link", "~~~\n[x](gone.md)\n~~~\n", nil),
		Entry("a link in a double-backtick span is no link", "Write ``a ` [x](gone.md) b`` there.\n", nil),
		Entry("an image is checked as a link", "![a diagram](flow.png)\n",
			[]docLink{{Line: 1, Written: "flow.png", Path: "flow.png"}}),
		Entry("two links on one line are both checked", "[a](a.md) and [b](#b)\n",
			[]docLink{{Line: 1, Written: "a.md", Path: "a.md"}, {Line: 1, Written: "#b", Anchor: "b"}}),
		Entry("a link whose text is code is checked", "See [`hosts`](#hosts).\n",
			[]docLink{{Line: 1, Written: "#hosts", Anchor: "hosts"}}),
		Entry("a code span closed from the line before hides only what is inside it",
			"Write `a\nb` then [x](x.md) and `c`.\n",
			[]docLink{{Line: 2, Written: "x.md", Path: "x.md"}}),
		Entry("a link with a title is checked", "[x](x.md \"The title\")\n",
			[]docLink{{Line: 1, Written: "x.md", Path: "x.md"}}),
		Entry("a reference-style link is checked where its target is defined",
			"See [x][the log] and [the log][].\n\n[The  Log]: reference/daemon.md#the-log\n",
			[]docLink{{Line: 3, Written: "reference/daemon.md#the-log", Path: "reference/daemon.md", Anchor: "the-log"}}),
		Entry("a reference-style link with no definition", "See [x][nowhere].\n",
			[]docLink{{Line: 1, Written: "[x][nowhere]", Undefined: true}}),
		Entry("a four-backtick block does not end on a three-backtick line",
			"````md\n```\n[x](gone.md)\n```\n````\n", nil),
		Entry("a fence line with an info string does not close a block", "```\n```sh\n[x](gone.md)\n```\n", nil),
		Entry("a footnote is no link", "Said so[^1], as [t][^1] says.\n\n[^1]: See.\n", nil),
		Entry("a stray backtick in one list item hides nothing in the next",
			"- a stray ` backtick\n- [x](x.md) and `code`\n",
			[]docLink{{Line: 2, Written: "x.md", Path: "x.md"}}),
	)

	DescribeTable("a broken link is named by its document, its line and the link",
		func(doc string, want []string) {
			dir := GinkgoT().TempDir()
			root := filepath.Join(dir, "repo")
			Expect(os.MkdirAll(filepath.Join(root, "docs"), 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "outside.md"), []byte("# Outside\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(root, "docs", "here.md"), []byte("# Here\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(root, "docs", "a.md"), []byte(doc), 0o600)).To(Succeed())
			Expect(brokenLinks(root, []string{"docs/a.md"})).To(Equal(want))
		},
		Entry("a file and a heading that exist", "[x](here.md#here)\n", nil),
		Entry("a file that does not exist", "[x](gone.md)\n", []string{"docs/a.md:1: gone.md (no such file)"}),
		Entry("a heading that does not exist", "\n[x](here.md#there)\n", []string{"docs/a.md:2: here.md#there (no such heading)"}),
		Entry("a file outside the repository", "[x](../../outside.md)\n",
			[]string{"docs/a.md:1: ../../outside.md (outside the repository)"}),
		Entry("a reference-style link with no definition", "[x][nowhere]\n",
			[]string{"docs/a.md:1: [x][nowhere] (no such definition)"}),
		Entry("a reference-style link across lines, quoted as written on one line", "[the `x`\nlog][nowhere]\n",
			[]string{"docs/a.md:1: [the `x` log][nowhere] (no such definition)"}),
		Entry("a fence still open at the end of the document", "Text.\n\n```sh\n[x](gone.md)\n",
			[]string{"docs/a.md:3: ```sh (unclosed fence)"}),
	)
})
