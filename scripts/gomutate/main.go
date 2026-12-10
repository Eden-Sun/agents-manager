package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type mutant struct {
	File   string
	Line   int
	Op     string
	Start  int
	End    int
	Before string
	After  string
}

type result struct {
	m      mutant
	status string
	detail string
}

var sqlWord = regexp.MustCompile(`\b(SELECT|INSERT|UPDATE|DELETE|CREATE|ALTER|DROP|PRAGMA|WITH|VALUES|WHERE|FROM)\b`)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr *os.File) int {
	fs := flag.NewFlagSet("gomutate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	timeout := fs.Duration("timeout", 60*time.Second, "")
	budget := fs.Duration("budget", 20*time.Minute, "")
	jobs := fs.Int("jobs", 2, "")
	sql := fs.Bool("sql", false, "")
	race := fs.Bool("race", false, "")
	list := fs.Bool("list", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var files []string
	ranges := map[string][][2]int{}
	for _, a := range fs.Args() {
		f, spec, has := strings.Cut(a, "@")
		files = append(files, f)
		if !has {
			continue
		}
		for _, r := range strings.Split(spec, ",") {
			lo, hi, _ := strings.Cut(r, "-")
			x, err1 := strconv.Atoi(lo)
			y, err2 := strconv.Atoi(hi)
			if err1 != nil || err2 != nil {
				fmt.Fprintln(stderr, "gomutate: 行範圍格式錯誤：", a)
				return 2
			}
			ranges[f] = append(ranges[f], [2]int{x, y})
		}
	}
	if len(files) == 0 {
		fmt.Fprintln(stderr, "gomutate: 沒有要變異的檔案")
		return 2
	}
	var all []mutant
	for _, f := range files {
		ms, err := mutantsFor(f, *sql)
		if err != nil {
			fmt.Fprintln(stderr, "gomutate:", err)
			return 2
		}
		for _, m := range ms {
			if inRanges(ranges[f], m.Line) {
				all = append(all, m)
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return opRank[all[i].Op] < opRank[all[j].Op] })
	if *list {
		for _, m := range all {
			fmt.Fprintf(stdout, "%s:%d: %s: %s → %s\n", m.File, m.Line, m.Op, oneLine(m.Before), oneLine(m.After))
		}
		return 0
	}
	deadline := time.Now().Add(*budget)
	pkgs := map[string]bool{}
	for _, f := range files {
		pkgs[pkgOf(f)] = true
	}
	for p := range pkgs {
		out, err := goTest(context.Background(), p, "", *timeout*5, *race)
		if err != nil {
			fmt.Fprintf(stderr, "gomutate: 未變異時 %s 的測試就失敗，無法判定：\n%s\n", p, tail(out))
			return 2
		}
	}
	tmp, err := os.MkdirTemp("", "gomutate-")
	if err != nil {
		fmt.Fprintln(stderr, "gomutate:", err)
		return 2
	}
	defer os.RemoveAll(tmp)
	results := runAll(all, tmp, *jobs, *timeout, *race, deadline)
	return report(stdout, all, results)
}

var opRank = map[string]int{
	"刪除 return 前的 if 守門": 0,
	"條件反轉":               1,
	"比較運算子":              2,
	"邊界":                 3,
	"布林常數":               4,
	"字串常數":               5,
	"邊界 +1":              6,
	"邊界 -1":              6,
}

func inRanges(rs [][2]int, line int) bool {
	if rs == nil {
		return true
	}
	for _, r := range rs {
		if line >= r[0] && line <= r[1] {
			return true
		}
	}
	return false
}

func pkgOf(file string) string {
	d := filepath.Dir(file)
	if !strings.HasPrefix(d, ".") && !filepath.IsAbs(d) {
		d = "./" + d
	}
	return d
}

func mutantsFor(path string, sql bool) ([]mutant, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	text := func(n ast.Node) string { return string(src[off(n.Pos()):off(n.End())]) }
	var ms []mutant
	add := func(n ast.Node, op string, start, end int, after string) {
		ms = append(ms, mutant{File: path, Line: fset.Position(n.Pos()).Line, Op: op, Start: start, End: end, Before: string(src[start:end]), After: after})
	}
	skip := map[ast.Node]bool{}
	for _, imp := range f.Imports {
		skip[imp.Path] = true
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Field:
			if x.Tag != nil {
				skip[x.Tag] = true
			}
		case *ast.ArrayType:
			if x.Len != nil {
				skip[x.Len] = true
			}
		case *ast.GenDecl:
			if x.Tok == token.CONST {
				ast.Inspect(x, func(c ast.Node) bool {
					if lit, ok := c.(*ast.BasicLit); ok && lit.Kind == token.INT {
						skip[lit] = true
					}
					return true
				})
			}
		case *ast.IfStmt:
			add(x.Cond, "條件反轉", off(x.Cond.Pos()), off(x.Cond.End()), "!("+text(x.Cond)+")")
			if x.Else == nil && endsInReturn(x.Body) {
				add(x, "刪除 return 前的 if 守門", off(x.Cond.Pos()), off(x.Cond.End()), "false")
			}
		case *ast.ForStmt:
			if x.Cond != nil {
				add(x.Cond, "條件反轉", off(x.Cond.Pos()), off(x.Cond.End()), "!("+text(x.Cond)+")")
			}
		case *ast.BinaryExpr:
			p := off(x.OpPos)
			q := p + len(x.Op.String())
			for _, alt := range binaryAlts[x.Op] {
				add(x, alt.op, p, q, alt.to)
			}
		case *ast.Ident:
			if x.Name == "true" || x.Name == "false" {
				to := "false"
				if x.Name == "false" {
					to = "true"
				}
				add(x, "布林常數", off(x.Pos()), off(x.End()), to)
			}
		case *ast.BasicLit:
			if skip[x] {
				return true
			}
			switch x.Kind {
			case token.INT:
				v, err := strconv.ParseInt(x.Value, 0, 64)
				if err != nil {
					return true
				}
				add(x, "邊界 +1", off(x.Pos()), off(x.End()), strconv.FormatInt(v+1, 10))
				add(x, "邊界 -1", off(x.Pos()), off(x.End()), strconv.FormatInt(v-1, 10))
			case token.STRING:
				s, err := strconv.Unquote(x.Value)
				if err != nil {
					return true
				}
				if !sql && sqlWord.MatchString(s) {
					return true
				}
				to := `""`
				if s == "" {
					to = `"__mutated__"`
				}
				add(x, "字串常數", off(x.Pos()), off(x.End()), to)
			}
		}
		return true
	})
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].Start < ms[j].Start })
	return ms, nil
}

type alt struct{ op, to string }

var binaryAlts = map[token.Token][]alt{
	token.LSS:  {{"邊界", "<="}, {"比較運算子", ">="}},
	token.LEQ:  {{"邊界", "<"}, {"比較運算子", ">"}},
	token.GTR:  {{"邊界", ">="}, {"比較運算子", "<="}},
	token.GEQ:  {{"邊界", ">"}, {"比較運算子", "<"}},
	token.EQL:  {{"比較運算子", "!="}},
	token.NEQ:  {{"比較運算子", "=="}},
	token.LAND: {{"比較運算子", "||"}},
	token.LOR:  {{"比較運算子", "&&"}},
}

func endsInReturn(b *ast.BlockStmt) bool {
	if b == nil || len(b.List) == 0 {
		return false
	}
	switch b.List[len(b.List)-1].(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	}
	return false
}

func runAll(all []mutant, tmp string, jobs int, timeout time.Duration, race bool, deadline time.Time) []*result {
	if jobs < 1 {
		jobs = 1
	}
	results := make([]*result, len(all))
	srcCache := map[string][]byte{}
	var mu sync.Mutex
	next := 0
	var wg sync.WaitGroup
	for w := 0; w < jobs; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for {
				mu.Lock()
				if next >= len(all) || time.Now().After(deadline) {
					mu.Unlock()
					return
				}
				i := next
				next++
				src, ok := srcCache[all[i].File]
				if !ok {
					src, _ = os.ReadFile(all[i].File)
					srcCache[all[i].File] = src
				}
				mu.Unlock()
				results[i] = runOne(all[i], src, filepath.Join(tmp, strconv.Itoa(w)), timeout, race, deadline)
			}
		}(w)
	}
	wg.Wait()
	return results
}

func runOne(m mutant, src []byte, dir string, timeout time.Duration, race bool, deadline time.Time) *result {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return &result{m: m, status: "error", detail: err.Error()}
	}
	var b bytes.Buffer
	b.Write(src[:m.Start])
	b.WriteString(m.After)
	b.Write(src[m.End:])
	abs, _ := filepath.Abs(m.File)
	mutated := filepath.Join(dir, filepath.Base(m.File))
	overlay := filepath.Join(dir, "overlay.json")
	raw, _ := json.Marshal(map[string]map[string]string{"Replace": {abs: mutated}})
	if err := os.WriteFile(mutated, b.Bytes(), 0o644); err != nil {
		return &result{m: m, status: "error", detail: err.Error()}
	}
	if err := os.WriteFile(overlay, raw, 0o644); err != nil {
		return &result{m: m, status: "error", detail: err.Error()}
	}
	limit := timeout
	if left := time.Until(deadline); left < limit {
		limit = left
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit+10*time.Second)
	defer cancel()
	out, err := goTest(ctx, pkgOf(m.File), overlay, limit, race)
	switch {
	case err == nil:
		return &result{m: m, status: "survived"}
	case strings.Contains(out, "[build failed]") || strings.Contains(out, "[setup failed]"):
		return &result{m: m, status: "unviable"}
	case ctx.Err() != nil || strings.Contains(out, "panic: test timed out"):
		if time.Now().After(deadline) {
			return nil
		}
		return &result{m: m, status: "killed", detail: "timeout"}
	default:
		return &result{m: m, status: "killed"}
	}
}

func goTest(ctx context.Context, pkg, overlay string, timeout time.Duration, race bool) (string, error) {
	args := []string{"test", "-count=1", "-failfast", "-timeout", timeout.String()}
	if race {
		args = append(args, "-race")
	}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	args = append(args, pkg)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return string(out), err
}

func tail(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > 30 {
		lines = lines[len(lines)-30:]
	}
	return strings.Join(lines, "\n")
}

func report(w *os.File, all []mutant, results []*result) int {
	var killed, survived, unviable, errs, skipped int
	var lines []string
	for i, r := range results {
		if r == nil {
			skipped++
			continue
		}
		switch r.status {
		case "killed":
			killed++
		case "unviable":
			unviable++
		case "error":
			errs++
			fmt.Fprintf(w, "ERROR %s:%d: %s: %s\n", all[i].File, all[i].Line, all[i].Op, r.detail)
		case "survived":
			survived++
			lines = append(lines, fmt.Sprintf("SURVIVED %s:%06d: %s: %s → %s", r.m.File, r.m.Line, r.m.Op, oneLine(r.m.Before), oneLine(r.m.After)))
		}
	}
	sort.Strings(lines)
	for _, l := range lines {
		file, rest, _ := strings.Cut(strings.TrimPrefix(l, "SURVIVED "), ":")
		num, rest, _ := strings.Cut(rest, ":")
		n, _ := strconv.Atoi(num)
		fmt.Fprintf(w, "SURVIVED %s:%d:%s\n", file, n, rest)
	}
	judged := killed + survived
	rate := 0.0
	if judged > 0 {
		rate = float64(survived) * 100 / float64(judged)
	}
	fmt.Fprintf(w, "gomutate: 變異 %d 個：殺掉 %d、存活 %d、編不過 %d、錯誤 %d、超過總時間未跑 %d；存活率 %.1f%%\n", len(all), killed, survived, unviable, errs, skipped, rate)
	switch {
	case survived > 0:
		return 1
	case errs > 0:
		return 2
	case skipped > 0:
		fmt.Fprintln(w, "gomutate: 總時間用完，還有變異沒跑，結果不完整")
		return 4
	}
	return 0
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:117] + "..."
	}
	return s
}
