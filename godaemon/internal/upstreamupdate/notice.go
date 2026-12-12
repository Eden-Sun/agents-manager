package upstreamupdate

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	ClaudeNoticePrefix     = "claude 有新版"
	ClaudeInterruptHookMin = "2.1.335"
)

func ClaudePendingText(from *string, to string) string {
	if from != nil {
		return ClaudeNoticePrefix + " " + *from + " → " + to + "，需安裝後重啟"
	}
	return ClaudeNoticePrefix + " " + to + "，需安裝後重啟"
}

func noticeVersions(notice string) []string {
	var out []string
	for _, t := range strings.FieldsFunc(notice, func(c rune) bool { return (c < '0' || c > '9') && c != '.' }) {
		if v, ok := versionString(t); ok {
			out = append(out, v)
		}
	}
	return out
}

func claudePending(notice string) bool {
	return strings.HasPrefix(notice, ClaudeNoticePrefix) && strings.Contains(notice, "需安裝")
}

func ClaudePendingFrom(notice string) (string, bool) {
	if !claudePending(notice) {
		return "", false
	}
	versions := noticeVersions(notice)
	if len(versions) < 2 {
		return "", false
	}
	return versions[0], true
}

func ClaudePendingTo(notice string) (string, bool) {
	if !claudePending(notice) {
		return "", false
	}
	versions := noticeVersions(notice)
	if len(versions) == 0 {
		return "", false
	}
	return versions[len(versions)-1], true
}

func ClaudeInstalledTo(notice string) (string, bool) {
	if !strings.HasPrefix(notice, ClaudeNoticePrefix) || !strings.Contains(notice, "已安裝") {
		return "", false
	}
	versions := noticeVersions(notice)
	if len(versions) == 0 {
		return "", false
	}
	return versions[0], true
}

func ClaudeInstalledText(disk, running string) string {
	return "claude 有新版 " + disk + "（這個 run 跑的是 " + running + "），已安裝，重啟套用"
}

func ClaudeHasInterruptHook(version *string) bool {
	if version == nil {
		return false
	}
	return rstimeParsed(*version) && compareVersions(*version, ClaudeInterruptHookMin) >= 0
}

func rstimeParsed(s string) bool {
	_, ok := rstime.ParseVersion(s)
	return ok
}
