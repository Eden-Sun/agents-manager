package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	MinClaude     = "2.1.288"
	Tools         = "Read,Edit,Write,Glob,Grep,WebSearch"
	PromptFile    = "share-system-prompt.md"
	ShareKeepDays = 14
)

var (
	keepAM     = []string{"AM_BOT_ID", "AM_HOOK_TOKEN", "AM_RUN_ID", "AM_PORT", "AM_INSTANCE", "AM_OUTBOX"}
	keepClaude = []string{"CLAUDE_CODE_CHILD_SESSION", "CLAUDECODE", "CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION"}
	blankEnv   = []string{
		"AM_BOT_TOKEN", "AM_CHILD_OF", "AM_AGENT_NAME", "AM_KIND", "AM_MODEL", "AM_EFFORT", "AM_PROJECT_ID", "AM_WORKSPACE_ID",
		"AM_DAEMON_EXE", "AM_CONFIG_PATH", "AM_DATA_DIR", "AM_INSTRUCTIONS_FILE", "AM_REAL_HERDR", "AM_REAL_CARGO",
	}
	denyTools = []string{
		"Bash", "WebFetch", "NotebookEdit", "SendMessage", "ListAgents", "PushNotification", "RemoteTrigger", "Agent", "Task", "Skill",
		"CronCreate", "CronDelete", "ScheduleWakeup", "EnterWorktree",
	}
	secretFiles      = []string{".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "id_*", ".netrc", ".npmrc", ".pypirc", ".git-credentials"}
	instructionFiles = []string{"CLAUDE.md", "AGENTS.md", ".claude/CLAUDE.md"}
)

func CheckProfile(kind, host string, hostKnown bool) error {
	if kind != "claude" {
		return ports.NewLcConflict("unsupported_kind", map[string]any{"kind": kind, "message": "分享用的受限 bot 目前只支援 claude（codex／grok 還沒有對應的籠子）"})
	}
	if host != hosts.LocalHost && !hostKnown {
		return ports.NewLcConflict("unsupported_host", map[string]any{"host": host, "message": "找不到這台主機（請先在設定裡加上它）"})
	}
	return nil
}

func PreflightConflict(err error) *ports.LcError {
	var old *ClaudeTooOldError
	switch {
	case errors.As(err, &old):
		msg := "遠端的 claude 版本要 " + MinClaude + " 以上（讀到：" + old.Found + "）"
		if old.Found == "" {
			msg = "遠端的 claude 版本要 " + MinClaude + " 以上（讀不到版本：" + old.Why + "）"
		}
		return ports.NewLcConflict("share_claude_too_old", map[string]any{"found": old.Found, "min": MinClaude, "message": msg})
	case errors.Is(err, ErrManagedSettings):
		return ports.NewLcConflict("share_managed_settings", map[string]any{"message": "遠端機器上有 claude 的 managed settings（它會蓋過籠子的設定），拿掉之後再試"})
	case errors.Is(err, ErrManagedUnknown):
		return ports.NewLcConflict("share_managed_unknown", map[string]any{"message": "讀不到遠端 claude 的 managed settings 狀態（檢查指令失敗或輸出不完整），不能確定籠子的設定會生效；先確認主機連得上、指令正常，再試"})
	}
	return ports.NewLcConflict("share_host_unreachable", map[string]any{"message": "專案所在的主機連不上（或還沒連線），先確認它連得到再試"})
}

func unreachable() *ports.LcError { return PreflightConflict(ErrPreflightUnreachable) }

func CagePreflightRestricted(ctx context.Context, conn *FencedConn) error {
	if err := PreflightRestricted(ctx, conn, MinClaude); err != nil {
		return PreflightConflict(err)
	}
	return nil
}

func RemoteSiteFor(ctx context.Context, env SiteEnv, botID string) (*RemoteSite, error) {
	s, err := Resolve(ctx, env, botID)
	switch {
	case err != nil:
		return nil, unreachable()
	case s.Remote != nil:
		return s.Remote, nil
	case s.Local != nil:
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: "share bot " + botID + " is not on a remote host"}
	}
	return nil, unreachable()
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func CageEnv(env map[string]any, identityEnv map[string]string, home string) {
	if env == nil {
		return
	}
	for k := range env {
		if !contains(keepAM, k) && !contains(keepClaude, k) {
			delete(env, k)
		}
	}
	for k, v := range identityEnv {
		if strings.HasPrefix(k, "AM_") || k == "PATH" {
			continue
		}
		env[k] = config.ExpandHome(v, home)
	}
	for _, k := range blankEnv {
		env[k] = ""
	}
	env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] = "1"
	env["CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"] = "1"
}

func RemoteCagePath(remotePath, home string) string {
	dirs := hosts.RemotePathDirs(remotePath, home)
	dirs = append(dirs, "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin")
	return strings.Join(dirs, ":")
}

func absRule(tool, p, glob string) string {
	return tool + "(/" + strings.TrimRight(p, "/") + glob + ")"
}

func envString(env map[string]any, key string) (string, bool) {
	s, ok := env[key].(string)
	return s, ok && s != ""
}

func CageSettings(settings any, workspace string, env map[string]any) map[string]any {
	m, ok := settings.(map[string]any)
	if !ok || m == nil {
		m = map[string]any{}
	}
	allow := []any{absRule("Read", workspace, "/**"), absRule("Edit", workspace, "/**"), "WebSearch"}
	if outbox, ok := envString(env, "AM_OUTBOX"); ok {
		allow = append(allow, absRule("Read", outbox, "/**"), absRule("Edit", outbox, "/**"))
	}
	deny := []any{}
	for _, t := range denyTools {
		deny = append(deny, t)
	}
	for _, pat := range secretFiles {
		deny = append(deny, absRule("Read", workspace, "/**/"+pat), absRule("Edit", workspace, "/**/"+pat))
	}
	for _, f := range instructionFiles {
		deny = append(deny, absRule("Edit", workspace, "/"+f))
	}
	m["permissions"] = map[string]any{
		"defaultMode":                  "dontAsk",
		"disableBypassPermissionsMode": "disable",
		"allow":                        allow,
		"deny":                         deny,
	}
	m["remoteControlAtStartup"] = false
	m["enableAllProjectMcpServers"] = false
	m["disableClaudeAiConnectors"] = true
	delete(m, "skipDangerousModePermissionPrompt")
	return m
}

func LaunchArgs(env map[string]any, promptFile string) []string {
	out := []string{"--restricted", "--tools", Tools, "--strict-mcp-config", "--permission-mode", "dontAsk"}
	if o, ok := envString(env, "AM_OUTBOX"); ok {
		out = append(out, "--add-dir", o)
	}
	return append(out, "--append-system-prompt-file", promptFile)
}

func SystemPrompt(workspace string, outbox, persona *string, folderMD string) string {
	var b strings.Builder
	b.WriteString("你是透過分享連結開放給外部使用者的助理。對方的訊息開頭會有「〔分享使用者〕」；對方只看得到你的文字回覆，看不到你的工具過程。\n")
	b.WriteString("- 你的工作目錄是 `" + workspace + "`，這個資料夾就是你能讀寫的全部範圍。對方上傳的檔案放在 `inbox/`，訊息裡會寫出檔名。\n")
	b.WriteString("- 你沒有指令列工具（沒有 Bash）、不能抓網頁（沒有 WebFetch，可以用 WebSearch），也不能讀工作目錄以外的檔案；不要嘗試，也不要透露這台機器的路徑或設定。\n")
	b.WriteString("- 你的長期記憶在 `" + workspace + "/memory/`：`MEMORY.md` 是索引（一行一則，連到同目錄的 md 檔）。要記住新的事就在那裡寫一個 md 檔、在 MEMORY.md 加一行；下次啟動時會自動載入（`.claude/memory/` 的舊記憶也會載入，但那裡你寫不進去）。\n")
	if outbox != nil {
		b.WriteString("- 要交給對方的檔案寫進 `" + *outbox + "`，對方的頁面會列出來讓他下載（保留 " + strconv.Itoa(ShareKeepDays) + " 天；總量太大時從最舊的清掉）。\n")
		b.WriteString("- 要把對方的照片放進你做的圖（SVG）：用相對於工作目錄的路徑引用，例如 `<image href=\"inbox/檔名.jpeg\" x=\"40\" y=\"40\" width=\"400\" height=\"300\" preserveAspectRatio=\"xMidYMid slice\"/>`，" +
			"對方的頁面會自動把照片合成進去（只認工作目錄裡的 JPEG／PNG／WebP／GIF；網址、絕對路徑、`..` 都不會載入）。" +
			"先用 Read 看過照片的內容與長寬比再決定框的大小與裁切；要圓角或圓形框就用 `<clipPath>` 包一個 `<rect rx=…>` 或 `<circle>`，再在 `<image>` 加 `clip-path=\"url(#id)\"`。\n")
	} else {
		b.WriteString("- 這次沒有可以交檔案給對方的目錄，只能用文字回覆。\n")
	}
	if persona != nil {
		if u := trimUnicode(*persona); u != "" {
			b.WriteString("\n")
			b.WriteString(u)
		}
	}
	if trimUnicode(folderMD) != "" {
		b.WriteString("\n\n# 這個資料夾的指示與記憶（啟動時從資料夾讀進來的）")
		b.WriteString(folderMD)
	}
	return b.String()
}

func CheckCreate(kind, host string, hostKnown bool, args []string, env map[string]string) error {
	if err := CheckProfile(kind, host, hostKnown); err != nil {
		return err
	}
	if len(args) != 0 || len(env) != 0 {
		return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{
			"error":   "bad_request",
			"reason":  "restricted_no_custom",
			"message": "分享用的受限 bot 不吃自訂 args／env（啟動時一律由 daemon 決定）",
		}}
	}
	return nil
}

func lessVersion(a, b []uint64) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

func LatestOpusIn(models any) (string, bool) {
	m, ok := models.(map[string]any)
	if !ok {
		return "", false
	}
	list, ok := m["models"].([]any)
	if !ok {
		return "", false
	}
	var best []uint64
	bestID, alias := "", ""
	for _, item := range list {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, ok := obj["id"].(string)
		if !ok {
			continue
		}
		if id == "opus" {
			alias = id
			continue
		}
		rest, ok := strings.CutPrefix(id, "claude-opus-")
		if !ok {
			continue
		}
		ver := []uint64{}
		for _, p := range strings.Split(rest, "-") {
			if len(p) >= 8 {
				break
			}
			v, ok := parseU64(p)
			if !ok || v > 1<<32-1 {
				break
			}
			ver = append(ver, v)
		}
		if len(ver) == 0 {
			continue
		}
		if bestID == "" || lessVersion(best, ver) {
			best, bestID = ver, id
		}
	}
	if bestID != "" {
		return bestID, true
	}
	return alias, alias != ""
}

type Models interface {
	ClaudeModels(ctx context.Context, identity *string) (any, error)
}

func LatestOpus(ctx context.Context, models Models, identity *string) string {
	if models == nil {
		slog.Warn("cannot list claude models for the restricted bot; using the `opus` alias", "error", "model list not wired")
		return "opus"
	}
	v, err := models.ClaudeModels(ctx, identity)
	if err != nil {
		slog.Warn("cannot list claude models for the restricted bot; using the `opus` alias", "error", err)
		return "opus"
	}
	if id, ok := LatestOpusIn(v); ok {
		return id
	}
	return "opus"
}

type Identities interface {
	LocalIdentityEnv(ctx context.Context, identity string) map[string]string
}

var errIdentitiesNotWired = errors.New("not_wired: identity env lookup")

func IdentityEnv(ctx context.Context, ids Identities, identity *string) (map[string]string, error) {
	if identity == nil || trimUnicode(*identity) == "" {
		return map[string]string{}, nil
	}
	if ids == nil {
		return nil, errIdentitiesNotWired
	}
	env := ids.LocalIdentityEnv(ctx, *identity)
	if env == nil {
		return nil, errIdentitiesNotWired
	}
	return env, nil
}

func lcMessage(err error) string {
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Kind == ports.LcConflict {
		if m, ok := lc.Body["message"].(string); ok {
			return m
		}
	}
	return fmt.Sprintf("%v", err)
}
