package main

// Repository lints. Each test replaces a rule that used to live as prose in
// CLAUDE.md, AGENTS.md, or a plan document; the failure message says how to fix it.

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/0xSMW/mail.app-cli/v3/internal/clierr"
	"github.com/0xSMW/mail.app-cli/v3/internal/gmail"
)

// trackedFiles lists files git tracks, or skips the test outside a checkout.
func trackedFiles(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("git", "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("git ls-files unavailable: %v", err)
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			if _, err := os.Stat(f); err == nil {
				files = append(files, f)
			}
		}
	}
	return files
}

// A bare .gitignore pattern once matched a same-named directory and silently
// dropped the embedded skill from fresh clones.
func TestGitignoreMatchesNoTrackedFile(t *testing.T) {
	trackedFiles(t)
	out, err := exec.Command("git", "ls-files", "--cached", "--ignored", "--exclude-standard").Output()
	if err != nil {
		t.Fatalf("git ls-files --ignored: %v", err)
	}
	if s := strings.TrimSpace(string(out)); s != "" {
		t.Fatalf(".gitignore matches tracked files; anchor the pattern (/name) or narrow it:\n%s", s)
	}
}

func TestEmbeddedFilesAreTracked(t *testing.T) {
	tracked := map[string]bool{}
	for _, f := range trackedFiles(t) {
		tracked[f] = true
	}
	embed := regexp.MustCompile(`^//go:embed\s+(.+)$`)
	for _, file := range goSources(t, ".") {
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			m := embed.FindStringSubmatch(strings.TrimSpace(scanner.Text()))
			if m == nil {
				continue
			}
			for _, pattern := range strings.Fields(m[1]) {
				matches, _ := filepath.Glob(filepath.Join(filepath.Dir(file), pattern))
				if len(matches) == 0 {
					t.Errorf("%s: //go:embed %s matches nothing", file, pattern)
				}
				for _, match := range matches {
					if !tracked[filepath.ToSlash(match)] {
						t.Errorf("%s: embedded %s is not tracked by git; a fresh clone will not build", file, match)
					}
				}
			}
		}
		f.Close()
	}
}

// Docs, fixtures, and tests must never carry live inbox data. Addresses use
// reserved domains (RFC 2606, RFC 6761).
var reservedEmailDomain = regexp.MustCompile(`(?i)(^|\.)(example(\.com|\.net|\.org)?|test|invalid|localhost)$`)

// Public brand newsletters used for the fictional publication screenshots in
// docs/images; they identify no person's inbox.
var allowedEmails = map[string]string{
	"newsletter@substack.com": "scripts/fixtures/publication.json",
	"newsletter@github.com":   "scripts/fixtures/publication.json",
	"newsletter@raycast.com":  "scripts/fixtures/publication.json",
}

func TestTrackedTextUsesReservedEmailDomains(t *testing.T) {
	email := regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+)`)
	for _, file := range trackedFiles(t) {
		switch filepath.Ext(file) {
		case ".png", ".jpg", ".sum", ".mod":
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, m := range email.FindAllStringSubmatch(line, -1) {
				domain := strings.TrimRight(m[1], ".")
				allowedIn := allowedEmails[strings.ToLower(m[0])]
				if reservedEmailDomain.MatchString(domain) || allowedIn == file || (allowedIn != "" && file == "repo_lint_test.go") {
					continue
				}
				t.Errorf("%s:%d: %s is not a reserved example domain; fictionalize it (example.com, *.test, *.invalid)", file, i+1, m[0])
			}
		}
	}
}

// surface parses .surface, which TestSurfaceSnapshot keeps current.
func surface(t *testing.T) (commands map[string]bool, flags map[string]map[string]bool) {
	t.Helper()
	data, err := os.ReadFile(".surface")
	if err != nil {
		t.Fatal(err)
	}
	commands, flags = map[string]bool{}, map[string]map[string]bool{}
	line := regexp.MustCompile(`^(.*?)(?: --([a-z0-9-]+)(?: \(-([a-zA-Z0-9])\))?)?(?: \[hidden\])?$`)
	for _, raw := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		m := line.FindStringSubmatch(raw)
		path := m[1]
		if path == "(root)" {
			path = ""
		}
		commands[path] = true
		if flags[path] == nil {
			flags[path] = map[string]bool{}
		}
		if m[2] != "" {
			flags[path]["--"+m[2]] = true
		}
		if m[3] != "" {
			flags[path]["-"+m[3]] = true
		}
	}
	return commands, flags
}

// userDocs are the shipped docs: README, the embedded skill, and every
// Markdown file README links to. Design notes outside that set are not linted.
func userDocs(t *testing.T) []string {
	t.Helper()
	docs := []string{"README.md", "skills/mail-app-cli/SKILL.md"}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`\]\(([^)#\s]+\.md)(?:#[^)]*)?\)`).FindAllStringSubmatch(string(readme), -1) {
		if !strings.Contains(m[1], "://") {
			docs = append(docs, filepath.Clean(m[1]))
		}
	}
	return docs
}

// versionOutput matches `mail-app-cli 2.0.0`, which quotes output, not a command.
var versionOutput = regexp.MustCompile(`^v?[0-9]+\.[0-9]+`)

var fence = regexp.MustCompile("(?s)```[a-z]*\n(.*?)```")
var inlineCode = regexp.MustCompile("`([^`\n]+)`")

func codeSpans(doc string) []string {
	var spans []string
	for _, m := range fence.FindAllStringSubmatch(doc, -1) {
		spans = append(spans, strings.Split(m[1], "\n")...)
	}
	for _, m := range inlineCode.FindAllStringSubmatch(fence.ReplaceAllString(doc, ""), -1) {
		spans = append(spans, m[1])
	}
	return spans
}

func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	var quote rune
	inWord := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

// Every `mail-app-cli ...` invocation in README, the skill, and docs must name
// a real command path and flags that command accepts.
func TestDocInvocationsExistInSurface(t *testing.T) {
	commands, flags := surface(t)
	separators := regexp.MustCompile(`\||&&|;|\$\(|\)`)
	for _, doc := range userDocs(t) {
		data, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, span := range codeSpans(string(data)) {
			for _, segment := range separators.Split(span, -1) {
				words := shellWords(segment)
				start := -1
				for i, w := range words {
					if w == "mail-app-cli" {
						start = i + 1
						break
					}
				}
				if start < 0 {
					continue
				}
				path, positional, afterFlag := "", false, false
				for _, w := range words[start:] {
					if strings.HasPrefix(w, "-") && len(w) > 1 {
						name := strings.SplitN(w, "=", 2)[0]
						if !flagInScope(flags, path, name) {
							t.Errorf("%s: `%s`: %q is not a flag of %q (see .surface)", doc, strings.TrimSpace(segment), name, displayPath(path))
						}
						afterFlag = !strings.Contains(w, "=")
						continue
					}
					next := strings.TrimSpace(path + " " + w)
					if !positional && commands[next] {
						path, afterFlag = next, false
						continue
					}
					if path == "" && afterFlag {
						// The value of a root flag, as in --backend native doctor.
						afterFlag = false
						continue
					}
					if path == "" && !positional && !versionOutput.MatchString(w) {
						t.Errorf("%s: `%s`: %q is not a command (see .surface)", doc, strings.TrimSpace(segment), w)
					}
					positional = true
				}
			}
		}
	}
}

func flagInScope(flags map[string]map[string]bool, path, name string) bool {
	for {
		if flags[path][name] {
			return true
		}
		if path == "" {
			return false
		}
		if i := strings.LastIndex(path, " "); i >= 0 {
			path = path[:i]
		} else {
			path = ""
		}
	}
}

func displayPath(path string) string {
	if path == "" {
		return "mail-app-cli"
	}
	return "mail-app-cli " + path
}

// The exit-code tables agents and people read must match internal/clierr.
func TestDocExitCodesMatchClierr(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	skill, err := os.ReadFile("skills/mail-app-cli/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	readmeRows := regexp.MustCompile("(?m)^\\| ([0-9]+) \\| `([a-z_]+)` \\|").FindAllStringSubmatch(string(readme), -1)
	skillLine := regexp.MustCompile(`(?m)^- Exit codes.*$`).FindString(string(skill))
	skillPairs := regexp.MustCompile("([0-9]+) `([a-z_]+)`").FindAllStringSubmatch(skillLine, -1)
	want := map[string]string{}
	for _, row := range clierr.Table() {
		want[fmt.Sprint(row.Exit)] = string(row.Code)
	}
	for name, got := range map[string][][]string{"README.md exit-code table": readmeRows, "SKILL.md exit-code line": skillPairs} {
		seen := map[string]string{}
		for _, m := range got {
			seen[m[1]] = m[2]
		}
		if fmt.Sprint(seen) != fmt.Sprint(want) {
			t.Errorf("%s = %v, internal/clierr.Table() = %v", name, seen, want)
		}
	}
}

// camelCase field names the skill and README tell agents to read must exist in
// the Go source as a JSON tag or string key.
func TestDocJSONFieldsExist(t *testing.T) {
	var source strings.Builder
	for _, file := range goSources(t, ".") {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		source.Write(data)
	}
	src := source.String()
	camel := regexp.MustCompile(`\b[a-z][a-z0-9]*(?:[A-Z][a-z0-9]*)+\b`)
	for _, doc := range []string{"skills/mail-app-cli/SKILL.md", "README.md"} {
		data, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		missing := map[string]bool{}
		for _, m := range inlineCode.FindAllStringSubmatch(string(data), -1) {
			if strings.Contains(m[1], "mail-app-cli") || strings.HasPrefix(m[1], "--") {
				continue
			}
			for _, field := range camel.FindAllString(m[1], -1) {
				if !strings.Contains(src, `"`+field+`"`) && !strings.Contains(src, `json:"`+field+`,`) {
					missing[field] = true
				}
			}
		}
		if len(missing) > 0 {
			names := make([]string, 0, len(missing))
			for name := range missing {
				names = append(names, name)
			}
			sort.Strings(names)
			t.Errorf("%s names JSON fields no Go source emits: %s", doc, strings.Join(names, ", "))
		}
	}
}

// Relative Markdown links must resolve, so deleting a doc cannot strand a link.
func TestMarkdownLinksResolve(t *testing.T) {
	link := regexp.MustCompile(`\]\(([^)#\s]+)(?:#[^)]*)?\)`)
	for _, doc := range trackedFiles(t) {
		if !strings.HasSuffix(doc, ".md") {
			continue
		}
		data, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range link.FindAllStringSubmatch(string(data), -1) {
			target := m[1]
			if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(doc), target)); err != nil {
				t.Errorf("%s links to missing %s", doc, target)
			}
		}
	}
	// Bare repo paths in prose and help text, such as docs/gmail-labels.md.
	path := regexp.MustCompile(`\b((?:docs|plans|scripts|skills)/[A-Za-z0-9_./-]+\.(?:md|py|json))\b`)
	for _, file := range trackedFiles(t) {
		// eval/ records name files the ablation deleted, on purpose.
		if ext := filepath.Ext(file); (ext != ".md" && ext != ".go") || strings.HasPrefix(file, "eval/") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range path.FindAllStringSubmatch(string(data), -1) {
			if _, err := os.Stat(m[1]); err != nil {
				t.Errorf("%s mentions missing %s", file, m[1])
			}
		}
	}
}

// Library and command code writes through injected writers so tests and
// concurrent in-process runs see their own output. Only the process entry
// points below may touch the real streams.
var allowedStdStreams = map[string]string{
	"cmd/root.go":                      "Execute passes the process streams to Run",
	"pkg/mail/warn.go":                 "default Warn sink; clients override it with SetWarn",
	"internal/mailax/native_darwin.go": "MAIL_APP_CLI_FOCUS_DIAGNOSTICS debug output",
}

func TestNoDirectStdStreams(t *testing.T) {
	for _, dir := range []string{"cmd", "internal", "pkg"} {
		for _, file := range goSources(t, dir) {
			if _, ok := allowedStdStreams[filepath.ToSlash(file)]; ok {
				continue
			}
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" && (sel.Sel.Name == "Stdout" || sel.Sel.Name == "Stderr" || sel.Sel.Name == "Stdin") {
					t.Errorf("%s: os.%s; use the command's injected writer or reader (cmd.OutOrStdout, a.rootCmd.InOrStdin)", fset.Position(sel.Pos()), sel.Sel.Name)
				}
				return true
			})
		}
	}
}

// goSources lists non-test .go files under dir, every build tag included.
func goSources(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "testdata" || d.Name() == "vendor") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// The Gmail status table in docs/gmail-labels.md lists exactly the statuses
// internal/gmail reports per address, then the account-only statuses
// cmd/labels_auth_status.go adds.
func TestGmailStatusTableMatchesAuthStatuses(t *testing.T) {
	data, err := os.ReadFile("docs/gmail-labels.md")
	if err != nil {
		t.Fatal(err)
	}
	command, err := os.ReadFile("cmd/labels_auth_status.go")
	if err != nil {
		t.Fatal(err)
	}
	var perAddress, accountOnly []string
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\| (Account only\\.)?").FindAllStringSubmatch(string(data), -1) {
		if m[2] != "" {
			accountOnly = append(accountOnly, m[1])
		} else {
			perAddress = append(perAddress, m[1])
		}
	}
	var want []string
	for _, status := range gmail.AuthStatuses() {
		want = append(want, string(status))
	}
	if strings.Join(perAddress, ",") != strings.Join(want, ",") {
		t.Errorf("docs/gmail-labels.md per-address statuses = %v, gmail.AuthStatuses() = %v", perAddress, want)
	}
	for _, status := range accountOnly {
		if !strings.Contains(string(command), `"`+status+`"`) {
			t.Errorf("docs/gmail-labels.md documents account status %q that cmd/labels_auth_status.go never reports", status)
		}
	}
}
