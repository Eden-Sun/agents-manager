package contract

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c1"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c2"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c4"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c6"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c7"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/drafts"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/ledger"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/lineage"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/misc"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/outbox"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/prefs"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/projects"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/readmarks"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/rewind"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/schedules"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/herdrupdatecheck"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/hook"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/releasetriagecheck"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/remotecargo"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/cmd/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/server"
)

const daemonDir = "../cmd/agents-managerd-go"

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

func routeKey(method, path string) string {
	return method + " " + wildcard.ReplaceAllString(path, "{}")
}

func goOwnedRoutes() map[string]bool {
	owned := map[string]bool{}
	for _, p := range routes.Patterns() {
		method, path, _ := strings.Cut(p, " ")
		owned[routeKey(method, path)] = true
	}
	return owned
}

func daemonImports(t *testing.T, dir string, wantName string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		if parsed.Name.Name != wantName {
			continue
		}
		for _, imp := range parsed.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if strings.Contains(path, "/godaemon/internal/") {
				out = append(out, path)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestP3ContractLinksEveryRoutePackageOfTheGoDaemon(t *testing.T) {
	src, err := os.ReadFile("p3_routes_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range daemonImports(t, daemonDir, "main") {
		if !strings.Contains(path, "/internal/api/") && !strings.Contains(path, "/internal/cmd/") && !strings.Contains(path, "/internal/runners/") && !strings.HasSuffix(path, "/internal/server") {
			continue
		}
		if !strings.Contains(string(src), "_ "+strconv.Quote(path)) {
			t.Errorf("cmd/agents-managerd-go links %s but the P3 matrix does not, so its routes would be counted as pending", path)
		}
	}
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, `_ "`) {
			continue
		}
		path, _ := strconv.Unquote(strings.TrimPrefix(line, "_ "))
		if !slices.Contains(daemonImports(t, daemonDir, "main"), path) {
			t.Errorf("the P3 matrix links %s but cmd/agents-managerd-go does not", path)
		}
	}
}
