package contract

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	rustSrcDir      = "../../daemon/src"
	rustRoutesFloor = 280
)

var (
	rustModuleMerge = regexp.MustCompile(`\.merge\(\s*crate::([a-z_][a-z0-9_:]*)::routes\(`)
	rustMethodCall  = regexp.MustCompile(`(?:^|[\s.(:])(get|post|put|patch|delete)\s*\(`)
	rustMethodName  = map[string]string{"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH", "delete": "DELETE"}
	rustCallScan    = regexp.MustCompile(`\.(?:merge|nest|route_service|on)\(`)
	rustChainMerge  = regexp.MustCompile(`^\.merge\(\s*(?:axum::routing::)?(?:get|post|put|patch|delete)\(`)
	rustKnownCall   = regexp.MustCompile(`^(?:\.merge\(\s*crate::[a-z_][a-z0-9_:]*::routes\(|\.nest\(\s*"/api",\s*api\s*\))`)
)

type rustRoute struct {
	at      int
	path    string
	methods []string
}

func rustMethods(t *testing.T) map[string]bool {
	t.Helper()
	file := filepath.Join(rustSrcDir, "api.rs")
	body := rustFnBody(t, rustCleaned(t, file), "pub fn router(")
	api := strings.Index(body, "let api = Router::new()")
	outer := strings.Index(body, "let router = Router::new()")
	if api < 0 || outer < api {
		t.Fatal("daemon/src/api.rs no longer has the api and router sections in that order; update rustMethods")
	}
	keys := map[string]bool{}
	routes, spans := rustRoutesIn(t, body)
	rustCheckCalls(t, file, body, spans, api, outer)
	for _, r := range routes {
		switch {
		case r.at < api:
			t.Fatalf("a route at offset %d sits before the api section: %s", r.at, r.path)
		case r.at < outer:
			addRustRoute(keys, "/api", r)
		default:
			addRustRoute(keys, "", r)
		}
	}
	section := body[api:outer]
	for _, m := range rustModuleMerge.FindAllStringSubmatch(section, -1) {
		rustModuleRoutes(t, m[1], "/api", keys)
	}
	if len(keys) < rustRoutesFloor {
		t.Fatalf("parsed %d Rust routes, want at least %d: the parser missed some", len(keys), rustRoutesFloor)
	}
	return keys
}

func rustModuleRoutes(t *testing.T, module, prefix string, keys map[string]bool) {
	t.Helper()
	file := filepath.Join(rustSrcDir, filepath.FromSlash(strings.ReplaceAll(module, "::", "/"))+".rs")
	body := rustFnBody(t, rustCleaned(t, file), "pub fn routes(")
	routes, spans := rustRoutesIn(t, body)
	rustCheckCalls(t, file, body, spans, 0, len(body))
	for _, r := range routes {
		addRustRoute(keys, prefix, r)
	}
	for _, m := range rustModuleMerge.FindAllStringSubmatch(body, -1) {
		rustModuleRoutes(t, m[1], prefix, keys)
	}
}

func addRustRoute(keys map[string]bool, prefix string, r rustRoute) {
	for _, m := range r.methods {
		keys[routeKey(m, prefix+r.path)] = true
	}
}

func rustCheckCalls(t *testing.T, file, body string, spans [][2]int, start, end int) {
	t.Helper()
	if call := rustUnknownCall(body, spans, start, end); call != "" {
		t.Fatalf("%s: %q is a call the Rust route parser does not understand; teach rustRoutesIn about it or extend rustCheckCalls", file, call)
	}
}

func rustUnknownCall(body string, spans [][2]int, start, end int) string {
	masked := rustMaskStrings(body)
	for _, loc := range rustCallScan.FindAllStringIndex(masked, -1) {
		at := loc[0]
		rest := body[at:]
		inRoute := false
		for _, s := range spans {
			if at > s[0] && at < s[1] {
				inRoute = true
				break
			}
		}
		ok := rustKnownCall.MatchString(rest)
		if inRoute {
			ok = rustChainMerge.MatchString(rest)
		} else if strings.HasPrefix(rest, ".merge(") && (at < start || at >= end) {
			ok = false
		}
		if !ok {
			return rest[:min(len(rest), 80)]
		}
	}
	return ""
}

func TestRustModuleMergesAreAcceptedOnlyWhereTheParserExpandsThem(t *testing.T) {
	const inner = `let api = Router::new().merge(crate::inner::routes());`
	const outer = `let router = Router::new().nest("/api", api).route("/health", get(status).merge(post(check)))`
	const extra = `.merge(crate::outer::routes())`
	for _, suffix := range []string{"", extra} {
		body := inner + outer + suffix
		_, spans := rustRoutesIn(t, body)
		if got := rustUnknownCall(body, spans, 0, len(inner)); got != suffix {
			t.Fatalf("unparsed call = %q, want %q", got, suffix)
		}
	}
}

func rustMaskStrings(src string) string {
	b := []byte(src)
	for i := 0; i < len(b); {
		switch {
		case b[i] == '"':
			end := rustStringEnd(src, i)
			for j := i + 1; j < end-1; j++ {
				b[j] = ' '
			}
			i = end
		case b[i] == '\'' && rustCharLen(src, i) > 0:
			i += rustCharLen(src, i)
		default:
			i++
		}
	}
	return string(b)
}

func rustCleaned(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return stripRustComments(string(raw))
}

func rustFnBody(t *testing.T, src, sig string) string {
	t.Helper()
	at := strings.Index(src, sig)
	if at < 0 {
		t.Fatalf("%s not found; update rustMethods", sig)
	}
	open := strings.IndexByte(src[at:], '{')
	if open < 0 {
		t.Fatalf("%s has no body", sig)
	}
	open += at
	end := rustClose(src, open)
	if end < 0 {
		t.Fatalf("braces after %s do not balance", sig)
	}
	return src[open : end+1]
}

func rustRoutesIn(t *testing.T, body string) ([]rustRoute, [][2]int) {
	t.Helper()
	var out []rustRoute
	var spans [][2]int
	for at := 0; ; {
		i := strings.Index(body[at:], ".route(")
		if i < 0 {
			return out, spans
		}
		start := at + i
		open := start + len(".route")
		end := rustClose(body, open)
		if end < 0 {
			t.Fatal("a .route( call does not close")
		}
		spans = append(spans, [2]int{open, end})
		args := strings.TrimLeft(body[open+1:end], " \t\r\n")
		if !strings.HasPrefix(args, `"`) {
			t.Fatalf("a .route( path is not a string literal: %.60q", args)
		}
		pe := rustStringEnd(args, 0)
		path := args[1 : pe-1]
		comma := strings.IndexByte(args[pe:], ',')
		if comma < 0 {
			t.Fatalf("route %s has no handler", path)
		}
		var methods []string
		for _, m := range rustMethodCall.FindAllStringSubmatch(args[pe+comma+1:], -1) {
			methods = append(methods, rustMethodName[m[1]])
		}
		if len(methods) == 0 {
			t.Fatalf("route %s has no get, post, put, patch or delete handler", path)
		}
		out = append(out, rustRoute{at: start, path: path, methods: methods})
		at = end + 1
	}
}

func stripRustComments(src string) string {
	var b strings.Builder
	for i := 0; i < len(src); {
		switch {
		case src[i] == '"':
			end := rustStringEnd(src, i)
			b.WriteString(src[i:end])
			i = end
		case src[i] == '\'' && rustCharLen(src, i) > 0:
			n := rustCharLen(src, i)
			b.WriteString(src[i : i+n])
			i += n
		case strings.HasPrefix(src[i:], "//"):
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case strings.HasPrefix(src[i:], "/*"):
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				i = len(src)
			} else {
				i += 2 + end + 2
			}
		default:
			b.WriteByte(src[i])
			i++
		}
	}
	return b.String()
}

func rustStringEnd(src string, i int) int {
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(src)
}

func rustCharLen(src string, i int) int {
	if i+2 < len(src) && src[i+1] == '\\' {
		for j := i + 3; j < len(src); j++ {
			if src[j] == '\'' {
				return j - i + 1
			}
		}
		return 0
	}
	if i+2 < len(src) && src[i+2] == '\'' {
		return 3
	}
	return 0
}

func rustClose(src string, open int) int {
	depth := 0
	for i := open; i < len(src); i++ {
		c := src[i]
		switch {
		case c == '"':
			i = rustStringEnd(src, i) - 1
		case c == '\'' && rustCharLen(src, i) > 0:
			i += rustCharLen(src, i) - 1
		case c == '(' || c == '{' || c == '[':
			depth++
		case c == ')' || c == '}' || c == ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}
