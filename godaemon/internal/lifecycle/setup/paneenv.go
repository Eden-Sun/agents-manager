package setup

import (
	"context"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

var claudePaneEnv = [][2]string{
	{"CLAUDE_CODE_RETRY_WATCHDOG", "1"},
	{"CLAUDE_CODE_RETRY_WATCHDOG_MAX_WAIT_MS", "600000"},
	{"CLAUDE_CODE_RETRY_WATCHDOG_MAX_USAGE_LIMIT_WAIT_MS", "60000"},
	{"CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG", "1"},
	{"CLAUDE_CODE_SHOW_HIDDEN_CHARACTERS", "0"},
	{"CLAUDE_CODE_DIM_BEHIND_DIALOGS", "0"},
}

func marshalStrings(v []string) (string, error) { return serdejson.MarshalString(v) }

func formatSeconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 32) }

var accountKeys = []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "GROK_HOME"}

var reservedPaneEnvKeys = map[string]bool{
	"AM_BOT_ID": true, "AM_AGENT_NAME": true, "AM_KIND": true, "AM_PROJECT_ID": true,
	"AM_WORKSPACE_ID": true, "AM_MODEL": true, "AM_EFFORT": true,
	"AM_RUN_ID": true, "AM_PORT": true, "AM_DAEMON_EXE": true, "AM_CONFIG_PATH": true,
	"CLAUDE_CODE_CHILD_SESSION": true, "CLAUDECODE": true,
	"AM_IDENTITIES": true, "AM_PROJECT_MODE": true, "AM_DAEMON_URL": true,
	"AM_BOT_TOKEN": true, "AM_HOOK_TOKEN": true, "AM_INSTANCE": true, "AM_DATA_DIR": true,
	"AM_OUTBOX": true, "AM_CHILD_OF": true, "AM_CHILD_SPAWN_ID": true, "AM_CHILD_TOKEN": true,
	"AM_INSTRUCTIONS_FILE": true, "AM_KEEP_CLI_DOCS": true, "AM_PERSONA_FILE": true,
}

func reservedPaneEnvKey(k string) bool { return reservedPaneEnvKeys[k] }

func tokenOK(s, bad string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < 0x20 || (c >= 0x7f && c <= 0x9f) || strings.ContainsRune(bad, c) {
			return false
		}
	}
	return true
}

func identityEntry(i tools.Identity, home string) (string, bool) {
	const badName, badValue = "/:;,", ";,"
	if !tokenOK(i.Kind, badName) || !tokenOK(i.Name, badName) {
		return "", false
	}
	keys := slices.Clone(accountKeys)
	switch i.Kind {
	case "agy":
		keys = append(keys, "HOME")
	case "muse":
		keys = append(keys, muse.AccountKeys[:]...)
	}
	var kvs []string
	for _, key := range keys {
		raw, ok := i.Env[key]
		if !ok {
			continue
		}
		value := config.ExpandHome(raw, home)
		if value == "" {
			continue
		}
		if !tokenOK(value, badValue) {
			return "", false
		}
		kvs = append(kvs, key+"="+value)
	}
	if i.Kind == "agy" && len(kvs) == 0 && home != "" && tokenOK(home, badValue) {
		kvs = append(kvs, "HOME="+home)
	}
	head := i.Kind + "/" + i.Name
	if len(kvs) == 0 {
		return head, true
	}
	return head + ":" + strings.Join(kvs, ","), true
}

func identitiesEnv(identities []tools.Identity, home string) string {
	var out []string
	for _, i := range identities {
		if e, ok := identityEntry(i, home); ok {
			out = append(out, e)
		}
	}
	return strings.Join(out, ";")
}

func remoteOutboxDir(home, instance, botID string) (string, bool) {
	if botID == "" || !allBytes(botID, func(c byte) bool { return isLower(c|0x20) || isDigit(c) }) || !strings.HasPrefix(home, "/") {
		return "", false
	}
	for _, c := range home {
		if c < 0x20 || (c >= 0x7f && c <= 0x9f) {
			return "", false
		}
	}
	prefix := ""
	for _, part := range strings.Split(home, "/") {
		switch part {
		case "":
		case ".", "..":
			return "", false
		default:
			prefix += "/" + part
		}
	}
	return prefix + "/" + hosts.RemoteRootFor(instance, instance != "") + "/outbox/" + botID, true
}

func reserveBotAuthEnv(env map[string]string, bot db.Bot, hooksEnabled bool) {
	env["AM_BOT_ID"] = bot.ID
	env["AM_BOT_TOKEN"] = bot.HookToken
	if hooksEnabled {
		env["AM_HOOK_TOKEN"] = bot.HookToken
	} else {
		delete(env, "AM_HOOK_TOKEN")
	}
}

func reserveInstanceEnv(env map[string]string, instance string, localDataDir *string) {
	if instance != "" {
		env["AM_INSTANCE"] = instance
	} else {
		delete(env, "AM_INSTANCE")
	}
	if localDataDir != nil {
		env["AM_DATA_DIR"] = *localDataDir
	} else {
		delete(env, "AM_DATA_DIR")
	}
}

func (d Deps) identityArgs(ctx context.Context, bot db.Bot, host string) []string {
	if bot.Identity == nil || strings.TrimSpace(*bot.Identity) == "" || d.Identities == nil {
		return nil
	}
	for _, id := range d.Identities(ctx, host) {
		if id.Kind == bot.Kind && id.Name == *bot.Identity {
			return id.Args
		}
	}
	return nil
}

func (d Deps) PaneEnv(ctx context.Context, bot db.Bot, host, runID, agentName string, shimDir *string) (map[string]string, error) {
	h, err := d.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	return d.PaneEnvForFence(ctx, bot, host, runID, agentName, shimDir, h)
}

func (d Deps) PaneEnvForFence(ctx context.Context, bot db.Bot, host, runID, agentName string, shimDir *string, h Host) (map[string]string, error) {
	if h.Name != host {
		return nil, errors.New("host fence `" + h.Name + "` does not match `" + host + "`")
	}
	home, err := d.Hosts.Home(ctx, h.Fence)
	if err != nil {
		return nil, err
	}
	current, err := d.Hosts.IsCurrent(ctx, h.Fence)
	if err != nil {
		return nil, err
	}
	if !current {
		return nil, errors.New("host `" + host + "` changed while resolving HOME")
	}
	local := host == localHost
	env := map[string]string{"AM_BOT_ID": bot.ID, "AM_AGENT_NAME": agentName, "AM_KIND": bot.Kind, "AM_PROJECT_ID": bot.ProjectID}
	if p, err := db.ProjectByID(ctx, d.DB, bot.ProjectID); err == nil && p != nil && trimmedOpt(p.WorkspaceID) != "" {
		env["AM_WORKSPACE_ID"] = *p.WorkspaceID
	}
	if trimmedOpt(bot.Model) != "" {
		env["AM_MODEL"] = *bot.Model
	}
	if trimmedOpt(bot.Effort) != "" {
		env["AM_EFFORT"] = *bot.Effort
	}
	if local {
		setLocalPanePath(env, d.DaemonPATH, shimDir)
	}
	if _, set := env["PATH"]; !set && shimDir != nil {
		dirs := append([]string{*shimDir}, hosts.RemotePathDirs(h.RemotePath, home)...)
		env["PATH"] = strings.Join(append(dirs, "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"), ":")
	}
	env["AM_RUN_ID"] = runID
	if local {
		env["AM_PORT"] = strconv.Itoa(int(d.Meta.ListenPort()))
		env["AM_DAEMON_EXE"] = d.Meta.ExePath()
		env["AM_CONFIG_PATH"] = d.Config.Path()
	}
	env["CLAUDE_CODE_CHILD_SESSION"] = ""
	env["CLAUDECODE"] = ""
	if bot.Kind == "agy" {
		env["AGY_CLI_DISABLE_AUTO_UPDATE"] = "true"
	}
	if kinds.Harness(bot.Kind) == "claude" {
		for _, kv := range claudePaneEnv {
			env[kv[0]] = kv[1]
		}
	}
	identities := d.Identities(ctx, host)
	if name := bot.Identity; name != nil && *name != "" {
		if id, ok := tools.IdentityForHost(identities, *name); ok {
			for k, v := range id.Env {
				if !reservedPaneEnvKey(k) {
					env[k] = config.ExpandHome(v, home)
				}
			}
			if bot.Kind == "agy" {
				if err := tools.EnsureAgyShadowHome(ctx, d.Exec, h.Fence, id.Env, home); err != nil {
					logger.Warn("agy shadow HOME could not be prepared", "host", host, "identity", *name, "error", err)
				}
			}
			if bot.Kind == muse.Kind {
				if err := (muse.Shadow{Exec: d.Exec}).EnsureShadow(ctx, h.Fence, id.Env, home); err != nil {
					logger.Warn("muse shadow XDG dirs could not be prepared", "host", host, "identity", *name, "error", err)
				}
			}
		}
	}
	env["AM_IDENTITIES"] = identitiesEnv(identities, home)
	for k, v := range botEnv(bot) {
		if !reservedPaneEnvKey(k) {
			env[k] = config.ExpandHome(v, home)
		}
	}
	overlay, err := d.RoleOverlayEnv(ctx, bot)
	if err != nil {
		return nil, err
	}
	for k, v := range overlay {
		if !reservedPaneEnvKey(k) {
			env[k] = v
		}
	}
	if kinds.Harness(bot.Kind) == "claude" {
		d.preserveDefaultClaudeConfig(ctx, h, env["CLAUDE_CONFIG_DIR"], home)
	}
	if muse.ForbiddenMetaModel(bot.Kind, trimmedOpt(bot.Model)) {
		return nil, errors.New(muse.ForbiddenMetaMessage(bot.Kind, trimmedOpt(bot.Model)))
	}
	if bot.Kind == muse.Kind && d.PlanFor != nil {
		if plan, ok := d.PlanFor(host, bot.Kind, bot.Identity); ok {
			configured := trimmedOpt(bot.Model)
			extraArgs := append(append([]string{}, d.identityArgs(ctx, bot, host)...), botArgs(bot)...)
			if msg := muse.ArgsOverrideRefusal(plan, configured, extraArgs); msg != "" {
				return nil, errors.New(msg)
			}
			effective := muse.EffectiveModel(configured, extraArgs)
			cachedDefault := ""
			if effective == "" && d.CachedModels != nil {
				if list, found := d.CachedModels(host, bot.Kind, bot.Identity); found {
					cachedDefault = muse.DefaultModelOf(list)
				}
			}
			if msg := muse.PlanStartRefusal(plan, true, effective, cachedDefault); msg != "" {
				return nil, errors.New(msg)
			}
		}
	}
	if bot.Kind == muse.Kind {
		muse.IsolatePaneEnv(env)
	}
	if bot.Kind == kinds.MuseClaude {
		if err := d.prepareClaudeMetaAPI(ctx, bot, host, h, env, home); err != nil {
			return nil, err
		}
	}
	project, err := db.ProjectByID(ctx, d.DB, bot.ProjectID)
	if err != nil {
		return nil, err
	}
	if project == nil {
		return nil, errors.New("project missing while preparing pane environment")
	}
	env["AM_PROJECT_MODE"] = project.Mode
	delete(env, "AM_DAEMON_URL")
	if err := d.setDaemonURL(ctx, env, host, h.Fence); err != nil {
		return nil, err
	}
	reserveBotAuthEnv(env, bot, bot.InjectHooks != 0)
	var dataDir *string
	if local {
		dir := d.Meta.DataDir()
		dataDir = &dir
	}
	reserveInstanceEnv(env, d.Instance, dataDir)
	var box string
	var ok bool
	if local {
		if box, ok = outbox.DirFor(d.Meta.DataDir(), bot.ID); ok {
			if err := d.FS.MkdirAll(ctx, box, 0o755); err != nil {
				logger.Warn("could not create the bot's outbox", "bot", bot.ID, "dir", box, "error", err)
			}
		}
	} else {
		box, ok = remoteOutboxDir(home, d.Instance, bot.ID)
	}
	if ok {
		env["AM_OUTBOX"] = box
	} else {
		delete(env, "AM_OUTBOX")
	}
	if home != "" {
		if strings.TrimSpace(env["GOCACHE"]) == "" {
			env["GOCACHE"] = filepath.Join(home, ".cache", "go-build")
		}
		if strings.TrimSpace(env["GOMODCACHE"]) == "" {
			env["GOMODCACHE"] = filepath.Join(home, "go", "pkg", "mod")
		}
	}
	if kinds.Harness(bot.Kind) == "claude" {
		env["CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"] = "1"
	}
	if bot.ManagedBy != "child" {
		env["AM_CHILD_OF"] = ""
		env["AM_CHILD_SPAWN_ID"] = ""
		env["AM_CHILD_TOKEN"] = ""
	}
	return env, nil
}

func (d Deps) prepareClaudeMetaAPI(ctx context.Context, bot db.Bot, host string, h Host, env map[string]string, home string) error {
	real, isAPI := muse.ResolveClaudeAPIModel(trimmedOpt(bot.Model))
	if !isAPI {
		return errors.New("拒絕啟動：kind muse-claude 只允許 muse-ember-1.1-api（Muse (Claude)），其他模型請改用原生 claude kind")
	}
	if d.Config == nil {
		return errors.New("拒絕啟動：Meta API 模型需要先在設定啟用 [muse_api] 並提供 key_file")
	}
	snap, err := d.Config.Snapshot(ctx)
	if err != nil || !snap.MuseAPI.Enabled || strings.TrimSpace(snap.MuseAPI.KeyFile) == "" {
		return errors.New("拒絕啟動：Meta API 模型需要先在設定啟用 [muse_api] 並提供 key_file")
	}
	now := time.Now()
	if d.Clock != nil {
		now = d.Clock.Now()
	}
	if due, _, atText := muse.AutoStopDue(snap.MuseAPI, now); due {
		return errors.New(muse.AutoStopStartMessage(atText))
	}
	if err := d.checkClaudeMetaProjectEnv(ctx, bot, host, h); err != nil {
		return err
	}
	keyHome := home
	if host != localHost {
		localHome, lerr := d.localHome(ctx)
		if lerr != nil {
			return errors.New("讀不到 muse API 金鑰檔")
		}
		keyHome = localHome
	}
	keyPath := config.ExpandHome(snap.MuseAPI.KeyFile, keyHome)
	keyRaw, err := d.FS.ReadFile(ctx, keyPath, 64*1024)
	if err != nil {
		return errors.New("讀不到 muse API 金鑰檔")
	}
	key := strings.TrimSpace(string(keyRaw))
	if key == "" {
		return errors.New("muse API 金鑰檔是空的")
	}
	sourceDir := env["CLAUDE_CONFIG_DIR"]
	if strings.TrimSpace(sourceDir) == "" {
		sourceDir = home + "/.claude"
	}
	managed := muse.ClaudeAPIConfigDir(home)
	if host == localHost {
		if err := d.prepareClaudeMetaDir(ctx, h, managed, sourceDir, home); err != nil {
			return err
		}
	} else if err := d.prepareClaudeMetaDirRemote(ctx, h, managed, sourceDir, home); err != nil {
		return err
	}
	muse.StripAnthropicEnv(env)
	env["CLAUDE_CONFIG_DIR"] = managed
	base, proxied := d.metaProxyBase(ctx, host, h)
	env["ANTHROPIC_BASE_URL"] = base
	if proxied {
		env["ANTHROPIC_CUSTOM_HEADERS"] = muse.MetaProxyAuthHeader + ": " + bot.ID + ":" + bot.HookToken
	}
	env["ANTHROPIC_AUTH_TOKEN"] = key
	env["ANTHROPIC_MODEL"] = real
	env["ANTHROPIC_DEFAULT_OPUS_MODEL"] = real
	env["ANTHROPIC_DEFAULT_SONNET_MODEL"] = real
	env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = real
	env["CLAUDE_CODE_SUBAGENT_MODEL"] = real
	env["ENABLE_TOOL_SEARCH"] = "true"
	return nil
}

func (d Deps) metaProxyBase(ctx context.Context, host string, h Host) (string, bool) {
	if host == localHost {
		return "http://127.0.0.1:" + strconv.Itoa(int(d.Meta.ListenPort())) + "/api/meta-proxy", true
	}
	if url, ok := d.Hosts.DaemonURL(ctx, h.Fence, d.Meta.ListenPort()); ok && url != "" {
		return strings.TrimRight(url, "/") + "/api/meta-proxy", true
	}
	return muse.MetaAPIBaseURL, false
}

func (d Deps) checkClaudeMetaProjectEnv(ctx context.Context, bot db.Bot, host string, h Host) error {
	cwd := ""
	if bot.Cwd != nil {
		cwd = strings.TrimSpace(*bot.Cwd)
	}
	if cwd == "" {
		project, err := db.ProjectByID(ctx, d.DB, bot.ProjectID)
		if err != nil || project == nil {
			return nil
		}
		cwd = project.Path
	}
	if cwd == "" {
		return nil
	}
	for _, name := range []string{"settings.json", "settings.local.json"} {
		var raw []byte
		if host == localHost {
			var err error
			raw, err = d.FS.ReadFile(ctx, cwd+"/.claude/"+name, 0)
			if err != nil || len(raw) == 0 {
				continue
			}
		} else {
			kind, data, err := d.remoteStatRead(ctx, h, cwd+"/.claude/"+name)
			if err != nil || kind != remoteFileRegular || len(data) == 0 {
				continue
			}
			raw = data
		}
		if bad := claudeMetaBadEnvKeys(raw); len(bad) > 0 {
			return errors.New("拒絕啟動：專案 .claude/" + name + " 的 env 設定了 " + strings.Join(bad, ", ") + "，會蓋掉 Meta API 連線設定，請移除後再啟動")
		}
	}
	return nil
}

func claudeMetaBadEnvKeys(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	v, derr := serdejson.DecodeAny(string(raw))
	if derr != nil {
		return nil
	}
	obj, isObj := v.(map[string]any)
	if !isObj {
		return nil
	}
	envObj, isEnv := obj["env"].(map[string]any)
	if !isEnv {
		return nil
	}
	var bad []string
	for k := range envObj {
		if strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "CLAUDE_CODE_USE_") || k == "CLAUDE_CODE_OAUTH_TOKEN" || k == "CLAUDE_CODE_SUBAGENT_MODEL" || k == "ENABLE_TOOL_SEARCH" {
			bad = append(bad, k)
		}
	}
	slices.Sort(bad)
	return bad
}

func (d Deps) prepareClaudeMetaDir(ctx context.Context, h Host, managed, sourceDir, home string) error {
	if err := d.FS.MkdirAll(ctx, managed, 0o700); err != nil {
		return errors.New("建立 Meta API 專用 CLAUDE_CONFIG_DIR 失敗")
	}
	credPath := managed + "/.credentials.json"
	if info, err := d.FS.Lstat(ctx, credPath); err == nil {
		if info.Mode()&0o170000 == 0o120000 {
			if err := d.FS.Remove(ctx, credPath); err != nil {
				return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 裡的憑證連結無法移除，拒絕啟動")
			}
		} else if !d.onlyMCPCredentials(ctx, credPath) {
			return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 裡的 .credentials.json 含 MCP 以外的登入，拒絕啟動以免 Claude 憑證被送到 Meta API")
		}
	}
	jsonPath := managed + "/.claude.json"
	if info, err := d.FS.Lstat(ctx, jsonPath); err == nil && info.Mode()&0o170000 == 0o120000 {
		if err := d.FS.Remove(ctx, jsonPath); err != nil {
			return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 裡的 .claude.json 連結無法移除，拒絕啟動")
		}
	}
	root := map[string]any{"hasCompletedOnboarding": true}
	if raw, err := d.FS.ReadFile(ctx, jsonPath, 0); err == nil && len(raw) > 0 {
		if v, derr := serdejson.DecodeAny(string(raw)); derr == nil {
			if obj, isObj := v.(map[string]any); isObj {
				root = obj
			}
		}
	}
	root["hasCompletedOnboarding"] = true
	delete(root, "oauthAccount")
	out, err := serdejson.MarshalPrettySortedString(root)
	if err != nil {
		return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 的 .claude.json 無法寫入，拒絕啟動")
	}
	if err := d.FS.WriteFileAtomic(ctx, jsonPath, []byte(out+"\n"), 0o600); err != nil {
		return errors.New("拒絕啟動：Meta API 專用 CLAUDE_CONFIG_DIR 的 .claude.json 無法寫入，拒絕啟動")
	}
	if sourceDir != "" && sourceDir != managed {
		d.copySanitizedClaudeSettings(ctx, managed, sourceDir)
		d.linkClaudeMetaDirs(ctx, h, managed, sourceDir)
	}
	d.preserveDefaultClaudeConfigLocal(ctx, h, managed, home)
	return nil
}

func (d Deps) onlyMCPCredentials(ctx context.Context, path string) bool {
	raw, err := d.FS.ReadFile(ctx, path, 0)
	if err != nil {
		return false
	}
	return onlyMCPCredentialsBytes(raw)
}

func onlyMCPCredentialsBytes(raw []byte) bool {
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return false
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for k := range obj {
		if k != "mcpOAuth" {
			return false
		}
	}
	return true
}

func sanitizeClaudeMetaSettings(prevRaw, srcRaw []byte) ([]byte, bool) {
	var prevHooks any
	if len(prevRaw) > 0 {
		if v, derr := serdejson.DecodeAny(string(prevRaw)); derr == nil {
			if obj, isObj := v.(map[string]any); isObj {
				prevHooks = obj["hooks"]
			}
		}
	}
	obj := map[string]any{}
	if len(srcRaw) > 0 {
		v, derr := serdejson.DecodeAny(string(srcRaw))
		if derr != nil {
			return nil, false
		}
		src, isObj := v.(map[string]any)
		if !isObj {
			return nil, false
		}
		obj = src
	}
	delete(obj, "env")
	delete(obj, "apiKeyHelper")
	delete(obj, "model")
	if prevHooks != nil {
		if _, has := obj["hooks"]; !has {
			obj["hooks"] = prevHooks
		}
	}
	obj["availableModels"] = []any{muse.APIModelRealID, "opus"}
	out, err := serdejson.MarshalPrettySortedString(obj)
	if err != nil {
		return nil, false
	}
	return []byte(out + "\n"), true
}

func (d Deps) copySanitizedClaudeSettings(ctx context.Context, managed, sourceDir string) {
	dst := managed + "/settings.json"
	prevRaw, _ := d.FS.ReadFile(ctx, dst, 0)
	srcRaw, _ := d.FS.ReadFile(ctx, sourceDir+"/settings.json", 0)
	if len(srcRaw) > 0 {
		if v, derr := serdejson.DecodeAny(string(srcRaw)); derr != nil {
			logger.Warn("claude settings.json is not valid JSON; keeping the previous Meta API config dir settings")
			return
		} else if _, isObj := v.(map[string]any); !isObj {
			logger.Warn("claude settings.json is not an object; keeping the previous Meta API config dir settings")
			return
		}
	}
	out, ok := sanitizeClaudeMetaSettings(prevRaw, srcRaw)
	if !ok {
		return
	}
	if err := d.FS.WriteFileAtomic(ctx, dst, out, 0o600); err != nil {
		logger.Warn("sanitized claude settings could not be copied into the Meta API config dir", "error", err)
	}
}

func (d Deps) linkClaudeMetaDirs(ctx context.Context, h Host, managed, sourceDir string) {
	script := ""
	for _, name := range []string{"skills", "commands", "rules"} {
		src := sourceDir + "/" + name
		dst := managed + "/" + name
		if _, err := d.FS.Stat(ctx, dst); err == nil {
			continue
		}
		if _, err := d.FS.Stat(ctx, src); err != nil {
			continue
		}
		script += "[ -e " + hosts.SHQuote(src) + " ] && [ ! -e " + hosts.SHQuote(dst) + " ] && ln -s " + hosts.SHQuote(src) + " " + hosts.SHQuote(dst) + "\n"
	}
	if script == "" {
		return
	}
	run, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := d.Exec.Exec(run, h.Fence, script, nil); err != nil {
		logger.Warn("claude skills/commands links could not be created in the Meta API config dir", "error", err)
	}
}

func (d Deps) setDaemonURL(ctx context.Context, env map[string]string, host string, fence ports.HostFence) error {
	if host == localHost {
		env["AM_DAEMON_URL"] = "http://127.0.0.1:" + strconv.Itoa(int(d.Meta.ListenPort()))
		return nil
	}
	if url, ok := d.Hosts.DaemonURL(ctx, fence, d.Meta.ListenPort()); ok {
		env["AM_DAEMON_URL"] = url
		return nil
	}
	var expert bool
	if err := d.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM projects WHERE host=? AND mode='expert' AND deleted_at IS NULL)", host).Scan(db.StrictDests(&expert)...); err != nil {
		return err
	}
	if expert {
		return errors.New("主機 " + host + " 有 expert 專案，SSH_CONNECTION 缺失或格式無效，無法推得 daemon 位址；請檢查 SSH 連線或設定 daemon_url 覆寫")
	}
	return nil
}
