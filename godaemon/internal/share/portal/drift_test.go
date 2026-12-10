package portal

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const rustPortal = "../../../../crates/am-share/src/share/portal.rs"

func TestPortalSQLAndLimitsMatchRustVerbatim(t *testing.T) {
	raw, err := os.ReadFile(rustPortal)
	if err != nil {
		t.Fatalf("read rust source: %v", err)
	}
	src := string(raw)
	for _, q := range []string{
		`pub const VISIBLE_SQL: &str = "` + VisibleSQL + `";`,
		`"` + sqlListTpl + `"`,
		`"` + sqlCursor + `"`,
		`"` + sqlFreshTouch + `"`,
		`"` + sqlVisibleTpl + `"`,
	} {
		if !strings.Contains(src, q) {
			t.Fatalf("Rust portal.rs no longer contains:\n%s", q)
		}
	}
	for name, want := range map[string]string{
		"MAX_TEXT_CHARS": "8000", "MESSAGES_PER_MIN": "10", "MAX_ATTACHMENTS": "20",
		"MAX_STREAMS": "32", "MAX_STREAMS_PER_SHARE": "4", "MAX_TOKEN_LOOKUPS": "8",
		"STORED_NAME_MAX_BYTES": "255", "UPLOADS_PER_MIN": "40", "INBOX_MAX_FILES": "300", "UPLOAD_SLOTS": "2",
		"UPLOAD_INFLIGHT_PER_SHARE": "4", "UPLOAD_QUEUE_MAX": "64", "ULID_PREFIX_BYTES": "27",
	} {
		re := regexp.MustCompile(`const ` + name + `: usize = ([0-9_]+);`)
		m := re.FindStringSubmatch(src)
		if m == nil || strings.ReplaceAll(m[1], "_", "") != want {
			t.Fatalf("%s drifted: %v", name, m)
		}
	}
	for _, lit := range []string{`"` + SharePrefix + `"`, `"` + AttachMark + `"`, `"` + InlineImageCSP + `"`, `"` + cspFrameDeny + `"`, `"` + cspFrameEmbed + `"`} {
		if !strings.Contains(src, lit) {
			t.Fatalf("literal drifted: %s", lit)
		}
	}
	cspRe := regexp.MustCompile(`(?s)const CSP: &str = "(.*?)";`)
	m := cspRe.FindStringSubmatch(src)
	if m == nil || regexp.MustCompile(`\\\n\s*`).ReplaceAllString(m[1], "") != CSP {
		t.Fatalf("CSP drifted: %v", m)
	}
}
