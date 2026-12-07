package herdrupdatecheck

import "strings"

type report struct {
	installedVersion string
	latestVersion    string
	hasUpdate        bool
	sections         []section
}

func buildReport(installed, latest, changelogMD string) (report, bool) {
	installedVersion, ok := versionString(installed)
	if !ok {
		return report{}, false
	}
	latestVersion, ok := versionString(latest)
	if !ok {
		return report{}, false
	}
	iv, _ := parseVersion(installedVersion)
	lv, _ := parseVersion(latestVersion)
	hasUpdate := compareVersions(lv, iv) > 0
	var sections []section
	if hasUpdate {
		sections = pickSections(parseChangelog(changelogMD), iv, lv)
	}
	return report{installedVersion: installedVersion, latestVersion: latestVersion, hasUpdate: hasUpdate, sections: sections}, true
}

func shouldNotify(r report, lastNotified *string) bool {
	return r.hasUpdate && (lastNotified == nil || *lastNotified != r.latestVersion)
}

const agmAsk = "請判斷並回報：\n" +
	"- 哪些條目對 agents-manager 有用（對到 daemon 的哪個模組、目前繞路的哪一段可以拿掉）\n" +
	"- 哪些可能弄壞現有整合（API 變更、拿掉的功能、需不需要停 server）\n" +
	"- 哪些繞路修不到、仍要保留\n\n" +
	"驗證通過才向我申請升級窗口；升級與重啟 herdr server 一律要核准，不自動執行。\n"

func renderAgmBrief(r report) string {
	var out strings.Builder
	out.WriteString("herdr 有新版：" + r.installedVersion + " → " + r.latestVersion + "（本機／最新穩定版）。\n\n")
	out.WriteString(agmAsk)
	out.WriteString("\n")
	if len(r.sections) == 0 {
		out.WriteString("（沒有抓到對應版本範圍的 CHANGELOG 段落，附件請自己核對原始 CHANGELOG）\n")
		return out.String()
	}
	for _, s := range r.sections {
		out.WriteString("## " + s.version + "\n\n" + s.body + "\n\n")
	}
	return out.String()
}
