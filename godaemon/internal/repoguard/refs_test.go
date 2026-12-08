package repoguard_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	godaemonRel = "../.."
	repoRel     = "../../.."
	rulesRel    = "scripts/ci-rules.tsv"
)

type repoRef struct {
	test string
	file string
}

func TestEveryRepoFileReadByGoTestsTriggersGoCI(t *testing.T) {
	godaemon, repo := absDir(t, godaemonRel), absDir(t, repoRel)
	rules := loadRules(t, filepath.Join(repo, rulesRel))
	refs := repoFileReferences(t, godaemon, repo)
	if len(refs) == 0 {
		t.Fatal("no repo file references found in godaemon tests; the scanner is broken or the tests stopped reading the repo")
	}
	var bad []string
	for _, ref := range sortedRefs(refs) {
		parts := firstMatch(rules, ref.file)
		if parts == nil {
			bad = append(bad, ref.test+" reads "+ref.file+": no rule in "+rulesRel+" matches it")
			continue
		}
		if !parts.covers("go") {
			bad = append(bad, ref.test+" reads "+ref.file+": its first rule in "+rulesRel+" runs ["+parts.raw+"], not go; a change to it would skip the Go tests")
		}
	}
	if len(bad) > 0 {
		t.Fatalf("Go tests read repo files whose CI rule does not trigger go (add or fix the row in %s):\n%s", rulesRel, strings.Join(bad, "\n"))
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

func repoFileReferences(t *testing.T, godaemon, repo string) map[repoRef]bool {
	t.Helper()
	refs := map[repoRef]bool{}
	self, err := filepath.Abs("refs_test.go")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(godaemon, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") || path == self {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		for _, rel := range pathLiterals(f) {
			abs := filepath.Join(dir, rel)
			if !within(abs, repo) || within(abs, godaemon) {
				continue
			}
			fi, err := os.Stat(abs)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			r, err := filepath.Rel(repo, abs)
			if err != nil {
				return err
			}
			test, err := filepath.Rel(repo, path)
			if err != nil {
				return err
			}
			refs[repoRef{test: filepath.ToSlash(test), file: filepath.ToSlash(r)}] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

func pathLiterals(f *ast.File) []string {
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if joined, ok := joinedConstants(x); ok {
				out = append(out, joined)
			}
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(x.Value)
			if err == nil && strings.HasPrefix(s, "../") {
				out = append(out, s)
			}
		}
		return true
	})
	return out
}

func joinedConstants(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Join" {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || (pkg.Name != "filepath" && pkg.Name != "path") {
		return "", false
	}
	parts := make([]string, 0, len(call.Args))
	for _, a := range call.Args {
		lit, ok := a.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return "", false
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 || parts[0] != ".." {
		return "", false
	}
	return filepath.Join(parts...), true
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
		return out[i].file < out[j].file
	})
	return out
}
