//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const l29CWD = "/home/user/zz-proj"

func (b *remoteBox) pretrust(kind, identity, cwd string) []string {
	bot := db.Bot{ID: "rb1", Kind: kind, EnvJSON: "{}"}
	if identity != "" {
		bot.Identity = &identity
	}
	return b.lcRun.peers.StartPreflight().Pretrust(context.Background(), bot, "gpu", cwd)
}

func (b *remoteBox) mustPretrust(identity, cwd string) {
	b.t.Helper()
	if errs := b.pretrust("claude", identity, cwd); len(errs) != 0 {
		b.t.Fatalf("預先信任失敗：%v", errs)
	}
}

func (b *remoteBox) claudeStore(identity string) string {
	return filepath.Join(b.home, ".claude-"+identity, ".claude.json")
}

func (b *remoteBox) trusted(store, cwd string) bool {
	b.t.Helper()
	projects, _ := b.json(store)["projects"].(map[string]any)
	entry, _ := projects[cwd].(map[string]any)
	return entry["hasTrustDialogAccepted"] == true
}

func TestSwitchingARemoteBotToANeverUsedIdentityPreTrustsItsConfigDir(t *testing.T) {
	b := newRemoteBox(t, "")
	b.mustPretrust("ra", l29CWD)
	if !b.trusted(b.claudeStore("ra"), l29CWD) {
		t.Fatal("ra 的設定檔沒有信任")
	}
	if b.exists(filepath.Join(b.home, ".claude-rb")) {
		t.Fatal("前提：rb 的目錄還不存在")
	}
	b.mustPretrust("rb", l29CWD)
	if !b.trusted(b.claudeStore("rb"), l29CWD) {
		t.Fatal("換過去的身份也要信任")
	}
	if b.exists(filepath.Join(b.home, ".claude.json")) {
		t.Fatal("寫到預設帳號的檔了")
	}
}

func TestRemotePreTrustKeepsTheRestOfTheFileAndSkipsWhenAlreadyTrusted(t *testing.T) {
	b := newRemoteBox(t, "")
	store := b.write("home/.claude-ra/.claude.json", `{"hasCompletedOnboarding":true,"oauthAccount":{"x":1},"projects":{"/other":{"allowedTools":["Bash"]}}}`)
	b.onScript(nil)
	b.mustPretrust("ra", l29CWD)
	v := b.json(store)
	if v["hasCompletedOnboarding"] != true || !reflect.DeepEqual(v["oauthAccount"], map[string]any{"x": 1.0}) {
		t.Fatalf("其他欄位要原樣：%v", v)
	}
	if got := v["projects"].(map[string]any)["/other"]; !reflect.DeepEqual(got, map[string]any{"allowedTools": []any{"Bash"}}) {
		t.Fatalf("別的專案要原樣：%v", got)
	}
	if !b.trusted(store, l29CWD) || b.sent("AM_TRUST_OK") != 1 {
		t.Fatalf("要寫一次並信任：writes=%d", b.sent("AM_TRUST_OK"))
	}
	b.mustPretrust("ra", l29CWD)
	if n := b.sent("AM_TRUST_OK"); n != 1 {
		t.Fatalf("已經信任了就不再寫：writes=%d", n)
	}
}

func TestRemotePreTrustDoesNotClobberAConcurrentWrite(t *testing.T) {
	b := newRemoteBox(t, "")
	store := b.write("home/.claude-ra/.claude.json", `{"numStartups":1}`)
	raced := false
	b.onScript(func(script string) string {
		if strings.Contains(script, "AM_TRUST_OK") && !raced {
			raced = true
			b.write("home/.claude-ra/.claude.json", `{"numStartups":2,"tipsHistory":{"a":1}}`)
		}
		return script
	})
	b.mustPretrust("ra", l29CWD)
	v := b.json(store)
	if v["numStartups"] != 2.0 || !reflect.DeepEqual(v["tipsHistory"], map[string]any{"a": 1.0}) {
		t.Fatalf("中途寫進去的要留著：%v", v)
	}
	if !b.trusted(store, l29CWD) || b.sent("AM_TRUST_OK") != 2 {
		t.Fatalf("重讀再合併後要信任：writes=%d", b.sent("AM_TRUST_OK"))
	}
}

func TestARemoteStoreThatKeepsChangingIsAWarningAndKeepsTheLastContent(t *testing.T) {
	b := newRemoteBox(t, "")
	store := b.write("home/.claude-ra/.claude.json", `{"n":""}`)
	n := ""
	b.onScript(func(script string) string {
		if strings.Contains(script, "AM_TRUST_OK") {
			n += "x"
			b.write("home/.claude-ra/.claude.json", `{"n":"`+n+`"}`)
		}
		return script
	})
	errs := b.pretrust("claude", "ra", l29CWD)
	if len(errs) != 1 || !strings.Contains(errs[0], "kept changing while pre-trusting it") {
		t.Fatalf("一直被改要回警告：%v", errs)
	}
	if got := b.read(store); got != `{"n":"xx"}` {
		t.Fatalf("只試兩次，而且留著最後寫的內容：%s", got)
	}
}

func TestAnAlreadyTrustedRemoteStoreCostsExactlyOneSSHRoundTrip(t *testing.T) {
	b := newRemoteBox(t, "")
	b.mustPretrust("ra", "/warm-up")
	b.onScript(nil)
	b.mustPretrust("ra", l29CWD)
	if n := b.sent(""); n != 2 {
		t.Fatalf("第一次是讀＋寫：%d", n)
	}
	b.onScript(nil)
	b.mustPretrust("ra", l29CWD)
	if n := b.sent(""); n != 1 {
		t.Fatalf("已經信任：只讀一趟，不再寫：%d", n)
	}
}

func TestTheRecordedKeyIsTheRemotePhysicalPathNotTheLiteralCWD(t *testing.T) {
	b := newRemoteBox(t, "")
	physical, link := filepath.Join(b.dir, "real-proj"), filepath.Join(b.dir, "link-proj")
	if err := os.Mkdir(physical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	b.mustPretrust("ra", link)
	if !b.trusted(b.claudeStore("ra"), physical) {
		t.Fatal("要寫 pwd -P 的結果")
	}
	projects := b.json(b.claudeStore("ra"))["projects"].(map[string]any)
	if len(projects) != 1 {
		t.Fatalf("不留字面路徑那個沒用的鍵：%v", projects)
	}
}

func TestARemoteCWDThatDoesNotExistYetIsRecordedVerbatim(t *testing.T) {
	b := newRemoteBox(t, "")
	b.mustPretrust("ra", "/no/such/dir/anywhere")
	if !b.trusted(b.claudeStore("ra"), "/no/such/dir/anywhere") {
		t.Fatal("目錄還不存在要照字面留著")
	}
}

func TestARemoteTrustWriteThatDiesBeforeTheRenameLeavesNoTempFile(t *testing.T) {
	b := newRemoteBox(t, "")
	store := b.write("home/.claude-ra/.claude.json", "{}")
	staged := filepath.Join(b.dir, "staged")
	b.onScript(func(script string) string {
		return strings.Replace(script, `mv -f "$T" "$F"`, `[ -f "$T" ] && : > '`+staged+`'; exit 1`, 1)
	})
	errs := b.pretrust("claude", "ra", l29CWD)
	if len(errs) != 1 {
		t.Fatalf("寫失敗要回警告：%v", errs)
	}
	if !b.exists(staged) {
		t.Fatal("前提：中斷時暫存檔已經寫好")
	}
	if strays := b.names(filepath.Dir(store), "am-trust"); len(strays) != 0 {
		t.Fatalf("暫存檔沒被 trap 收掉：%v", strays)
	}
	if got := b.read(store); got != "{}" {
		t.Fatalf("原檔被動到：%s", got)
	}
}

func TestATruncatedRemoteTrustReadIsAnErrorAndNeverOverwritesTheStore(t *testing.T) {
	b := newRemoteBox(t, "")
	const original = `{"numStartups":7}`
	store := b.write("home/.claude-ra/.claude.json", original)
	for name, reply := range map[string]string{
		"少了路徑":     "AM_SUM=missing\n",
		"少了 cksum": "AM_P=/a\n",
		"整個是空的":    "",
	} {
		b.onScript(func(script string) string {
			if strings.Contains(script, "AM_SUM=missing") {
				return "printf '%s' '" + reply + "'"
			}
			return script
		})
		errs := b.pretrust("claude", "ra", l29CWD)
		if len(errs) != 1 || !strings.Contains(errs[0], "reading "+store) {
			t.Fatalf("%s：要回讀取錯誤，不能當成空檔：%v", name, errs)
		}
		if b.sent("AM_TRUST_OK") != 0 || b.read(store) != original {
			t.Fatalf("%s：不可以寫：%s", name, b.read(store))
		}
	}
}

func TestARemoteStoreLargerThanTheOutputLimitIsNeverWrittenBackShort(t *testing.T) {
	b := newRemoteBox(t, "")
	original := strings.Repeat("# 使用者的註解\n", 600_000) + "model = \"tail\"\n"
	store := b.write("home/.codex/config.toml", original)
	errs := b.pretrust("codex", "", l29CWD)
	if len(errs) != 1 || !strings.Contains(errs[0], "truncated") {
		t.Fatalf("讀到截斷內容要回警告：%v", errs)
	}
	if b.read(store) != original {
		t.Fatal("截斷的內容被寫回去了")
	}
}

func TestAnUnreachableRemoteIsAWarningNotAFailure(t *testing.T) {
	b := newRemoteBox(t, "")
	b.write("down", "")
	errs := b.pretrust("claude", "ra", l29CWD)
	if len(errs) != 1 || !strings.Contains(errs[0], "Connection refused") {
		t.Fatalf("連不上要回一則警告：%v", errs)
	}
	if b.exists(filepath.Join(b.home, ".claude-ra")) {
		t.Fatal("連不上不會寫出半個檔")
	}
}

func TestRemotePreTrustResolvesSymlinksAndKeepsTheSymlink(t *testing.T) {
	b := newRemoteBox(t, "")
	target := b.write("home/dotfiles/claude.json", `{"numStartups": 1}`)
	store := b.claudeStore("ra")
	if err := os.MkdirAll(filepath.Dir(store), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, store); err != nil {
		t.Fatal(err)
	}
	b.mustPretrust("ra", l29CWD)
	if b.mode(store)&os.ModeSymlink == 0 {
		t.Fatal("symlink 被換成一般檔")
	}
	if !b.trusted(target, l29CWD) || b.json(target)["numStartups"] != 1.0 {
		t.Fatal("要寫進連結指到的檔並保留內容")
	}
}
