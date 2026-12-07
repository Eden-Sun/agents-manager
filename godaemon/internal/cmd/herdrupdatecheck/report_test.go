package herdrupdatecheck

import (
	"reflect"
	"strings"
	"testing"
)

const mdClaude = "# Changelog\n\n## 0.9.0\n\n- agent prompt 確實送出才回成功\n- recent pane read 不再回空\n\n## 0.8.3\n\n- 小修\n\n## 0.8.2\n\n- 基準版\n"

const mdHerdr = "# Changelog\n\n## Unreleased\n\n" +
	"## [0.9.1] - 2026-09-16\n\n### Added\n- machine 遠端指令轉發\n\n" +
	"## [0.9.0] - 2026-09-07\n\n### Changed\n- endpoint generation 1，升級要停一次 server\n\n" +
	"## [0.8.2] - 2026-08-01\n\n- 基準版\n"

func sectionVersions(secs []section) []string {
	out := make([]string, 0, len(secs))
	for _, s := range secs {
		out = append(out, s.version)
	}
	return out
}

func mustReport(t *testing.T, installed, latest, md string) report {
	t.Helper()
	r, ok := buildReport(installed, latest, md)
	if !ok {
		t.Fatalf("buildReport(%q, %q) 解析失敗", installed, latest)
	}
	return r
}

func TestBuildReportParsesHerdrRealBracketAndDateFormat(t *testing.T) {
	r := mustReport(t, "0.8.2", "0.9.1", mdHerdr)
	if !r.hasUpdate {
		t.Fatal("want has_update")
	}
	if got := sectionVersions(r.sections); !reflect.DeepEqual(got, []string{"0.9.1", "0.9.0"}) {
		t.Fatalf("sections = %v", got)
	}
	if !strings.Contains(r.sections[1].body, "endpoint generation 1") {
		t.Fatalf("0.9.0 body = %q", r.sections[1].body)
	}
}

func TestNewerStableReleaseHasUpdateWithRangeBetween(t *testing.T) {
	r := mustReport(t, "0.8.2", "0.9.0", mdClaude)
	if !r.hasUpdate || r.installedVersion != "0.8.2" || r.latestVersion != "0.9.0" {
		t.Fatalf("report = %+v", r)
	}
	if got := sectionVersions(r.sections); !reflect.DeepEqual(got, []string{"0.9.0", "0.8.3"}) {
		t.Fatalf("sections = %v", got)
	}
}

func TestSameVersionIsNotAnUpdate(t *testing.T) {
	r := mustReport(t, "0.9.0", "0.9.0", mdClaude)
	if r.hasUpdate || len(r.sections) != 0 {
		t.Fatalf("report = %+v", r)
	}
}

func TestStaleOrDowngradedLatestIsNotAnUpdate(t *testing.T) {
	r := mustReport(t, "0.9.0", "0.8.2", mdClaude)
	if r.hasUpdate || len(r.sections) != 0 {
		t.Fatalf("report = %+v", r)
	}
}

func TestVersionsCompareNumericallyNotAsStrings(t *testing.T) {
	md := "## 0.9.10\n\nfix\n\n## 0.9.9\n\nold\n"
	if r := mustReport(t, "0.9.9", "0.9.10", md); !r.hasUpdate {
		t.Fatal("0.9.10 > 0.9.9 必須用數值比較")
	}
	if r := mustReport(t, "0.9.10", "0.9.9", md); r.hasUpdate {
		t.Fatal("0.9.9 < 0.9.10 不是升級")
	}
}

func TestUnparsableVersionIsNotASilentNoUpdate(t *testing.T) {
	for _, c := range [][2]string{{"", "0.9.0"}, {"0.8.2", "not-a-version"}} {
		if _, ok := buildReport(c[0], c[1], mdClaude); ok {
			t.Fatalf("buildReport(%q, %q) 應該解析失敗", c[0], c[1])
		}
	}
}

func TestShouldNotifyIsGatedByUpdateAndDedup(t *testing.T) {
	noUpdate := mustReport(t, "0.9.0", "0.9.0", mdClaude)
	if shouldNotify(noUpdate, nil) {
		t.Fatal("沒有更新不用派工")
	}
	update := mustReport(t, "0.8.2", "0.9.0", mdClaude)
	same, older := "0.9.0", "0.8.9"
	if !shouldNotify(update, nil) {
		t.Fatal("有更新、還沒派過要派")
	}
	if shouldNotify(update, &same) {
		t.Fatal("這一版已經派過，不重派")
	}
	if !shouldNotify(update, &older) {
		t.Fatal("上次派的是別的版本，這版還是要派")
	}
}

func TestAgmBriefCarriesBothVersionsAndRawSections(t *testing.T) {
	brief := renderAgmBrief(mustReport(t, "0.8.2", "0.9.0", mdClaude))
	for _, want := range []string{"0.8.2", "0.9.0", "agent prompt 確實送出才回成功", "核准", "不自動執行"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief 缺 %q：\n%s", want, brief)
		}
	}
	none := report{installedVersion: "0.8.2", latestVersion: "0.9.0", hasUpdate: true}
	if !strings.Contains(renderAgmBrief(none), "沒有抓到") {
		t.Fatal("抓不到段落要講清楚")
	}
}

func TestParseVersionForms(t *testing.T) {
	cases := map[string]string{
		"2.1.269 (Claude Code)": "2.1.269",
		"[0.9.0] - 2026-09-07":  "0.9.0",
		"v1.02.3":               "1.2.3",
		"+1.2":                  "1.2",
	}
	for in, want := range cases {
		got, ok := versionString(in)
		if !ok || got != want {
			t.Fatalf("versionString(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "x.y", "1..2", "1.2.x", "-1.2", "+"} {
		if _, ok := versionString(bad); ok {
			t.Fatalf("versionString(%q) 應該失敗", bad)
		}
	}
}

func TestParseChangelogHeadingAndBodyEdges(t *testing.T) {
	md := "## 1.0.0\r\nline a\r\n  ## 0.9.0\n- indented heading\n## not-a-version\nhidden\n## 0.8.0\n\n"
	got := parseChangelog(md)
	if want := []string{"1.0.0", "0.9.0", "0.8.0"}; !reflect.DeepEqual(sectionVersions(got), want) {
		t.Fatalf("versions = %v, want %v", sectionVersions(got), want)
	}
	if got[0].body != "line a" {
		t.Fatalf("1.0.0 body = %q", got[0].body)
	}
	if got[1].body != "- indented heading" {
		t.Fatalf("0.9.0 body = %q", got[1].body)
	}
}

func TestPickSectionsRequiresLatestWithBody(t *testing.T) {
	all := parseChangelog("## 0.9.0\n\n## 0.8.0\n\nold\n")
	iv, _ := parseVersion("0.7.0")
	lv, _ := parseVersion("0.9.0")
	if got := pickSections(all, iv, lv); len(got) != 0 {
		t.Fatalf("最新版沒有內文時應回空，got %v", sectionVersions(got))
	}
}
