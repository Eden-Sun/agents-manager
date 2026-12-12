package setup

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
)

const (
	rustSetupSource     = "../../../../crates/am-lifecycle/src/lifecycle/setup.rs"
	rustAgentMDSource   = "../../../../crates/am-lifecycle/src/lifecycle/agent_md.rs"
	rustKillGuardSource = "../../../../crates/am-base/src/kill_guard.rs"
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

func rustFormat(template string, args map[string]string, positional ...string) string {
	var out strings.Builder
	next := 0
	for i := 0; i < len(template); i++ {
		c := template[i]
		if (c == '{' || c == '}') && i+1 < len(template) && template[i+1] == c {
			out.WriteByte(c)
			i++
			continue
		}
		if c != '{' {
			out.WriteByte(c)
			continue
		}
		end := i + strings.IndexByte(template[i:], '}')
		name := template[i+1 : end]
		if name == "" {
			out.WriteString(positional[next])
			next++
		} else {
			v, ok := args[name]
			if !ok {
				v = "<unbound " + name + ">"
			}
			out.WriteString(v)
		}
		i = end
	}
	return out.String()
}

func same(t *testing.T, what, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	n := 0
	for n < len(got) && n < len(want) && got[n] == want[n] {
		n++
	}
	t.Errorf("%s drifted from Rust at byte %d (go %d bytes, rust %d):\ngo   %q\nrust %q", what, n, len(got), len(want), got[n:min(n+80, len(got))], want[n:min(n+80, len(want))])
}

func TestInjectedTextsMatchTheRustSourceByteForByte(t *testing.T) {
	setup := rustSource(t, rustSetupSource)
	same(t, "child_agent_rules", ChildAgentRules(), literalAfter(t, setup, "pub fn child_agent_rules() -> &'static str {"))
	same(t, "HERDR_SKILL_DESC", herdrSkillDesc, literalAfter(t, setup, "const HERDR_SKILL_DESC: &str = "))
	same(t, "skill rules", herdrSkillRulesFormat, strings.Replace(literalAfter(t, setup, "let rules = format!("), "{}", "%s", 1))
	same(t, "agent_name_note", AgentNameNote("N"), rustFormat(literalAfter(t, setup, "pub fn agent_name_note(agent_name: &str) -> String {"), map[string]string{"agent_name": "N"}))
	same(t, "child_agent_name_note", ChildAgentNameNote(), literalAfter(t, setup, "pub fn child_agent_name_note() -> &'static str {"))
	attribution := literalAfter(t, setup, "let trailer = match model {\n        Some(m) => format!(")
	same(t, "codex trailer", CodexCommitAttribution(ptr("M")), rustFormat(literalAfter(t, setup, "};\n    format!(\n        "), map[string]string{"trailer": rustFormat(attribution, map[string]string{"m": "M"})}))
	same(t, "codex default trailer", CodexCommitAttribution(nil), rustFormat(literalAfter(t, setup, "};\n    format!(\n        "), map[string]string{"trailer": literalAfter(t, setup, "({m}) <noreply@openai.com>\"),\n        None => ")}))
	same(t, "grok reference", PersonaArgs(testBot("grok"), "n", nil, ptr("/p"))[1], rustFormat(literalAfter(t, setup, "fn grok_rules_reference(path: &str) -> String {\n    let path = serde_json::to_string(path).expect(\"a path string serializes as JSON\");\n    format!("), map[string]string{"path": `"/p"`}))
}

func TestRemoteHookTemplateMatchesTheGoGolden(t *testing.T) {
	const want = "33134d1d754ee8a2b07d8f75570b1fdafc6fecee3a8e0da8171980630d0ee522"
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(remoteHookTemplate))); got != want {
		t.Fatalf("remote hook template SHA-256 = %s, want %s", got, want)
	}
}

func TestAuxiliaryTextsMatchTheRustSource(t *testing.T) {
	setup, md, kg := rustSource(t, rustSetupSource), rustSource(t, rustAgentMDSource), rustSource(t, rustKillGuardSource)
	same(t, "KILL_GUARD_UNAVAILABLE_MSG", killGuardUnavailableMsg, literalAfter(t, kg, "pub const KILL_GUARD_UNAVAILABLE_MSG: &str = "))
	same(t, "time zone section", timeZoneSectionFormat, strings.NewReplacer("{tz}", "%s", "{offset}", "%s").Replace(literalAfter(t, md, "};\n    format!(")))
	same(t, "source header", sourceDocument("P", "H", "body"), rustFormat(literalAfter(t, md, "let digest = format!(\"{:x}\", Sha256::digest(text.as_bytes()));\n    format!("),
		map[string]string{"host": "H", "path": "P", "digest": "230d8358dc8e8890b4c58deeb62912ee2f20357ae92a5cc861b98e68fe31acb5", "text": "body"}))
	same(t, "unreadable action", unreadableAction, literalAfter(t, md, `"action": `))
	for _, kv := range claudeRetryWatchdogEnv {
		contains(t, setup, `("`+kv[0]+`", "`+kv[1]+`")`)
	}
}

func TestRemoteScriptsMatchTheRustTemplates(t *testing.T) {
	setup, md := rustSource(t, rustSetupSource), rustSource(t, rustAgentMDSource)
	dispatch := literalAfter(t, setup, "pub fn remote_grok_dispatch_sh(root: &str, instance: Option<&str>) -> String {\n    format!(")
	same(t, "remote grok dispatcher", RemoteGrokDispatchSH("R", "i"), rustFormat(dispatch, map[string]string{"gate": instanceGate("i"), "root": "R", "slot": "-"}))
	local := literalAfter(t, setup, "pub(super) fn local_grok_dispatch_sh(exe: &str, data_dir: &str, instance: Option<&str>) -> String {\n    format!(")
	same(t, "local grok dispatcher", LocalGrokDispatchSH("/x", "/d", ""), rustFormat(local, map[string]string{"gate": instanceGate(""), "exe": "'/x'", "data_dir": "'/d'"}))
	reader := literalAfter(t, setup, "fn remote_grok_read_script(hooks_dir: &str, file: &str) -> String {\n    format!(")
	same(t, "grok read script", remoteGrokReadScript("/h", "f"), rustFormat(reader, map[string]string{"g": "'/h'", "f": "'f'"}))
	expect := literalAfter(t, setup, "Some(hash) => format!(")
	same(t, "grok expect hash", remoteGrokExpectScript("f", ptr("abc")), rustFormat(expect, map[string]string{"f": "'f'", "hash": "'abc'"}))
	missing := literalAfter(t, setup, "None => format!(\n            ")
	same(t, "grok expect missing", remoteGrokExpectScript("f", nil), rustFormat(missing, map[string]string{"f": "'f'"}))
	skill := literalAfter(t, setup, "fn remote_skill_script(dir: &str, doc: &str) -> String {\n    format!(")
	same(t, "skill script", remoteSkillScript("/d", "doc\n"), rustFormat(skill, map[string]string{"dir": "'/d'", "doc": "doc"}))
	read := literalAfter(t, md, "fn remote_profile_read_script(path: &str) -> String {\n    format!(")
	same(t, "profile read script", remoteProfileReadScript("/p"), rustFormat(read, nil, "'/p'"))
	write := literalAfter(t, md, `let temporary = format!("{path}.tmp-{}", db::ulid());
    format!(`)
	got := remoteProfileWriteScript("/p", "c")
	tmp := got[strings.Index(got, "\nT=")+3:]
	same(t, "profile write script", got, rustFormat(write, nil, "'/p'", tmp[:strings.IndexByte(tmp, '\n')], "'c'"))
	instr := literalAfter(t, md, "None => (String::new(), String::new()),\n    };\n    format!(")
	same(t, "instructions script", remoteInstructionsScript("/f", "text\n", 0o600),
		rustFormat(instr, map[string]string{"umask": "umask 077\n", "f": "'/f'", "REMOTE_EOF": remoteEOF, "text": "text", "chmod": "chmod '600' \"$F\"\n"}))
	mdRead := literalAfter(t, md, "let script = format!(")
	h := newHarness(t, "")
	h.exec.handler = replies(func(string) (string, error) { return "AM_MD_OK\n", nil })
	host, _ := h.hosts.Lookup(t.Context(), "box")
	h.readRemoteMD(t.Context(), host, "/m")
	same(t, "agent md read script", h.exec.calls[0], rustFormat(mdRead, nil, "'/m'"))
}

func TestInstallScriptsMatchTheRustTemplates(t *testing.T) {
	setup := rustSource(t, rustSetupSource)
	h := newHarness(t, "")
	host, _ := h.hosts.Lookup(t.Context(), "box")
	h.exec.handler = replies(func(string) (string, error) { return "AM_INSTALLED\n", nil })
	bot := testBot("claude")
	p, err := h.installRemoteHook(t.Context(), host, bot, "Asia/Taipei", false, "")
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := prettyJSON(remoteClaudeSettings(p, bot, "Asia/Taipei", false))
	template := literalAfter(t, setup, "unwrap_or_default();\n    let script = format!(")
	same(t, "remote hook install", h.exec.calls[0], rustFormat(template, map[string]string{
		"dir": "'" + p.Dir + "'", "hook": RemoteHookSH(h.remoteRoot()), "settings": string(settings), "kg": "'" + p.KillGuard + "'",
		"guard": h.guard.Script(), "sig_line": "printf '%s' 'sig-1' > \"$D/guard.sig\"\n",
	}))

	h.exec.calls = nil
	h.exec.handler = replies(func(s string) (string, error) {
		if strings.Contains(s, "AM_GROK_INSTALLED") {
			return "AM_GROK_INSTALLED\n", nil
		}
		return "AM_GROK_MISSING\n", nil
	})
	if _, err := h.installRemoteGrokHook(t.Context(), host, nil); err != nil {
		t.Fatal(err)
	}
	grok := literalAfter(t, setup, "let same = existing.as_ref().is_some_and(|(text, _)| text.trim_end() == merged.trim_end());\n    let script = format!(")
	same(t, "remote grok install", h.exec.calls[1], rustFormat(grok, map[string]string{
		"w": "'/home/remote/.config/agents-manager/grok-hook.sh'", "wrap": RemoteGrokDispatchSH(h.remoteRoot(), ""),
		"g": "'/home/remote/.grok/hooks'", "file": "'agents-manager.json'", "guard": remoteGrokExpectScript(GrokHooksFile, nil),
		"publish": `ln "$T" "$F" && rm -f "$T" || { printf 'AM_GROK_CHANGED\n'; exit 0; }`, "json": "{}",
	}))
}
