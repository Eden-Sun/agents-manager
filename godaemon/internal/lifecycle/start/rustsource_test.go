package start

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const (
	rustStartSource     = "../../../../crates/am-lifecycle/src/lifecycle/start.rs"
	rustStartSendSource = "../../../../crates/am-lifecycle/src/lifecycle/start_send.rs"
)

func rustSource(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func literalAfter(t *testing.T, src, marker string) string {
	t.Helper()
	at := strings.Index(src, marker)
	if at < 0 {
		t.Fatalf("marker %q not found in the Rust source", marker)
	}
	i := at + len(marker)
	i += strings.IndexByte(src[i:], '"')
	if hashes := len(src[:i]) - len(strings.TrimRight(src[:i], "#")); strings.HasSuffix(src[:i-hashes], "r") {
		closer := `"` + strings.Repeat("#", hashes)
		return src[i+1 : i+1+strings.Index(src[i+1:], closer)]
	}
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
		case 't':
			out.WriteByte('\t')
		case 'r':
			out.WriteByte('\r')
		case '"', '\\', '\'':
			out.WriteByte(src[i])
		default:
			t.Fatalf("unsupported escape \\%c after %q", src[i], marker)
		}
	}
	return out.String()
}

func rustFormat(t *testing.T, tmpl string, args map[string]string) string {
	t.Helper()
	var out strings.Builder
	for i := 0; i < len(tmpl); i++ {
		switch {
		case strings.HasPrefix(tmpl[i:], "{{"):
			out.WriteByte('{')
			i++
		case strings.HasPrefix(tmpl[i:], "}}"):
			out.WriteByte('}')
			i++
		case tmpl[i] == '{':
			end := strings.IndexByte(tmpl[i:], '}')
			name := tmpl[i+1 : i+end]
			v, ok := args[name]
			if !ok {
				t.Fatalf("format placeholder {%s} has no value", name)
			}
			out.WriteString(v)
			i += end
		default:
			out.WriteByte(tmpl[i])
		}
	}
	return out.String()
}

func TestRoleTextsAreTheRustLiterals(t *testing.T) {
	src := rustSource(t, rustStartSource)
	for _, c := range []struct{ marker, got string }{
		{"pub(crate) const NO_BG_END_RULE: &str = ", NoBgEndRule},
		{"if role != Some(\"manager\") {\n        return None;\n    }\n    Some(", managerRoleText},
		{"if role != Some(\"advisor\") {\n        return None;\n    }\n    Some(", advisorRoleText},
		{"if role == Some(\"manager\") {\n        Some(", deputyManagerText},
		{"} else if bot_id == deputy {\n        Some(", deputySelfText},
		{"let track = track.map(str::trim).filter(|t| !t.is_empty())?;\n    Some(format!(", specialistFormat},
		{"agent_md.text.push_str(&format!(", expertRoleFormat},
	} {
		if want := literalAfter(t, src, c.marker); want != c.got {
			t.Errorf("%s drifted from Rust:\n got %q\nwant %q", c.marker, c.got, want)
		}
	}
}

func TestRemoteStageScriptIsTheRustFormatOutput(t *testing.T) {
	src := rustSource(t, rustStartSource)
	stage := literalAfter(t, src, "fn remote_stage_script(old_projects: &str, new_projects: &str, cwd_key: &str, fname: &str, stem: Option<&str>) -> String {\n    let companion = stem.map(remote_companion_script).unwrap_or_default();\n    format!(\n        ")
	companion := literalAfter(t, src, "fn remote_companion_script(stem: &str) -> String {\n    format!(\n        ")
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	stem := "a'b $(x)"
	wantCompanion := rustFormat(t, companion, map[string]string{"stem": q(stem)})
	for _, withStem := range []bool{false, true} {
		args := map[string]string{"old": q("/o ld/'p"), "new": q("/n$ew"), "key": q("-k`ey"), "name": q("n\"a.jsonl"), "companion": ""}
		var st *string
		if withStem {
			args["companion"], st = wantCompanion, &stem
		}
		if got, want := remoteStageScript("/o ld/'p", "/n$ew", "-k`ey", "n\"a.jsonl", st), rustFormat(t, stage, args); got != want {
			t.Fatalf("stem=%v: stage script drifted from Rust", withStem)
		}
	}
}

const rustDBSource = "../../../../crates/am-base/src/db.rs"

var sqlQueryCall = regexp.MustCompile(`sqlx::query(?:_scalar|_as)?(?:::<.*?>)?\(\s*(?:&format!\(\s*)?"`)

func rustSQLLiterals(t *testing.T, path string) map[string]bool {
	t.Helper()
	src := rustSource(t, path)
	out := map[string]bool{}
	for _, loc := range sqlQueryCall.FindAllStringIndex(src, -1) {
		out[literalAfter(t, src[loc[1]-1:], "")] = true
	}
	return out
}

func TestEverySQLStatementIsVerbatimRust(t *testing.T) {
	start := rustSQLLiterals(t, rustStartSource)
	send := rustSQLLiterals(t, rustStartSendSource)
	base := rustSQLLiterals(t, rustDBSource)
	ours := map[string]string{}
	for name, stmt := range goSQL {
		ours[stmt] = name
		if !start[stmt] && !send[stmt] && !base[stmt] {
			t.Errorf("%s is not a verbatim Rust statement:\n%s", name, stmt)
		}
	}
	for _, set := range []map[string]bool{start, send} {
		for stmt := range set {
			if _, ok := ours[stmt]; !ok {
				t.Errorf("Rust statement has no Go constant:\n%s", stmt)
			}
		}
	}
}

var goSQL = map[string]string{
	"sqlBotHost":               sqlBotHost,
	"sqlKindDisabled":          sqlKindDisabled,
	"sqlInsertRun":             sqlInsertRun,
	"sqlOtherGrokBotsInCwd":    sqlOtherGrokBotsInCwd,
	"sqlSaidCount":             sqlSaidCount,
	"sqlOverrideTranscript":    sqlOverrideTranscript,
	"sqlUnsettledFork":         sqlUnsettledFork,
	"sqlFirstContact":          sqlFirstContact,
	"sqlInsertContextLost":     sqlInsertContextLost,
	"sqlContextLostNotes":      sqlContextLostNotes,
	"sqlRetireNotice":          sqlRetireNotice,
	"sqlDeleteMessage":         sqlDeleteMessage,
	"sqlForkSource":            sqlForkSource,
	"sqlSourceAgent":           sqlSourceAgent,
	"sqlSourceChildren":        sqlSourceChildren,
	"sqlStoreCLIVersion":       sqlStoreCLIVersion,
	"sqlDaemonURLInjected":     sqlDaemonURLInjected,
	"sqlPolicyRev":             sqlPolicyRev,
	"sqlCodexInstantInterrupt": sqlCodexInstantInterrupt,
	"sqlAgySendNow":            sqlAgySendNow,
	"sqlForkSourceTranscript":  sqlForkSourceTranscript,
	"sqlResumeSessionID":       sqlResumeSessionID,
	"sqlNativeSessionID":       sqlNativeSessionID,
	"sqlProjectWorkspace":      sqlProjectWorkspace,
	"sqlRunPane":               sqlRunPane,
	"sqlRunAgentName":          sqlRunAgentName,
	"sqlRunRuntime":            sqlRunRuntime,
	"sqlReattachOldRun":        sqlReattachOldRun,
	"sqlPaneBusy":              sqlPaneBusy,
	"sqlReattachBind":          sqlReattachBind,
	"sqlCodexForkSession":      sqlCodexForkSession,
	"sqlInsertChildRun":        sqlInsertChildRun,
	"sqlChildReadyStatus":      sqlChildReadyStatus,
	"sqlTurnByRequest":         sqlTurnByRequest,
	"sqlInsertWaitingTurn":     sqlInsertWaitingTurn,
	"sqlInsertUserMessage":     sqlInsertUserMessage,
	"sqlWaitingExists":         sqlWaitingExists,
	"sqlWaitingTurns":          sqlWaitingTurns,
	"sqlStartErrorKeepFirst":   sqlStartErrorKeepFirst,
	"sqlStartErrorReplace":     sqlStartErrorReplace,
	"sqlWithdrawWaiting":       sqlWithdrawWaiting,
	"sqlSenderMayWithdraw":     sqlSenderMayWithdraw,
	"sqlTurnBot":               sqlTurnBot,
	"sqlWithdrawTurnRow":       sqlWithdrawTurnRow,
	"sqlWithdrawMessage":       sqlWithdrawMessage,
	"sqlResumeWaitingBots":     sqlResumeWaitingBots,
	"sqlLatestActiveSession":   sqlLatestActiveSession,
	"sqlLastNativeSession":     sqlLastNativeSession,
	"sqlLatestNativeSessionID": sqlLatestNativeSessionID,
}
