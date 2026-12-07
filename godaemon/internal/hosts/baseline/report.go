package baseline

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	RecheckEvery = 6 * time.Hour
	StaleGrace   = 15 * time.Minute
)

type Report struct {
	OS          *string
	Issues      []Issue
	IssuesKnown bool
	CheckedAt   string
	FailedAt    *string
	Error       *string
	Stale       bool
}

func (r Report) Snapshot(now time.Time) Report {
	limit := RecheckEvery + StaleGrace
	old := true
	if t, err := time.Parse(time.RFC3339, r.CheckedAt); err == nil {
		old = now.Sub(t) > limit
	}
	r.Stale = r.FailedAt != nil || old
	return r
}

func ShortHash(content []byte) string {
	var h uint64 = 0xcbf29ce484222325
	for _, b := range content {
		h ^= uint64(b)
		h *= 0x100000001b3
	}
	return fmt.Sprintf("%016x", h)[:12]
}

func AlertFor(host string, r Report) (string, map[string]any, bool) {
	if !r.IssuesKnown || len(r.Issues) == 0 {
		return "", nil, false
	}
	ids := make([]string, len(r.Issues))
	critical := 0
	for i, is := range r.Issues {
		ids[i] = is.ID
		if is.Severity == Critical {
			critical++
		}
	}
	sort.Strings(ids)
	key := "ops_alert:daemon:host_baseline:" + host + ":" + ShortHash([]byte(strings.Join(ids, "\n")))
	payload := map[string]any{
		"source":     "daemon",
		"reason":     "host_baseline",
		"subject":    host,
		"detail":     fmt.Sprintf("主機 `%s` 的 CLI 工作環境跟基準不一致：%d 項（%d 項嚴重）", host, len(r.Issues), critical),
		"critical":   critical,
		"issues":     r.Issues,
		"checked_at": r.CheckedAt,
		"action":     "只是報告，daemon 什麼都沒改：看 issues 決定要不要補（缺的工具、statusline、hook、設定檔）；補完下一次偵測（重連、每 6 小時、`POST /api/hosts/{name}/tools/refresh`）會重量。同一份差異只推這一次，差異變了才會再推。",
	}
	return key, payload, true
}
