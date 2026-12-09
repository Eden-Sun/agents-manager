package db_test

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

var (
	rustFieldRe      = regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:r#)?([a-zA-Z_][a-zA-Z0-9_]*)\s*:`)
	serdeRenameRe    = regexp.MustCompile(`^rename\s*=\s*"([^"]+)"$`)
	serdeRenameSerRe = regexp.MustCompile(`serialize\s*=\s*"([^"]+)"`)
)

func splitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	inStr := false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		default:
			if c == sep && depth == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func extractSerdeAttrBodies(line string) []string {
	var out []string
	rest := line
	for {
		idx := strings.Index(rest, "serde(")
		if idx < 0 {
			break
		}
		start := idx + len("serde(")
		depth := 1
		inStr := false
		end := -1
		for i := start; i < len(rest); i++ {
			c := rest[i]
			if inStr {
				if c == '\\' && i+1 < len(rest) {
					i++
					continue
				}
				if c == '"' {
					inStr = false
				}
				continue
			}
			if c == '"' {
				inStr = true
			} else if c == '(' {
				depth++
			} else if c == ')' {
				depth--
				if depth == 0 {
					end = i
					break
				}
			}
		}
		if end < 0 {
			break
		}
		out = append(out, rest[start:end])
		rest = rest[end+1:]
	}
	return out
}

func parseSerdeFieldAttrs(line string) (skip bool, rename string) {
	for _, body := range extractSerdeAttrBodies(line) {
		for _, item := range splitTopLevel(body, ',') {
			switch {
			case item == "skip" || item == "skip_serializing":
				skip = true
			case serdeRenameRe.MatchString(item):
				rename = serdeRenameRe.FindStringSubmatch(item)[1]
			case strings.HasPrefix(item, "rename(") && strings.HasSuffix(item, ")"):
				inner := item[len("rename(") : len(item)-1]
				if m := serdeRenameSerRe.FindStringSubmatch(inner); m != nil {
					rename = m[1]
				}
			}
		}
	}
	return skip, rename
}

func extractRustStructJSONKeys(t *testing.T, src, name string) []string {
	t.Helper()
	_, after, ok := strings.Cut(src, "pub struct "+name+" {")
	if !ok {
		t.Fatalf("pub struct %s not found", name)
	}
	body, _, closed := strings.Cut(after, "\n}")
	if !closed {
		t.Fatalf("pub struct %s closing brace not found", name)
	}
	var out []string
	skip := false
	rename := ""
	for _, rawLine := range strings.Split(body, "\n") {
		line := rawLine
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#[") {
			s, r := parseSerdeFieldAttrs(line)
			if s {
				skip = true
			}
			if r != "" {
				rename = r
			}
			continue
		}
		if m := rustFieldRe.FindStringSubmatch(line); m != nil {
			if !skip {
				key := m[1]
				if rename != "" {
					key = rename
				}
				out = append(out, key)
			}
			skip = false
			rename = ""
		}
	}
	return out
}

func TestRunWireMatchesRustRunStructKeys(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("../../../crates/am-base/src/db.rs")
	if err != nil {
		t.Fatal(err)
	}
	want := extractRustStructJSONKeys(t, string(src), "Run")
	if len(want) == 0 {
		t.Fatal("extracted zero fields from Rust struct Run")
	}

	raw, err := serdejson.Marshal(db.WireRun(db.Run{}))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := serdejson.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(obj))
	for k := range obj {
		got = append(got, k)
	}

	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		wantSet := map[string]bool{}
		for _, k := range want {
			wantSet[k] = true
		}
		gotSet := map[string]bool{}
		for _, k := range got {
			gotSet[k] = true
		}
		var missing, extra []string
		for _, k := range want {
			if !gotSet[k] {
				missing = append(missing, k)
			}
		}
		for _, k := range got {
			if !wantSet[k] {
				extra = append(extra, k)
			}
		}
		t.Fatalf("db.RunWire JSON keys diverged from Rust db::Run: missing_in_go=%v extra_in_go=%v", missing, extra)
	}
}

func TestExtractRustStructJSONKeysHandlesSerdeAttrs(t *testing.T) {
	t.Parallel()
	sample := `
pub struct Demo {
    /// fake_doc_field: String,
    pub id: String,
    #[serde(rename = "renamed_key")]
    pub original: String,
    #[serde(rename(serialize = "ser_only", deserialize = "de_only"))]
    pub split_rename: String,
    #[serde(skip)]
    pub hidden_all: String,
    #[serde(default, skip_serializing)]
    pub hidden_ser: String,
    #[serde(skip_deserializing)]
    pub visible_ser: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub maybe_field: Option<String>,
    pub(crate) r#type: String,
}
`
	got := extractRustStructJSONKeys(t, sample, "Demo")
	want := []string{"id", "renamed_key", "ser_only", "visible_ser", "maybe_field", "type"}
	if !slices.Equal(got, want) {
		t.Fatalf("got=%v, want=%v", got, want)
	}
}

func TestWireRunCopiesFieldsToSnakeCaseJSON(t *testing.T) {
	t.Parallel()
	model := "claude-sonnet"
	fast := int64(1)
	r := db.Run{
		ID:                "run-1",
		BotID:             "bot-1",
		State:             "running",
		AgentStatus:       "working",
		Adopted:           1,
		RuntimeModel:      &model,
		RuntimeFast:       &fast,
		DaemonURLInjected: 1,
		StartedAt:         "2026-12-08T00:00:00.000Z",
	}
	raw, err := serdejson.Marshal(db.WireRun(r))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := serdejson.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	if obj["id"] != "run-1" || obj["bot_id"] != "bot-1" || obj["runtime_model"] != "claude-sonnet" || fmt.Sprint(obj["adopted"]) != "1" || fmt.Sprint(obj["runtime_fast"]) != "1" {
		t.Fatalf("unexpected serialized fields: %+v", obj)
	}
	if obj["pane_id"] != nil {
		t.Fatalf("expected nil pane_id, got %v", obj["pane_id"])
	}
}
