package hookrecv

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

func rustSource(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func literalAfter(t *testing.T, src, marker string) string {
	t.Helper()
	at := strings.Index(src, marker)
	if at < 0 {
		t.Fatalf("marker %q not found in the Rust source", marker)
	}
	i := at + len(marker)
	i += strings.IndexByte(src[i:], '"')
	var out strings.Builder
	for i++; src[i] != '"'; i++ {
		if src[i] != '\\' {
			out.WriteByte(src[i])
			continue
		}
		i++
		switch src[i] {
		case '\n':
			for strings.IndexByte(" \t\r\n", src[i+1]) >= 0 {
				i++
			}
		case 'n':
			out.WriteByte('\n')
		case '"', '\\':
			out.WriteByte(src[i])
		default:
			t.Fatalf("unhandled escape \\%c after %q", src[i], marker)
		}
	}
	return out.String()
}

func expand(format string, values map[string]string) string {
	pairs := []string{"{{", "{", "}}", "}"}
	for name, value := range values {
		pairs = append(pairs, "{"+name+"}", value)
	}
	return strings.NewReplacer(pairs...).Replace(format)
}

func TestSpoolScriptsMatchTheRustSource(t *testing.T) {
	src := rustSource(t, "../../../../crates/am-lifecycle/src/hookrecv.rs")
	const root = ".config/agents-manager"
	values := map[string]string{
		"dir":    `"$HOME/` + root + `/bots/"'botX'`,
		"root":   root,
		"marker": literalAfter(t, src, "const STATUS_MARKER: &str = "),
		"stuck":  literalAfter(t, src, "const FOLD_STUCK_MARKER: &str = "),
	}
	claim, err := ClaimScript("botX", root)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := AckScript("botX", root)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, marker, got string }{
		{"claim", "fn claim_script(bot_id: &str, root: &str) -> Result<String> {\n    let dir = bots_dir(bot_id, root)?;\n    Ok(format!(", claim},
		{"ack", "fn ack_script(bot_id: &str, root: &str) -> Result<String> {\n    let dir = bots_dir(bot_id, root)?;\n    Ok(format!(", ack},
		{"scan", "pub fn scan_script(root: &str) -> String {\n    format!(", ScanScript(root)},
	} {
		if want := expand(literalAfter(t, src, c.marker), values); c.got != want {
			t.Errorf("%s script drifted\n got %s\nwant %s", c.name, strconv.Quote(c.got), strconv.Quote(want))
		}
	}
}

func TestSharedConstantsMatchTheRustSource(t *testing.T) {
	hook := rustSource(t, "../../../../crates/am-lifecycle/src/hookrecv.rs")
	blocks := rustSource(t, "../../../../crates/am-lifecycle/src/hookrecv/codex_tool_blocks.rs")
	busy := rustSource(t, "../../../../crates/am-lifecycle/src/lifecycle/agy_busy.rs")
	guard := rustSource(t, "../../../../crates/am-base/src/kill_guard.rs")
	for _, c := range [][3]string{
		{hook, "pub const RELAY_ANNOUNCE_EVENT: &str = ", RelayAnnounceEvent},
		{hook, "pub const SPAWN_CLAIM_EVENT: &str = ", SpawnClaimEvent},
		{hook, "pub const CLAIM_COLLISION_EVENT: &str = ", ClaimCollisionEvent},
		{blocks, "const POLICY_REASON: &str =", policyReason},
		{busy, "pub const NOT_IDLE_REASON: &str = ", AgyNotIdleReason},
		{guard, "pub const KILL_GUARD_UNAVAILABLE_MSG: &str = ", killGuardUnavailableMsg},
	} {
		if want := literalAfter(t, c[0], c[1]); c[2] != want {
			t.Errorf("%s drifted: %q != %q", c[1], c[2], want)
		}
	}
}
