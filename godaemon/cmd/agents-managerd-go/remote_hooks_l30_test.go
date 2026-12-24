//go:build unix

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

const (
	l30StopHook   = "\n[codex]\nstop_hook = true\n"
	l30UserConfig = "# user-owned\n[projects.\"/x\"]\ntrust_level = \"trusted\"\n"
)

func (b *remoteBox) root() string {
	return filepath.Join(b.home, hosts.RemoteRootFor(b.instance, b.instance != ""))
}

func (b *remoteBox) startArgs(kind string, autoApprove int64, env map[string]string) []string {
	b.t.Helper()
	args, err := b.tryStartArgs(kind, autoApprove, env)
	if err != nil {
		b.t.Fatalf("遠端 %s 的啟動注入失敗：%v", kind, err)
	}
	return args
}

func (b *remoteBox) refusedStart(kind string) {
	b.t.Helper()
	if args, err := b.tryStartArgs(kind, 0, nil); err == nil || !strings.Contains(err.Error(), "refusing to start agy bot") {
		b.t.Fatalf("an agy bot must not start without its kill guard: args=%v err=%v", args, err)
	}
}

func (b *remoteBox) tryStartArgs(kind string, autoApprove int64, env map[string]string) ([]string, error) {
	b.t.Helper()
	ctx := context.Background()
	if err := b.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, `INSERT OR IGNORE INTO projects (id, path, label, host, created_at) VALUES ('rp','/p','p','gpu','t');
			INSERT OR IGNORE INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('rb1','rp','remote','`+kind+`','h','t')`)
		return err
	}); err != nil {
		b.t.Fatal(err)
	}
	return b.lcRun.run.Setup.InjectedArgs(ctx, db.Bot{ID: "rb1", ProjectID: "rp", Name: "remote", Kind: kind, HookToken: "h", EnvJSON: "{}", InjectHooks: 1, AutoApprove: autoApprove},
		db.Project{ID: "rp", Path: "/p", Label: "p", Host: "gpu"}, env)
}

func (b *remoteBox) trustStopHook() (int, map[string]any) {
	b.t.Helper()
	unhandled := depstest.Live(b.t, deps.Deps{DB: b.conn, DataDir: b.opts.dataDir, UIToken: auth.Fixed(supUIToken)})
	b.t.Cleanup(func() {
		if seen := unhandled.Seen(); len(seen) != 0 {
			b.t.Errorf("requests that reached no Go handler: %v", seen)
		}
	})
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/codex/stop-hook/trust", strings.NewReader(`{"host":"gpu"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AM-Token", supUIToken)
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		b.t.Fatalf("%d %s：%v", w.Code, w.Body.String(), err)
	}
	return w.Code, body
}

func (b *remoteBox) agyFiles() (hooks, settings, dispatcher string) {
	return filepath.Join(b.home, ".gemini/config/hooks.json"), filepath.Join(b.home, ".gemini/antigravity-cli/settings.json"), filepath.Join(b.root(), agy.DispatchSH)
}

func (b *remoteBox) codexFiles() (hooks, config, command string) {
	return filepath.Join(b.home, ".codex/hooks.json"), filepath.Join(b.home, ".codex/config.toml"), hosts.SHQuote(filepath.Join(b.root(), "codex-hook.sh"))
}

func (b *remoteBox) groups(event string) []any {
	b.t.Helper()
	hooks, _, _ := b.codexFiles()
	table, _ := b.json(hooks)["hooks"].(map[string]any)
	out, _ := table[event].([]any)
	return out
}

func l30Group(command string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": 5.0}}}
}

func l30HooksJSON(t *testing.T, events map[string][]any) string {
	t.Helper()
	out, err := json.Marshal(map[string]any{"note": "keep", "hooks": events})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func l30TrustEntry(key, hash string) string {
	return "[hooks.state.\"" + key + "\"]\ntrusted_hash = \"" + hash + "\"\n"
}

func TestARemoteAgyStartWritesTheDispatcherAndMergesOnlyOurKeysIntoTheUsersFiles(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, settings, dispatcher := b.agyFiles()
	const other = `{"enabled":true,"Stop":[{"type":"command","command":"/home/u/mine.sh","timeout":3}]}`
	b.write("home/.gemini/config/hooks.json", `{"my-hook":`+other+`,"note":"keep"}`)
	b.write("home/.gemini/antigravity-cli/settings.json", `{"trustedWorkspaces":["/work/a"],"toolPermission":"request-review"}`)
	if args := b.startArgs("agy", 1, nil); !slices.Equal(args, append([]string{"--dangerously-skip-permissions", "--no-server"}, agy.SessionSettingsArgs(dispatcher)...)) {
		t.Fatalf("agy gets the permission flag, --no-server and the per-run status line: %v", args)
	}
	if !b.exists(filepath.Join(b.root(), "bots/rb1/hook.sh")) || b.mode(dispatcher).Perm() != 0o700 {
		t.Fatal("hook.sh 要在，dispatcher 要是 0700")
	}
	h := b.json(hooks)
	var want any
	if err := json.Unmarshal([]byte(other), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(h["my-hook"], want) || h["note"] != "keep" || len(h) != 3 {
		t.Fatalf("別的具名 hook 要原樣：%v", h)
	}
	ours := h["agents-manager-"+b.instance].(map[string]any)
	for _, event := range []string{"SessionStart", "PreInvocation", "Stop"} {
		if got := ours[event].([]any)[0].(map[string]any)["command"]; got != hosts.SHQuote(dispatcher)+" "+event {
			t.Fatalf("%s = %v", event, got)
		}
	}
	s := b.json(settings)
	if !reflect.DeepEqual(s["trustedWorkspaces"], []any{"/work/a"}) || s["toolPermission"] != "request-review" {
		t.Fatalf("使用者的設定要原樣：%v", s)
	}
	if _, ok := s["statusLine"]; ok {
		t.Fatalf("the status line rides on --settings, not the user's file: %v", s)
	}
	b.onScript(nil)
	b.startArgs("agy", 1, nil)
	if n := b.sent("AM_UPDATE_OK"); n != 0 {
		t.Fatalf("已經對了就不重寫：%d", n)
	}
}

func TestARemoteAgyStartCreatesPrivateFilesAndKeepsAUsersOwnStatusLine(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, settings, dispatcher := b.agyFiles()
	const mine = `{"statusLine":{"type":"command","command":"/home/u/mine-status.sh"}}`
	b.write("home/.gemini/antigravity-cli/settings.json", mine)
	if args := b.startArgs("agy", 0, nil); !slices.Equal(args, append([]string{"--no-server"}, agy.SessionSettingsArgs(dispatcher)...)) {
		t.Fatalf("without auto-approve: --no-server and the per-run status line: %v", args)
	}
	if b.mode(hooks).Perm() != 0o600 {
		t.Fatalf("新檔要是 0600：%v", b.mode(hooks))
	}
	if got := b.read(settings); got != mine {
		t.Fatalf("使用者的 statusLine 一個字不改：%s", got)
	}
}

func TestARemoteAgyStartIsRefusedOnABrokenHooksFileWithoutOverwritingIt(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, settings, dispatcher := b.agyFiles()
	b.write("home/.gemini/config/hooks.json", "{ not json")
	b.refusedStart("agy")
	if b.read(hooks) != "{ not json" || b.exists(settings) {
		t.Fatal("讀不懂的檔不覆寫，後面的檔也不寫")
	}
	if n := b.sent("F=" + hosts.SHQuote(hooks) + "\n"); n != 1 {
		t.Fatalf("預檢應讀取一次 hooks.json，實際收到 %d 次", n)
	}
	if b.sent("AM_AGY_DISPATCH_OK") != 0 || b.exists(dispatcher) || b.sent("AM_UPDATE_OK") != 0 {
		t.Fatal("預檢失敗後不可安裝 dispatcher 或寫入設定檔")
	}
}

func TestEachInstanceGetsItsOwnRemoteAgyDispatcherAndHookName(t *testing.T) {
	b := newRemoteBox(t, "")
	b.startArgs("agy", 0, nil)
	official := &runwire.Base{RT: &b.rt, Auth: b.lcRun.run.Base.Auth}
	b.write(filepath.Join("home", hosts.RemoteRoot, killguard.RemoteSH), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(b.home, hosts.RemoteRoot, killguard.RemoteSH), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := official.RemoteAgy(b.fence()).Install(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	hooks, _, dispatcher := b.agyFiles()
	h := b.json(hooks)
	for name, path := range map[string]string{"agents-manager-" + b.instance: dispatcher, "agents-manager": filepath.Join(b.home, hosts.RemoteRoot, agy.DispatchSH)} {
		entry, _ := h[name].(map[string]any)
		if entry == nil || !b.exists(path) || !strings.Contains(entry["Stop"].([]any)[0].(map[string]any)["command"].(string), path) {
			t.Fatalf("各實例一個具名 hook 與 dispatcher：%s %v", name, h)
		}
	}
}

func TestARemoteAgyIdentityHomeGetsItsOwnHooksWhileTheDispatcherStaysInTheRealHome(t *testing.T) {
	b := newRemoteBox(t, "")
	shadow := filepath.Join(b.dir, "identity")
	b.startArgs("agy", 0, map[string]string{"HOME": shadow})
	hooks, _, dispatcher := b.agyFiles()
	if !b.exists(dispatcher) || !b.exists(filepath.Join(shadow, ".gemini/config/hooks.json")) || b.exists(filepath.Join(shadow, ".gemini/antigravity-cli/settings.json")) {
		t.Fatal("dispatcher 在真的家目錄，設定檔在身份的家目錄")
	}
	if b.exists(hooks) {
		t.Fatal("不可以寫到真的家目錄的 hooks.json")
	}
}

func TestARemoteHooksFileChangedBetweenReadAndWriteIsReadAgain(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, _, _ := b.agyFiles()
	b.write("home/.gemini/config/hooks.json", `{"old":1}`)
	raced := false
	b.onScript(func(script string) string {
		if strings.Contains(script, "AM_UPDATE_OK") && strings.Contains(script, "/hooks.json") && !raced {
			raced = true
			b.write("home/.gemini/config/hooks.json", `{"added-meanwhile":2}`)
		}
		return script
	})
	b.startArgs("agy", 0, nil)
	h := b.json(hooks)
	if h["added-meanwhile"] != 2.0 || h["agents-manager-"+b.instance] == nil || len(h) != 2 {
		t.Fatalf("中途寫進去的要留著，再合併我們的：%v", h)
	}
}

func TestARemoteAgyInstallStopsWritingWhenTheHostIsReplacedMidway(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, settings, _ := b.agyFiles()
	b.write("home/.gemini/config/hooks.json", `{"mine":1}`)
	b.onScript(func(script string) string {
		if strings.Contains(script, "AM_UPDATE_OK") {
			b.hosts.auth.Reconnect("gpu")
		}
		return script
	})
	b.refusedStart("agy")
	if b.sent("AM_UPDATE_OK") != 1 {
		t.Fatalf("前提：要走到第一次寫入才換代：%d", b.sent("AM_UPDATE_OK"))
	}
	if b.read(hooks) != `{"mine":1}` || b.exists(settings) {
		t.Fatal("主機換代後不可以再寫")
	}
}

func TestTrustingTheRemoteStopHookBacksUpFirstAndAddsOnlyOurEntries(t *testing.T) {
	b := newRemoteBox(t, l30StopHook)
	hooks, cfg, command := b.codexFiles()
	b.write("home/.codex/config.toml", l30UserConfig)
	user := map[string][]any{"Stop": {l30Group("user-stop")}, "SessionStart": {l30Group("user-start")}}
	b.write("home/.codex/hooks.json", l30HooksJSON(t, user))
	checked := false
	b.onScript(func(script string) string {
		if !checked && strings.Contains(script, "AM_UPDATE_OK") {
			checked = true
			if baks := b.names(filepath.Dir(cfg), "config.toml.am-bak-"); len(baks) != 1 || b.read(filepath.Join(filepath.Dir(cfg), baks[0])) != l30UserConfig {
				t.Errorf("第一次寫入之前就要有原內容的備份：%v", baks)
			}
		}
		return script
	})
	code, body := b.trustStopHook()
	if code != http.StatusOK || body["status"] != "trusted" || body["kill_guard"] != "trusted" {
		t.Fatalf("%d %v", code, body)
	}
	if !checked {
		t.Fatal("前提：確實有寫入")
	}
	if !reflect.DeepEqual(b.groups("Stop"), []any{l30Group("user-stop"), l30Group(command)}) ||
		!reflect.DeepEqual(b.groups("SessionStart"), []any{l30Group("user-start"), l30Group(command)}) ||
		!reflect.DeepEqual(b.groups("UserPromptSubmit"), []any{l30Group(command)}) || b.json(hooks)["note"] != "keep" {
		t.Fatalf("只在使用者的群組後面加我們的：%s", b.read(hooks))
	}
	text := b.read(cfg)
	if !strings.HasPrefix(text, l30UserConfig) {
		t.Fatalf("使用者寫的要逐字留著：%q", text)
	}
	if got, _ := codexhook.RecordedTrustedHash(text, hooks+":stop:1:0"); got != codexhook.TrustHash("stop", command) {
		t.Fatalf("只信任我們那一項的精確雜湊：%q", got)
	}
	if strings.Contains(text, ":stop:0:0") || strings.Contains(text, ":session_start:0:0") {
		t.Fatalf("不可以替使用者的 hook 加信任：%s", text)
	}
	if b.mode(hooks).Perm() != 0o600 {
		t.Fatalf("hooks.json 要是 0600：%v", b.mode(hooks))
	}
	if len(b.names(filepath.Dir(cfg), "hooks.json.am-observe-bak-")) == 0 || len(b.names(filepath.Dir(cfg), "config.toml.am-observe-bak-")) == 0 {
		t.Fatal("加觀察事件之前兩個檔都要備份")
	}
}

func TestAFailedRemoteTrustWriteNeverLeavesAnUntrustedHandlerBehind(t *testing.T) {
	b := newRemoteBox(t, l30StopHook)
	hooks, _, command := b.codexFiles()
	b.write("home/.codex/hooks.json", l30HooksJSON(t, map[string][]any{"Stop": {l30Group("user-stop")}}))
	failed := false
	b.onScript(func(script string) string {
		if strings.Contains(script, "AM_UPDATE_OK") && strings.Contains(script, "/config.toml") && strings.Contains(script, hooks+":stop:") {
			failed = true
			return "echo disk full >&2; exit 1"
		}
		return script
	})
	code, body := b.trustStopHook()
	if code != http.StatusConflict || body["error"] != "stop_hook_not_trustable" || !failed {
		t.Fatalf("%d %v failed=%v", code, body, failed)
	}
	if !reflect.DeepEqual(b.groups("Stop"), []any{l30Group("user-stop")}) || strings.Contains(b.read(hooks), strings.Trim(command, "'")) {
		t.Fatalf("信任沒寫成就不可以先註冊 handler：%s", b.read(hooks))
	}
}

func TestARemoteCodexStartNeverRegistersAnUntrustedStopGroup(t *testing.T) {
	b := newRemoteBox(t, l30StopHook)
	hooks, cfg, _ := b.codexFiles()
	b.write("home/.codex/config.toml", l30UserConfig)
	original := l30HooksJSON(t, map[string][]any{"Stop": {l30Group("user-stop")}})
	b.write("home/.codex/hooks.json", original)
	b.startArgs("codex", 0, nil)
	if b.read(hooks) != original || b.read(cfg) != l30UserConfig {
		t.Fatal("使用者還沒信任之前不註冊也不改檔")
	}
	if b.mode(filepath.Join(b.root(), "codex-hook.sh")).Perm() != 0o700 {
		t.Fatal("dispatcher 還是要寫，0700")
	}
}

func TestATrustedRemoteHandlerIsKeptOnStartAndRemovedWithABackupWhenDisabled(t *testing.T) {
	b := newRemoteBox(t, l30StopHook)
	hooks, cfg, command := b.codexFiles()
	b.write("home/.codex/config.toml", l30UserConfig)
	user := map[string][]any{"Stop": {l30Group("user-stop")}, "SessionStart": {l30Group("user-start")}}
	b.write("home/.codex/hooks.json", l30HooksJSON(t, user))
	if code, body := b.trustStopHook(); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	installedHooks, installedConfig := b.read(hooks), b.read(cfg)
	b.startArgs("codex", 0, nil)
	if b.read(hooks) != installedHooks || b.read(cfg) != installedConfig {
		t.Fatal("已信任且開著：原樣保留")
	}
	if err := b.hosts.cfg.Update(context.Background(), func(c *config.Config) error { c.Codex.StopHook = false; return nil }); err != nil {
		t.Fatal(err)
	}
	b.startArgs("codex", 0, nil)
	if !reflect.DeepEqual(b.groups("Stop"), user["Stop"]) || !reflect.DeepEqual(b.groups("SessionStart"), user["SessionStart"]) || len(b.groups("UserPromptSubmit")) != 0 {
		t.Fatalf("關掉後只拿掉我們的：%s", b.read(hooks))
	}
	text := b.read(cfg)
	if !strings.HasPrefix(text, l30UserConfig) || strings.Contains(text, ":stop:") || strings.Contains(text, ":session_start:") || strings.Contains(text, ":user_prompt_submit:") {
		t.Fatalf("使用者的內容留著、我們的信任項拿掉：%s", text)
	}
	baks := b.names(filepath.Dir(hooks), "hooks.json.am-bak-")
	if len(baks) != 1 || !strings.Contains(b.read(filepath.Join(filepath.Dir(hooks), baks[0])), strings.Trim(command, "'")) {
		t.Fatalf("移除前要備份還有我們 handler 的 hooks.json：%v", baks)
	}
}

func TestATrustedRemoteHandlerSurvivesAStartWhoseInstallFails(t *testing.T) {
	b := newRemoteBox(t, l30StopHook)
	hooks, cfg, _ := b.codexFiles()
	if code, body := b.trustStopHook(); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	installedHooks, installedConfig := b.read(hooks), b.read(cfg)
	b.onScript(func(script string) string {
		if strings.Contains(script, "AM_CODEX_DISPATCH_OK") {
			return "echo disk full >&2; exit 1"
		}
		return script
	})
	b.startArgs("codex", 0, nil)
	if b.sent("AM_CODEX_DISPATCH_OK") != 1 {
		t.Fatal("前提：安裝要失敗在寫 dispatcher")
	}
	if b.read(hooks) != installedHooks || b.read(cfg) != installedConfig {
		t.Fatal("安裝失敗時，已信任的 handler 與信任項要留著")
	}
}

func TestRemovingOurMiddleRemoteGroupKeepsLaterGroupsAndTheirTrustKeys(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, cfg, command := b.codexFiles()
	b.write("home/.codex/hooks.json", l30HooksJSON(t, map[string][]any{"Stop": {l30Group("user-first"), l30Group(command), l30Group("user-last")}}))
	ourKey, lastKey := hooks+":stop:1:0", hooks+":stop:2:0"
	last := l30TrustEntry(lastKey, "sha256:user-last")
	original := l30UserConfig + l30TrustEntry(ourKey, codexhook.TrustHash("stop", command)) + last
	b.write("home/.codex/config.toml", original)
	b.startArgs("codex", 0, nil)
	if want := []any{l30Group("user-first"), map[string]any{"hooks": []any{}}, l30Group("user-last")}; !reflect.DeepEqual(b.groups("Stop"), want) {
		t.Fatalf("中間的群組只清空、不刪，後面的位置才不會移動：%v", b.groups("Stop"))
	}
	if got := b.read(cfg); !strings.HasPrefix(got, l30UserConfig) || !strings.Contains(got, last) || strings.Contains(got, ourKey) {
		t.Fatalf("只拿掉我們的信任鍵：%s", got)
	}
	if baks := b.names(filepath.Dir(cfg), "config.toml.am-bak-"); len(baks) != 1 || b.read(filepath.Join(filepath.Dir(cfg), baks[0])) != original {
		t.Fatalf("改 config.toml 之前要備份原內容：%v", baks)
	}
}

func TestAnUntrustedRemoteLeftoverOfOursIsRemovedEvenWhenTheHookIsEnabled(t *testing.T) {
	b := newRemoteBox(t, l30StopHook)
	_, _, command := b.codexFiles()
	b.write("home/.codex/hooks.json", l30HooksJSON(t, map[string][]any{"Stop": {l30Group("user-only"), l30Group(command)}}))
	b.startArgs("codex", 0, nil)
	if !reflect.DeepEqual(b.groups("Stop"), []any{l30Group("user-only")}) {
		t.Fatalf("沒信任的殘留要移除，尾端整組刪掉：%v", b.groups("Stop"))
	}
}

func TestANonCanonicalRemoteGroupWithOurCommandIsNeverTouched(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, _, command := b.codexFiles()
	edited := l30Group(command)
	edited["hooks"].([]any)[0].(map[string]any)["timeout"] = 60
	original := l30HooksJSON(t, map[string][]any{"Stop": {edited}})
	b.write("home/.codex/hooks.json", original)
	b.startArgs("codex", 0, nil)
	if b.read(hooks) != original || len(b.names(filepath.Dir(hooks), "am-bak")) != 0 {
		t.Fatalf("使用者改過的群組不動：%s", b.read(hooks))
	}
}

func TestRemoteCodexHookWritesStopWhenTheHostIsReplacedMidway(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, cfg, command := b.codexFiles()
	originalHooks := l30HooksJSON(t, map[string][]any{"Stop": {l30Group(command)}})
	originalConfig := l30UserConfig + l30TrustEntry(hooks+":stop:0:0", codexhook.TrustHash("stop", command))
	replaced := false
	replaceAtFirstWrite := func(script string) string {
		if !replaced && strings.Contains(script, "AM_UPDATE_OK") {
			replaced = true
			b.hosts.auth.Reconnect("gpu")
		}
		return script
	}
	for name, write := range map[string]func(){
		"移除": func() { b.startArgs("codex", 0, nil) },
		"信任": func() {
			if code, body := b.trustStopHook(); code != http.StatusConflict || !strings.Contains(body["detail"].(string), "stale host fence") {
				t.Errorf("換代要回 409：%d %v", code, body)
			}
		},
	} {
		b.write("home/.codex/hooks.json", originalHooks)
		b.write("home/.codex/config.toml", originalConfig)
		replaced = false
		b.onScript(replaceAtFirstWrite)
		write()
		if !replaced {
			t.Fatalf("%s：前提：要走到第一次寫入", name)
		}
		if b.read(hooks) != originalHooks || b.read(cfg) != originalConfig {
			t.Fatalf("%s：主機換代後不可以再寫：%s\n%s", name, b.read(hooks), b.read(cfg))
		}
	}
}

func TestARemoteHookFileBehindASymlinkIsUpdatedInPlace(t *testing.T) {
	b := newRemoteBox(t, "")
	hooks, _, _ := b.agyFiles()
	target := b.write("home/dotfiles/hooks.json", `{"mine":1}`)
	if err := os.MkdirAll(filepath.Dir(hooks), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, hooks); err != nil {
		t.Fatal(err)
	}
	b.startArgs("agy", 0, nil)
	if b.mode(hooks)&os.ModeSymlink == 0 || b.json(target)["mine"] != 1.0 || b.json(target)["agents-manager-"+b.instance] == nil {
		t.Fatal("要寫進連結指到的檔並保留 symlink")
	}
}
