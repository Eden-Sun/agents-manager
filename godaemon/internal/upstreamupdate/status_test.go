package upstreamupdate

import (
	"reflect"
	"strings"
	"testing"
)

func sp(s string) *string { return &s }

func val(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func disk(host, line string) Disk { return Disk{Host: host, Line: Ok(line)} }

func has(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Fatalf("%q lacks %q", text, w)
		}
	}
}

func lacks(t *testing.T, text string, bans ...string) {
	t.Helper()
	for _, b := range bans {
		if strings.Contains(text, b) {
			t.Fatalf("%q must not contain %q", text, b)
		}
	}
}

func behind(s Status) []bool {
	out := make([]bool, len(s.Hosts))
	for i, h := range s.Hosts {
		out[i] = h.Behind
	}
	return out
}

func TestClaudePendingFromRequiresASourceAndTargetPair(t *testing.T) {
	t.Parallel()
	if _, ok := ClaudePendingFrom(ClaudePendingText(nil, "2.1.284")); ok {
		t.Fatal("a notice without a source has no from")
	}
	if from, ok := ClaudePendingFrom(ClaudePendingText(sp("2.1.281"), "2.1.284")); !ok || from != "2.1.281" {
		t.Fatalf("from = %q, %v", from, ok)
	}
}

func TestNpmNewerThanDiskIsAnUpdate(t *testing.T) {
	t.Parallel()
	s := BuildStatus("claude", Ok("2.1.283"), []Disk{disk("local", "2.1.281 (Claude Code)")}, nil)
	if !s.HasUpdate || !s.Hosts[0].Behind {
		t.Fatalf("%+v", s)
	}
	if val(s.LatestVersion) != "2.1.283" || val(s.Hosts[0].InstalledVersion) != "2.1.281" {
		t.Fatalf("%+v", s)
	}
	if !ShouldNotify(s, nil) {
		t.Fatal("must notify")
	}
	text := NoticeText(s)
	has(t, text, "2.1.283", "local：2.1.281 → 2.1.283", "裝到每台都相同", "claude install 2.1.283")
	lacks(t, text, "背景更新", "claude update")
}

func TestSameOrOlderUpstreamIsNotAnUpdate(t *testing.T) {
	t.Parallel()
	same := BuildStatus("claude", Ok("2.1.283"), []Disk{disk("local", "2.1.283 (Claude Code)")}, nil)
	if same.HasUpdate || ShouldNotify(same, nil) {
		t.Fatalf("%+v", same)
	}
	older := BuildStatus("claude", Ok("2.1.281"), []Disk{disk("local", "2.1.283 (Claude Code)")}, nil)
	if older.HasUpdate || ShouldNotify(older, nil) {
		t.Fatalf("%+v", older)
	}
}

func TestClaudeHostVersionMismatchUsesOneFleetTargetAndListsEveryHost(t *testing.T) {
	t.Parallel()
	disks := []Disk{disk("local", "2.1.284"), disk("mac_builder", "2.1.281"), {Host: "offline", Line: Failed("timeout")}}
	s := BuildStatus("claude", Ok("2.1.283"), disks, nil)
	if !s.HasUpdate {
		t.Fatal("版本不一致也要持續提示")
	}
	if val(s.LatestVersion) != "2.1.283" || val(s.TargetVersion) != "2.1.284" {
		t.Fatalf("最高已安裝版成為共同目標: %+v", s)
	}
	if !reflect.DeepEqual(behind(s), []bool{false, true, true}) {
		t.Fatalf("behind = %v", behind(s))
	}
	has(t, NoticeText(s), "local：2.1.284 → 2.1.284", "mac_builder：2.1.281 → 2.1.284", "offline：timeout → 2.1.284", "claude install 2.1.284")
}

func TestVersionsCompareNumericallyNotAsStrings(t *testing.T) {
	t.Parallel()
	if !BuildStatus("codex", Ok("0.9.10"), []Disk{disk("local", "codex-cli 0.9.9")}, nil).HasUpdate {
		t.Fatal("0.9.10 is newer than 0.9.9")
	}
	if BuildStatus("codex", Ok("0.9.9"), []Disk{disk("local", "codex-cli 0.9.10")}, nil).HasUpdate {
		t.Fatal("0.9.9 is older than 0.9.10")
	}
}

func TestAnyHostBehindIsAnUpdateAndTheNoticeNamesIt(t *testing.T) {
	t.Parallel()
	s := BuildStatus("codex", Ok("0.157.0"), []Disk{disk("local", "codex-cli 0.157.0"), disk("m2", "codex-cli 0.156.1")}, nil)
	if !s.HasUpdate || s.Hosts[0].Behind || !s.Hosts[1].Behind {
		t.Fatalf("%+v", s)
	}
	text := NoticeText(s)
	has(t, text, "m2 磁碟上是 0.156.1", "需先安裝")
	lacks(t, text, "local")
}

func TestDedupNotifiesEachUpstreamVersionOnce(t *testing.T) {
	t.Parallel()
	s := BuildStatus("claude", Ok("2.1.283"), []Disk{disk("local", "2.1.281")}, nil)
	for last, want := range map[string]bool{"": true, "2.1.282": true, "2.1.283": false, "2.1.284": false} {
		var arg *string
		if last != "" {
			arg = sp(last)
		}
		if ShouldNotify(s, arg) != want {
			t.Errorf("last notified %q: want %v", last, want)
		}
	}
}

func TestAnUnreachableUpstreamIsAnExplicitError(t *testing.T) {
	t.Parallel()
	s := BuildStatus("claude", Failed("連不上 npm registry：timeout"), []Disk{disk("local", "2.1.281")}, nil)
	if s.LatestVersion != nil || s.HasUpdate || ShouldNotify(s, nil) {
		t.Fatalf("%+v", s)
	}
	if val(s.Error) != "連不上 npm registry：timeout" {
		t.Fatal(val(s.Error))
	}
	has(t, ErrorText(s), "claude", "npm registry", "timeout")
}

func TestNpmLatestReadsTheVersionField(t *testing.T) {
	t.Parallel()
	if v, err := NpmLatest(`{"name":"@anthropic-ai/claude-code","version":"2.1.283","dist":{}}`); err != nil || v != "2.1.283" {
		t.Fatalf("%q, %v", v, err)
	}
	for _, bad := range []string{`{"name":"x"}`, "<html>rate limited</html>", `{"version":"2.2.0-beta.1"}`} {
		if _, err := NpmLatest(bad); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
}

func TestCodexLatestIsTheHighestStableRelease(t *testing.T) {
	t.Parallel()
	raw := `[
          {"tag_name":"rust-v0.157.0-alpha.2","prerelease":true,"draft":false,"body":"nope"},
          {"tag_name":"rust-v0.156.1","prerelease":false,"draft":false,"body":"- older"},
          {"tag_name":"rust-v0.157.0","prerelease":false,"draft":false,"body":"- newest"},
          {"tag_name":"rust-v0.99.0","prerelease":false,"draft":false,"body":"- ancient"}
        ]`
	md, err := CodexReleasesToMD(raw)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := CodexLatest(md); err != nil || v != "0.157.0" {
		t.Fatalf("%q, %v", v, err)
	}
	if _, err := CodexLatest(""); err == nil {
		t.Fatal("an empty changelog has no release")
	}
}

func TestHerdrLatestIsTheHighestStableRelease(t *testing.T) {
	t.Parallel()
	raw := `[
          {"tag_name":"v1.0.0","prerelease":false,"draft":true,"body":"草稿"},
          {"tag_name":"v0.10.0-rc.1","prerelease":true,"draft":false,"body":"預發布"},
          {"tag_name":"v0.9.3","prerelease":false,"draft":false,"body":"- codex idle"},
          {"tag_name":"v0.9.10","prerelease":false,"draft":false,"body":"- 數值比較"},
          {"tag_name":"v0.9.2","prerelease":false,"draft":false,"body":"- events_lost"}
        ]`
	if v, err := HerdrLatest(raw); err != nil || v != "0.9.10" {
		t.Fatalf("%q, %v", v, err)
	}
	for _, bad := range []string{"[]", `{"message":"API rate limit exceeded"}`} {
		if _, err := HerdrLatest(bad); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
}

func TestHerdrBehindUpstreamNamesTheHostAndWarnsAboutTheRestart(t *testing.T) {
	t.Parallel()
	s := BuildStatus("herdr", Ok("0.9.3"), []Disk{disk("local", "herdr 0.9.1"), disk("mac_builder", "herdr 0.9.3")}, nil)
	if !s.HasUpdate || !s.Hosts[0].Behind || s.Hosts[1].Behind {
		t.Fatalf("%+v", s)
	}
	if val(s.TargetVersion) != "0.9.3" || val(s.Hosts[0].InstalledVersion) != "0.9.1" || s.SourceURL != "https://github.com/herdrdev/herdr/releases" {
		t.Fatalf("%+v", s)
	}
	text := NoticeText(s)
	has(t, text, "herdr 上游有新版 0.9.3", "local 是 0.9.1", "重啟 herdr server")
	lacks(t, text, "mac_builder")
	same := BuildStatus("herdr", Ok("0.9.3"), []Disk{disk("local", "herdr 0.9.3")}, nil)
	if same.HasUpdate || ShouldNotify(same, nil) {
		t.Fatalf("%+v", same)
	}
	has(t, ErrorText(BuildStatus("herdr", Failed("GitHub releases 回 HTTP 403"), []Disk{disk("local", "herdr 0.9.1")}, nil)), "GitHub releases")
}

func TestGrokLatestReadsTheStablePointerAndRefusesAnythingElse(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"1.0.47\n": "1.0.47", "  v1.0.47  ": "1.0.47"} {
		if v, err := GrokLatest(in); err != nil || v != want {
			t.Errorf("%q → %q, %v", in, v, err)
		}
	}
	for _, bad := range []string{"", "1.0.47-alpha.2", "<!doctype html><title>404</title>", "latest", "1.0.47+build5"} {
		if _, err := GrokLatest(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestAGrokHostBehindTheStableReleaseIsAnUpdateWithTheOfficialCommand(t *testing.T) {
	t.Parallel()
	s := BuildStatus("grok", Ok("1.0.47"), []Disk{disk("local", "grok 1.0.46 (2765805b9442)"), disk("mac_builder", "grok 1.0.47 (abcdef012345)")}, nil)
	if !s.HasUpdate || !s.Hosts[0].Behind || s.Hosts[1].Behind {
		t.Fatalf("%+v", s)
	}
	if val(s.Hosts[0].InstalledVersion) != "1.0.46" || val(s.TargetVersion) != "1.0.47" {
		t.Fatalf("`(commit)` 後綴不是版本的一部分: %+v", s)
	}
	text := NoticeText(s)
	has(t, text, "grok", "1.0.47", "local 磁碟上是 1.0.46", "grok update")
	lacks(t, text, "mac_builder")
	upToDate := BuildStatus("grok", Ok("1.0.46"), []Disk{disk("local", "grok 1.0.46 (2765805b9442)")}, nil)
	if upToDate.HasUpdate || ShouldNotify(upToDate, nil) {
		t.Fatalf("%+v", upToDate)
	}
	failed := BuildStatus("grok", Failed("GCS 回 HTTP 503"), []Disk{disk("local", "grok 1.0.46")}, nil)
	if failed.HasUpdate {
		t.Fatalf("%+v", failed)
	}
	has(t, ErrorText(failed), "GCS 回 HTTP 503")
	lacks(t, ErrorText(failed), "npm")
}

func TestAnAgyHostBehindTheManifestIsAnUpdateAndAnEqualOneIsLatest(t *testing.T) {
	t.Parallel()
	s := BuildStatus("agy", Ok("1.4.5"), []Disk{disk("local", "1.4.5"), disk("mac_builder", "1.4.2")}, nil)
	if !s.HasUpdate || s.Hosts[0].Behind || !s.Hosts[1].Behind || val(s.TargetVersion) != "1.4.5" {
		t.Fatalf("%+v", s)
	}
	text := NoticeText(s)
	has(t, text, "agy 上游有新版 1.4.5", "mac_builder 磁碟上是 1.4.2", "更新檢查")
	lacks(t, text, "local", "agy update", "agy install")
	latest := BuildStatus("agy", Ok("1.4.5"), []Disk{disk("local", "1.4.5"), disk("mac_builder", "1.4.5")}, nil)
	if latest.HasUpdate || ShouldNotify(latest, nil) {
		t.Fatal("2026-10-23 兩台都在 1.4.5：已是最新")
	}
	if BuildStatus("agy", Ok("1.4.4"), []Disk{disk("local", "1.4.5")}, nil).HasUpdate {
		t.Fatal("a disk newer than upstream is not an update")
	}
	failed := BuildStatus("agy", Failed("官方 manifest 回 503"), []Disk{disk("local", "1.4.2")}, nil)
	if failed.HasUpdate {
		t.Fatalf("%+v", failed)
	}
	has(t, ErrorText(failed), "agy 官方 manifest")
	lacks(t, ErrorText(failed), "GitHub")
	museS := BuildStatus("muse", Ok("1.4.28"), []Disk{disk("local", "1.4.28"), disk("mac_builder", "1.4.27")}, nil)
	if !museS.HasUpdate || museS.Hosts[0].Behind || !museS.Hosts[1].Behind || val(museS.TargetVersion) != "1.4.28" || museS.SourceURL != "https://api.meta.ai/muse-code/channels/muse-stable" {
		t.Fatalf("%+v", museS)
	}
	text = NoticeText(museS)
	has(t, text, "muse 上游有新版 1.4.28", "mac_builder 磁碟上是 1.4.27", "下載約 450 MB")
	lacks(t, text, "local", "muse update", "muse install")
	museLatest := BuildStatus("muse", Ok("1.4.28"), []Disk{disk("local", "1.4.28")}, nil)
	if museLatest.HasUpdate || ShouldNotify(museLatest, nil) {
		t.Fatalf("%+v", museLatest)
	}
	museFailed := BuildStatus("muse", Failed("channel 回 HTTP 503"), []Disk{disk("local", "1.4.27")}, nil)
	if museFailed.HasUpdate {
		t.Fatalf("%+v", museFailed)
	}
	has(t, ErrorText(museFailed), "muse-stable channel")
	lacks(t, ErrorText(museFailed), "npm", "GitHub")
}

func TestABehindHostThatIsNotInUseIsNotAnUpdate(t *testing.T) {
	t.Parallel()
	s := BuildStatus("grok", Ok("1.0.47"), []Disk{disk("local", "grok 1.0.46"), disk("mac_builder", "grok 1.0.46")}, nil)
	for _, h := range s.Hosts {
		if !h.Behind || !h.InUse {
			t.Fatalf("%+v", h)
		}
	}
	MarkInUse(&s, func(h string) bool { return h == "local" })
	if !s.HasUpdate {
		t.Fatal("在用的 local 落後就是更新")
	}
	text := NoticeText(s)
	has(t, text, "local 磁碟上是 1.0.46")
	lacks(t, text, "mac_builder")
	if !s.Hosts[1].Behind {
		t.Fatal("沒在用的仍保留 behind，登入前更新要用")
	}
	if AllIdle(s) {
		t.Fatal("one host is in use")
	}
	idle := BuildStatus("grok", Ok("1.0.47"), []Disk{disk("mac_builder", "grok 1.0.46")}, nil)
	MarkInUse(&idle, func(string) bool { return false })
	if idle.HasUpdate || !AllIdle(idle) || ShouldNotify(idle, nil) {
		t.Fatalf("只有沒在用的落後：不算有新版: %+v", idle)
	}
	if AllIdle(BuildStatus("grok", Ok("1.0.47"), nil, nil)) {
		t.Fatal("a kind with no host is not idle")
	}
}

func TestClaudeVersionsDifferingOnlyOnAnIdleHostIsNotAnUpdate(t *testing.T) {
	t.Parallel()
	s := BuildStatus("claude", Ok("2.1.284"), []Disk{disk("local", "2.1.284 (Claude Code)"), disk("mac_builder", "2.1.281 (Claude Code)")}, nil)
	MarkInUse(&s, func(h string) bool { return h == "local" })
	if s.HasUpdate {
		t.Fatal("在用的主機已是目標版，沒在用的版本不同不提示")
	}
	MarkInUse(&s, func(string) bool { return true })
	if !s.HasUpdate {
		t.Fatal("兩台都在用、版本不同仍是更新")
	}
}

func TestTheInterruptHookIsInjectedOnlyForAKnownVersionFrom2_1_335Up(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]bool{"": false, "2.1.334 (Claude Code)": false, "2.1.335 (Claude Code)": true, "2.1.336": true, "3.0.0": true} {
		if ClaudeHasInterruptHook(sp(version)) != want {
			t.Errorf("%q: want %v", version, want)
		}
	}
	if ClaudeHasInterruptHook(nil) {
		t.Fatal("an unknown version has no interrupt hook")
	}
}

func TestAnUnreadableVersionLineIsAnErrorOnThatHost(t *testing.T) {
	t.Parallel()
	s := BuildStatus("codex", Ok("0.157.0"), []Disk{disk("local", "command not found")}, nil)
	if s.Hosts[0].InstalledVersion != nil || val(s.Hosts[0].Error) != "`codex --version` 回了「command not found」，看不出版本" || s.Hosts[0].Behind || s.HasUpdate {
		t.Fatalf("%+v", s.Hosts[0])
	}
	c := BuildStatus("claude", Ok("2.1.283"), []Disk{disk("local", "nope")}, nil)
	if !c.Hosts[0].Behind || !c.HasUpdate {
		t.Fatalf("a claude host whose version cannot be read counts as behind: %+v", c)
	}
}
