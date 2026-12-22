package admin

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func globMatch(p, s []rune) bool {
	switch {
	case len(p) == 0:
		return len(s) == 0
	case len(p) >= 3 && p[0] == '*' && p[1] == '*' && p[2] == '/':
		if globMatch(p[3:], s) {
			return true
		}
		for i := range s {
			if s[i] == '/' && globMatch(p[3:], s[i+1:]) {
				return true
			}
		}
		return false
	case len(p) >= 2 && p[0] == '*' && p[1] == '*':
		for i := 0; i <= len(s); i++ {
			if globMatch(p[2:], s[i:]) {
				return true
			}
		}
		return false
	case p[0] == '*':
		for i := 0; i <= len(s); i++ {
			if i > 0 && s[i-1] == '/' {
				break
			}
			if globMatch(p[1:], s[i:]) {
				return true
			}
		}
		return false
	case p[0] == '?':
		return len(s) > 0 && s[0] != '/' && globMatch(p[1:], s[1:])
	case p[0] == '\\' && len(p) >= 2:
		return len(s) > 0 && s[0] == p[1] && globMatch(p[2:], s[1:])
	}
	return len(s) > 0 && s[0] == p[0] && globMatch(p[1:], s[1:])
}

func denyHits(deny []string, path string) string {
	targets := []string{path}
	for p := path; ; {
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		targets = append(targets, parent)
		p = parent
	}
	for _, r := range deny {
		body, ok := strings.CutPrefix(r, "Read(/")
		if !ok {
			body, ok = strings.CutPrefix(r, "Edit(/")
		}
		if !ok {
			continue
		}
		body, ok = strings.CutSuffix(body, ")")
		if !ok {
			continue
		}
		for _, t := range targets {
			if globMatch([]rune(body), []rune(t)) {
				return r
			}
		}
	}
	return ""
}

func strs(v any) []string {
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func has(xs []string, x string) bool { return contains(xs, x) }

func TestTheSettingsAreAWhitelistOfTheFolderAndTheOutbox(t *testing.T) {
	env := map[string]any{"CLAUDE_CONFIG_DIR": "/home/u/.claude-cc1/", "AM_OUTBOX": "/data/outbox/B1"}
	settings := CageSettings(map[string]any{"skipDangerousModePermissionPrompt": true, "disableClaudeAiConnectors": false}, "/srv/support", env)
	if settings["disableClaudeAiConnectors"] != true {
		t.Fatal("a caged bot never gets the owner's claude.ai connectors")
	}
	p := settings["permissions"].(map[string]any)
	allow := strs(p["allow"])
	want := []string{"Read(//srv/support/**)", "Edit(//srv/support/**)", "WebSearch", "Read(//data/outbox/B1/**)", "Edit(//data/outbox/B1/**)"}
	if strings.Join(allow, "|") != strings.Join(want, "|") {
		t.Fatalf("%v", allow)
	}
	deny := strs(p["deny"])
	for _, r := range deny {
		if strings.Contains(r, "(") && !strings.Contains(r, "(//srv/support/") {
			t.Fatalf("deny 只在資料夾裡面：%s", r)
		}
	}
	for _, tool := range []string{"Bash", "WebFetch", "SendMessage", "PushNotification", "Agent", "Skill"} {
		if !has(deny, tool) {
			t.Fatal(tool)
		}
	}
	for _, own := range []string{"/srv/support/inbox/01J-a.txt", "/srv/support/notes/plan.md", "/srv/support/memory/MEMORY.md", "/data/outbox/B1/out.txt"} {
		if h := denyHits(deny, own); h != "" {
			t.Fatalf("%s 被 %s 擋", own, h)
		}
	}
	for _, secret := range []string{"/srv/support/.env", "/srv/support/app/.env.production", "/srv/support/certs/server.pem", "/srv/support/x.key", "/srv/support/.ssh/id_ed25519"} {
		if denyHits(deny, secret) == "" {
			t.Fatalf("%s 要 deny", secret)
		}
	}
	if !has(deny, "Edit(//srv/support/CLAUDE.md)") || !has(deny, "Edit(//srv/support/AGENTS.md)") || has(deny, "Read(//srv/support/CLAUDE.md)") {
		t.Fatalf("%v", deny)
	}
	if p["defaultMode"] != "dontAsk" || p["disableBypassPermissionsMode"] != "disable" {
		t.Fatal("mode")
	}
	if _, ok := settings["skipDangerousModePermissionPrompt"]; ok {
		t.Fatal("skip prompt kept")
	}
	if settings["remoteControlAtStartup"] != false || settings["enableAllProjectMcpServers"] != false {
		t.Fatal("flags")
	}
	args := LaunchArgs(env, "/data/bots/B1/share-system-prompt.md")
	for i, a := range args {
		if a == "--add-dir" && args[i+1] != "/data/outbox/B1" {
			t.Fatal("add-dir")
		}
	}
	if args[len(args)-1] != "/data/bots/B1/share-system-prompt.md" {
		t.Fatal("last")
	}
	persona := "你是客服"
	outbox := "/data/outbox/B1"
	pr := SystemPrompt("/srv/support", &outbox, &persona, "\n\n## 資料夾的指示：CLAUDE.md\n\nPELICAN")
	for _, w := range []string{"/data/outbox/B1", "你是客服", "〔分享使用者〕", "/srv/support/memory/", `<image href="inbox/`, "clipPath", "Read"} {
		if !strings.Contains(pr, w) {
			t.Fatalf("%s 不在 %s", w, pr)
		}
	}
	if !strings.HasSuffix(pr, "PELICAN") {
		t.Fatal(pr)
	}
	if got := CageSettings("not an object", "/w", nil); got["permissions"] == nil {
		t.Fatal("non-object settings are replaced")
	}
}

func TestThePromptStatesTheShareRetentionNotOneHour(t *testing.T) {
	ob := "/data/outbox/B1"
	p := SystemPrompt("/srv/w", &ob, nil, "")
	if !strings.Contains(p, "保留 14 天") || strings.Contains(p, "一小時") || strings.Contains(p, "1 小時") {
		t.Fatal(p)
	}
	if !strings.Contains(SystemPrompt("/srv/w", nil, nil, ""), "只能用文字回覆") {
		t.Fatal("no outbox")
	}
	blank := " \u3000\n"
	if strings.Contains(SystemPrompt("/srv/w", nil, &blank, " \n"), "這個資料夾的指示") {
		t.Fatal("blank persona / folder md are skipped")
	}
}

func TestToolsFlagsTakeExactlyOneCommaSeparatedValue(t *testing.T) {
	args := LaunchArgs(map[string]any{}, "/p/share-system-prompt.md")
	for _, flag := range []string{"--tools", "--allowedTools", "--allowed-tools"} {
		n := 0
		for i, a := range args {
			if a != flag {
				continue
			}
			n++
			v := args[i+1]
			if strings.HasPrefix(v, "--") || strings.ContainsFunc(v, isRustWhitespace) {
				t.Fatalf("%s %q", flag, v)
			}
			for _, tool := range strings.Split(v, ",") {
				if tool == "" || strings.HasPrefix(tool, "-") {
					t.Fatalf("%q", v)
				}
			}
		}
		if n > 1 {
			t.Fatalf("%s 只能出現一次", flag)
		}
	}
	if contains(args, "--add-dir") {
		t.Fatal("no outbox, no add-dir")
	}
	for i, a := range args {
		if a == "--tools" && args[i+1] != Tools {
			t.Fatal("tools")
		}
	}
	if len(strings.Split(Tools, ",")) != 6 {
		t.Fatal("6 tools")
	}
}

func TestTheDefaultModelIsTheNewestOpusTheModelListOffers(t *testing.T) {
	list := func(ids ...string) any {
		ms := []any{}
		for _, i := range ids {
			ms = append(ms, map[string]any{"id": i})
		}
		return map[string]any{"models": ms}
	}
	if id, ok := LatestOpusIn(list("opus", "sonnet", "haiku")); !ok || id != "opus" {
		t.Fatal(id)
	}
	if id, _ := LatestOpusIn(list("claude-opus-4-8", "claude-opus-5-5", "claude-opus-4-1-20250805", "opus", "claude-sonnet-9-9")); id != "claude-opus-5-5" {
		t.Fatal(id)
	}
	if _, ok := LatestOpusIn(list("sonnet")); ok {
		t.Fatal("none")
	}
	if id, _ := LatestOpusIn(list("claude-opus-5", "claude-opus-5-1")); id != "claude-opus-5-1" {
		t.Fatal(id)
	}
	if _, ok := LatestOpusIn("garbage"); ok {
		t.Fatal("garbage")
	}
	if got := LatestOpus(bg, nil, nil); got != "opus" {
		t.Fatal(got)
	}
}

func TestOnlyClaudeBotsCanBeRestricted(t *testing.T) {
	if CheckProfile("claude", "mac_builder", true) != nil || CheckProfile("claude", "mac_builder", false) == nil || CheckProfile("codex", "mac_builder", true) == nil {
		t.Fatal("profile")
	}
	if CheckProfile("claude", "local", false) != nil {
		t.Fatal("local is always known")
	}
	if CheckCreate("claude", "local", true, []string{"--x"}, nil) == nil || CheckCreate("claude", "local", true, nil, map[string]string{"A": "1"}) == nil || CheckCreate("claude", "local", true, nil, nil) != nil {
		t.Fatal("create")
	}
	var lc *ports.LcError
	err := CheckCreate("claude", "local", true, []string{"--x"}, nil)
	if !asLc(err, &lc) || lc.Kind != ports.LcBadValue || lc.Body["reason"] != "restricted_no_custom" {
		t.Fatalf("%v", err)
	}
}

func asLc(err error, out **ports.LcError) bool {
	lc, ok := err.(*ports.LcError)
	*out = lc
	return ok
}

func TestCageEnvKeepsOnlyTheHookAndBlanksTheRest(t *testing.T) {
	env := map[string]any{"AM_HOOK_TOKEN": "tok", "AM_OUTBOX": "/o", "OPENAI_API_KEY": "sk-leak", "PATH": "/evil", "AM_AGENT_NAME": "x", "AM_BOT_TOKEN": "secret", "CLAUDECODE": "1", "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG": "0"}
	CageEnv(env, map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1", "AM_BOT_TOKEN": "id-secret", "PATH": "/id/bin"}, "/home/u")
	if env["AM_HOOK_TOKEN"] != "tok" || env["AM_OUTBOX"] != "/o" || env["CLAUDECODE"] != "1" || env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] != "1" || env["CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"] != "1" {
		t.Fatalf("%v", env)
	}
	if env["CLAUDE_CONFIG_DIR"] != "/home/u/.claude-cc1" {
		t.Fatalf("identity env expands home: %v", env["CLAUDE_CONFIG_DIR"])
	}
	for _, gone := range []string{"OPENAI_API_KEY", "PATH", "AM_PROJECT_ID", "AM_WORKSPACE_ID"} {
		if v, ok := env[gone]; ok && v != "" {
			t.Fatalf("%s=%v", gone, v)
		}
	}
	for _, b := range []string{"AM_BOT_TOKEN", "AM_DAEMON_EXE", "AM_CONFIG_PATH", "AM_DATA_DIR", "AM_CHILD_OF", "AM_AGENT_NAME"} {
		if env[b] != "" {
			t.Fatalf("%s=%v", b, env[b])
		}
	}
	CageEnv(nil, nil, "/h")
}

func TestTheRemoteCagePathExpandsHomeAndHasNoShimDir(t *testing.T) {
	if got := RemoteCagePath("$HOME/.local/bin:/opt/x", "/home/mac_builder"); got != "/home/mac_builder/.local/bin:/opt/x:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Fatal(got)
	}
	if got := RemoteCagePath("", "/home/mac_builder"); got != "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" {
		t.Fatal(got)
	}
}

func TestPreflightConflictReasons(t *testing.T) {
	cases := map[string]error{
		"share_host_unreachable": ErrPreflightUnreachable,
		"share_managed_settings": ErrManagedSettings,
		"share_managed_unknown":  ErrManagedUnknown,
		"share_claude_too_old":   &ClaudeTooOldError{Found: "2.1.1"},
	}
	for want, err := range cases {
		if got := PreflightConflict(err).Body["reason"]; got != want {
			t.Fatalf("%v → %v", err, got)
		}
	}
	if m := PreflightConflict(&ClaudeTooOldError{Why: "多行"}).Body["message"].(string); !strings.Contains(m, "讀不到版本：多行") {
		t.Fatal(m)
	}
	if m := PreflightConflict(&ClaudeTooOldError{Found: "2.1.1"}).Body["message"].(string); !strings.Contains(m, "讀到：2.1.1") {
		t.Fatal(m)
	}
}
