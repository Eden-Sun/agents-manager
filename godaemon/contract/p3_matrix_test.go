package contract

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const (
	pendingDir    = "fixtures/p3_pending"
	pendingHeader = "method\tpath\tticket\tnote"
)

var ticketShape = regexp.MustCompile(`^(P3-[0-9a-z-]+ #[0-9]+|unassigned|go-404|go-webui)$`)

var pendingWithoutRustOnly = map[string]bool{"GET /": true, "GET /ws": true, "POST /internal/emit": true}

type pendingRoute struct{ ticket, file string }

func readPending(dir string) (map[string]pendingRoute, error) {
	if _, err := os.Lstat(dir + ".tsv"); err == nil {
		return nil, fmt.Errorf("%s.tsv was split by domain: move its rows into %s/<domain>.tsv and delete it", dir, dir)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.tsv"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s holds no .tsv file", dir)
	}
	out := map[string]pendingRoute{}
	var problems []error
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
		if lines[0] != pendingHeader {
			problems = append(problems, fmt.Errorf("%s line 1: want the header %q, got %q", file, pendingHeader, lines[0]))
		}
		for i, line := range lines[1:] {
			f := strings.Split(line, "\t")
			if len(f) != 4 {
				problems = append(problems, fmt.Errorf("%s line %d: want 4 tab-separated fields, got %q", file, i+2, line))
				continue
			}
			key := f[0] + " " + f[1]
			if first, dup := out[key]; dup {
				problems = append(problems, fmt.Errorf("%s is listed twice, in %s and %s", key, first.file, file))
				continue
			}
			if !ticketShape.MatchString(f[2]) {
				problems = append(problems, fmt.Errorf("%s: %s has ticket %q; use \"P3-xx #n\", unassigned, go-404 or go-webui", file, key, f[2]))
			}
			if f[2] == "unassigned" && strings.TrimSpace(f[3]) == "" {
				problems = append(problems, fmt.Errorf("%s: unassigned %s needs a note saying where the logic lives", file, key))
			}
			out[key] = pendingRoute{ticket: f[2], file: file}
		}
	}
	return out, errors.Join(problems...)
}

func loadPending(t *testing.T) map[string]pendingRoute {
	t.Helper()
	out, err := readPending(pendingDir)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadPendingMergesTheDomainFilesAndRefusesBadOnes(t *testing.T) {
	const a, b = "GET\t/a\tP3-1 #1\t\n", "GET\t/b\tP3-2 #2\tx\n"
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"merged":             {map[string]string{"p/x.tsv": pendingHeader + "\n" + a, "p/y.tsv": pendingHeader + "\n" + b, "p/z.tsv": pendingHeader + "\n"}, ""},
		"same file twice":    {map[string]string{"p/x.tsv": pendingHeader + "\n" + a + a}, "GET /a is listed twice"},
		"two files":          {map[string]string{"p/x.tsv": pendingHeader + "\n" + a, "p/y.tsv": pendingHeader + "\n" + b + a}, "GET /a is listed twice"},
		"no header":          {map[string]string{"p/x.tsv": a + b}, "want the header"},
		"no file":            {map[string]string{"p/x.txt": a}, "holds no .tsv"},
		"old file came back": {map[string]string{"p/x.tsv": pendingHeader + "\n" + a, "p.tsv": pendingHeader + "\n" + b}, "was split by domain"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "p"), 0o755); err != nil {
				t.Fatal(err)
			}
			for file, body := range tc.files {
				if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readPending(filepath.Join(root, "p"))
			if tc.want == "" {
				if err != nil || len(got) != 2 || got["GET /a"].ticket != "P3-1 #1" || got["GET /b"].ticket != "P3-2 #2" {
					t.Fatalf("got %v, %v", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error with %q, got %v", tc.want, err)
			}
		})
	}
}

func botRows(t *testing.T) []Case {
	t.Helper()
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var out []Case
	for _, c := range cases {
		if c.Principal == "bot" {
			out = append(out, c)
		}
	}
	return out
}

func goServesPath(owned map[string]bool, c Case) bool {
	path := strings.SplitN(routeKey(c.Method, c.Path), " ", 2)[1]
	for k := range owned {
		if strings.SplitN(k, " ", 2)[1] == path {
			return true
		}
	}
	return false
}

func answers405(owned, rust map[string]bool, c Case) bool {
	return !rust[routeKey(c.Method, c.Path)] && goServesPath(owned, c)
}

func TestP3PendingListCoversEveryUnportedRoute(t *testing.T) {
	pending := loadPending(t)
	owned := goOwnedRoutes()
	rust := rustMethods(t)
	listed := map[string]bool{}
	tickets := map[string]int{}
	ported, pendingRows, shared, apiRows := 0, 0, 0, 0
	for _, c := range botRows(t) {
		key := c.Method + " " + c.Path
		listed[key] = true
		p, isPending := pending[key]
		if owned[routeKey(c.Method, c.Path)] {
			ported++
			if isPending {
				t.Errorf("%s is served by Go now; drop it from %s", key, p.file)
			}
			continue
		}
		if c.Path == "/api" {
			apiRows++
			if isPending {
				t.Errorf("%s: /api is a 404 on both sides, so it must not be listed in %s", key, p.file)
			}
			continue
		}
		if answers405(owned, rust, c) {
			shared++
			if isPending {
				t.Errorf("%s: the shared layer answers 405 for it, so drop it from %s", key, p.file)
			}
			if deps.RustOnlyRoute(c.Method, c.Path) {
				t.Errorf("%s: Rust has no %s on this path and Go serves the path, so the shared layer must answer 405; deps.RustOnlyRoute forwards it instead", key, c.Method)
			}
			continue
		}
		if !isPending {
			t.Errorf("%s is not served by Go and not in %s/; list it in its domain's file with the ticket that ports it", key, pendingDir)
			continue
		}
		pendingRows++
		tickets[p.ticket]++
		if !pendingWithoutRustOnly[key] && goServesPath(owned, c) && !deps.RustOnlyRoute(c.Method, c.Path) {
			t.Errorf("%s is listed in %s and Go serves its path with another method: deps.RustOnlyRoute must forward %s to Rust, or the shared layer answers 405 instead", key, p.file, key)
		}
		switch p.ticket {
		case "go-404":
			if !strings.HasPrefix(c.Path, "/internal/") {
				t.Errorf("%s is marked go-404 but is not under /internal/", key)
			}
		case "go-webui":
			if key != "GET /" {
				t.Errorf("%s is marked go-webui but only GET / is the embedded UI", key)
			}
		}
	}
	for key, p := range pending {
		if !listed[key] {
			t.Errorf("%s lists %s, which is not in the scope matrix", p.file, key)
		}
	}
	names := make([]string, 0, len(tickets))
	for name := range tickets {
		names = append(names, name)
	}
	sort.Strings(names)
	summary := make([]string, 0, len(names))
	for _, name := range names {
		summary = append(summary, fmt.Sprintf("%s=%d", name, tickets[name]))
	}
	t.Logf("%d routes: Go %d, pending %d (%s) [shared 405 %d, /api 404 %d]", len(listed), ported, pendingRows, strings.Join(summary, ", "), shared, apiRows)
}

func TestP3SharePortalSSEIsStillPending(t *testing.T) {
	for _, p := range routes.Patterns() {
		if strings.Contains(p, " /s/") {
			t.Errorf("Go now serves %s: add the share portal (GET /s/{token}/api/events SSE) to the P3 matrix before wiring it", p)
		}
	}
}

func TestP3GroupsComeFromTheRouteRegistry(t *testing.T) {
	groups := deps.RegisteredGroups()
	for _, want := range []string{"lineage", "drafts", "prefs", "readmarks", "ledger", "outbox", "misc", "rewind", "schedules"} {
		if !slices.Contains(groups, want) {
			t.Errorf("registered groups %v lack %s", groups, want)
		}
	}
	src, err := os.ReadFile("p3_matrix_linux_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "var p3Groups = deps.RegisteredGroups()") {
		t.Error("the P3 matrix must enable every registered group, not a hand-written list")
	}
}

func TestRustRoutesAreInTheScopeMatrix(t *testing.T) {
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	inMatrix := map[string]bool{}
	for _, c := range cases {
		inMatrix[routeKey(c.Method, c.Path)] = true
	}
	var missing []string
	for key := range rustMethods(t) {
		if !inMatrix[key] {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	for _, key := range missing {
		t.Errorf("Rust serves %s but scope_matrix.json has no row for it", key)
	}
}

func TestGoRoutesAreInRust(t *testing.T) {
	rust := rustMethods(t)
	goOnly := map[string]bool{}
	for p := range goOnlyRoutes {
		method, path, _ := strings.Cut(p, " ")
		goOnly[routeKey(method, path)] = true
	}
	var extra []string
	for key := range goOwnedRoutes() {
		if key != "GET /healthz" && !goOnly[key] && !rust[key] {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	for _, key := range extra {
		t.Errorf("Go registers %s but the Rust parser found no such route: the parser missed it, or Go serves a route Rust does not have", key)
	}
}
