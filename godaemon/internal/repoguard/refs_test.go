package repoguard_test

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	godaemonRel = "../.."
	repoRel     = "../../.."
	rulesRel    = "scripts/ci-rules.tsv"
)

type repoRef struct {
	test   string
	file   string
	source string
}

var knownGaps = map[repoRef]string{
	{test: "godaemon/internal/eventbus/eventbus_test.go", file: "crates/*/src"}:              "TestKindsMatchRustEmitSites scans every Rust source; running go for every Rust change is undecided",
	{test: "godaemon/internal/eventbus/eventbus_test.go", file: "daemon/src"}:                "same scan as crates/*/src",
	{test: "godaemon/contract/rust_methods_test.go", file: "daemon/src"}:                     "resolves route methods from whichever daemon/src module declares them; same undecided scan",
	{test: "godaemon/cmd/agents-managerd-go/live_projects_rust_cmp_test.go", file: "daemon"}: "TestLiveProjectsMatchRustBehaviorOn3060 runs the Rust daemon built from daemon/ and compares; running go for every Rust change is undecided",
}

func TestEveryRepoFileReadByGoTestsTriggersGoCI(t *testing.T) {
	godaemon, repo := absDir(t, godaemonRel), absDir(t, repoRel)
	rules := loadRules(t, filepath.Join(repo, rulesRel))
	refs, problems := scanRepoReads(t, godaemon, repo)
	if len(refs) == 0 {
		t.Fatal("no repo file references found in godaemon tests; the scanner is broken or the tests stopped reading the repo")
	}
	used := map[repoRef]bool{}
	for _, ref := range sortedRefs(refs) {
		gap := repoRef{test: ref.test, file: ref.source}
		if _, ok := knownGaps[gap]; ok {
			used[gap] = true
			continue
		}
		t.Logf("%s reads %s", ref.test, ref.file)
		if why := ciProblem(rules, ref.file); why != "" {
			problems = append(problems, ref.test+" reads "+ref.file+": "+why)
		}
	}
	for gap := range knownGaps {
		if !used[gap] {
			problems = append(problems, "stale knownGaps entry: "+gap.test+" no longer reads "+gap.file)
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Fatalf("Go tests read repo files that CI would not re-test (fix the row in %s, or make the path a literal):\n%s", rulesRel, strings.Join(problems, "\n"))
	}
}

func ciProblem(rules []ruleRow, file string) string {
	parts := firstMatch(rules, file)
	if parts == nil {
		return "no rule in " + rulesRel + " matches it"
	}
	if !parts.covers("go") {
		return "its first rule in " + rulesRel + " runs [" + parts.raw + "], not go"
	}
	return ""
}

func TestScannerResolvesIndirectRepoReads(t *testing.T) {
	repo := t.TempDir()
	godaemon := filepath.Join(repo, "godaemon")
	write := func(rel, body string) {
		path := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"a/const.txt", "b/one.txt", "b/deep/two.txt", "c/local.txt", "d/concat.txt", "e/sprintf.txt", "f/glob.txt", "g/pkg.txt", "h/partial.txt", "i/elem.txt"} {
		write(f, "x")
	}
	write("godaemon/p/consts.go", "package p\nconst pkgDir = \"../../g\"\n")
	write("godaemon/p/x_test.go", `package p
const dir = "../../a/"
func f(name string) {
	os.ReadFile(filepath.Join(dir, "const.txt"))
	os.ReadDir("../../b")
	root := filepath.Join("..", "..")
	os.ReadFile(filepath.Join(root, "c", "local.txt"))
	os.ReadFile("../.." + "/d/concat.txt")
	os.ReadFile(fmt.Sprintf("../../%s/sprintf.txt", "e"))
	filepath.Glob(filepath.Join(root, "f", "*.txt"))
	os.ReadFile(pkgDir + "/pkg.txt")
	os.ReadFile(filepath.Join(root, "h", name))
	for _, n := range []string{"../../i/elem.txt"} {
		os.ReadFile(n)
	}
}
`)
	write("godaemon/q/y_test.go", `package q
func f(name string) {
	root := filepath.Join("..", "..")
	os.ReadFile(filepath.Join(root, name))
	runtime.Caller(0)
}
func g() string { return "../.." }
`)
	refs, problems := scanRepoReads(t, godaemon, repo)
	var got []string
	for _, r := range sortedRefs(refs) {
		got = append(got, r.file)
	}
	want := "a/const.txt b/deep/two.txt b/one.txt c/local.txt d/concat.txt e/sprintf.txt f/glob.txt g/pkg.txt h/partial.txt i/elem.txt"
	if strings.Join(got, " ") != want {
		t.Errorf("refs = %v\nwant   %s", got, want)
	}
	joined := strings.Join(problems, "\n")
	if len(problems) != 3 || !strings.Contains(joined, "runtime.Caller") || strings.Count(joined, "repo root") != 2 {
		t.Errorf("problems = %q; want runtime.Caller and two unresolved repo-root reads", problems)
	}
}

func absDir(t *testing.T, rel string) string {
	t.Helper()
	abs, err := filepath.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

type ruleRow struct {
	pattern string
	parts   partSet
}

type partSet struct {
	raw  string
	full bool
	set  map[string]bool
}

func (p partSet) covers(part string) bool {
	return p.full || p.set[part]
}

func loadRules(t *testing.T, path string) []ruleRow {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []ruleRow
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) != 4 {
			t.Fatalf("%s: row %q does not have 4 fields", path, line)
		}
		rows = append(rows, ruleRow{pattern: fields[0], parts: parseParts(fields[1])})
	}
	if len(rows) == 0 {
		t.Fatalf("%s has no rules", path)
	}
	return rows
}

func parseParts(raw string) partSet {
	p := partSet{raw: raw, set: map[string]bool{}}
	switch raw {
	case "FULL":
		p.full = true
	case "-":
	default:
		for _, part := range strings.Split(raw, ",") {
			p.set[part] = true
		}
	}
	return p
}

func firstMatch(rules []ruleRow, file string) *partSet {
	for _, r := range rules {
		if globMatch(r.pattern, file) {
			p := r.parts
			return &p
		}
	}
	return nil
}

func globMatch(pattern, s string) bool {
	var re strings.Builder
	re.WriteString("^")
	for _, c := range pattern {
		switch c {
		case '*':
			re.WriteString(".*")
		case '?':
			re.WriteString(".")
		default:
			re.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	re.WriteString("$")
	return regexp.MustCompile(re.String()).MatchString(s)
}

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func sortedRefs(refs map[repoRef]bool) []repoRef {
	out := make([]repoRef, 0, len(refs))
	for r := range refs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].test != out[j].test {
			return out[i].test < out[j].test
		}
		if out[i].file != out[j].file {
			return out[i].file < out[j].file
		}
		return out[i].source < out[j].source
	})
	return out
}
