package contract

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const rustRoutesFloor = 279

var (
	rustCallScan   = regexp.MustCompile(`\.(?:merge|nest|route_service|on)\(`)
	rustChainMerge = regexp.MustCompile(`^\.merge\(\s*(?:axum::routing::)?(?:get|post|put|patch|delete)\(`)
	rustKnownCall  = regexp.MustCompile(`^(?:\.merge\(\s*crate::[a-z_][a-z0-9_:]*::routes\(|\.nest\(\s*"/api",\s*api\s*\))`)
)

func rustMethods(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("testdata/rust_routes.txt")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			keys[line] = true
		}
	}
	if len(keys) < rustRoutesFloor {
		t.Fatalf("fixture has %d routes, want at least %d", len(keys), rustRoutesFloor)
	}
	return keys
}

func rustUnsupportedCall(body string, spans [][2]int, moduleMergeEnd int) string {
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
		} else if at >= moduleMergeEnd && strings.HasPrefix(rest, ".merge(") {
			ok = false
		}
		if !ok {
			return rest[:min(len(rest), 80)]
		}
	}
	return ""
}

func TestRustRouteParserRejectsAnOuterModuleMerge(t *testing.T) {
	const merge = ".merge(crate::example::routes())"
	const api = "let api = Router::new()" + merge + ";\n"
	const outer = "let router = Router::new()" + `.nest("/api", api)`
	if call := rustUnsupportedCall(api+outer+";", nil, len(api)); call != "" {
		t.Fatalf("supported calls were rejected: %q", call)
	}
	if call := rustUnsupportedCall(api+outer+merge+";", nil, len(api)); !strings.HasPrefix(call, merge) {
		t.Fatalf("outer module merge was not rejected: %q", call)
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
