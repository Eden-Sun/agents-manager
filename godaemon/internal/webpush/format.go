package webpush

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const agyDefaultIdentity = "ag0"

var builtinSlash = map[string]bool{
	"compact": true, "clear": true, "reset": true, "new": true, "context": true, "cost": true,
	"usage": true, "stats": true, "status": true, "help": true, "model": true, "effort": true,
	"fast": true, "login": true, "logout": true, "config": true, "settings": true, "doctor": true,
	"memory": true, "resume": true, "continue": true, "rewind": true, "theme": true, "vim": true,
	"permissions": true, "mcp": true, "agents": true, "hooks": true, "ide": true, "export": true,
	"copy": true, "rename": true, "color": true, "add-dir": true, "statusline": true,
	"terminal-setup": true, "release-notes": true, "bug": true, "feedback": true, "exit": true,
	"quit": true, "keybindings": true, "output-style": true, "privacy-settings": true,
	"upgrade": true, "plan": true, "diff": true, "mention": true, "approvals": true,
	"skills": true, "plugin": true, "plugins": true, "apps": true, "title": true,
	"personality": true, "experimental": true, "remote-control": true,
}

var systemAlertReasons = map[string]bool{
	"swap_rolled_back":         true,
	"swap_forward_fixed":       true,
	"now_failed":               true,
	"disk_low":                 true,
	"herdr_unexpected_restart": true,
	"agents_gone_burst":        true,
	"watchdog_gave_up":         true,
	"openai_credit_exhausted":  true,
	"gemini_credit_exhausted":  true,
}

func PlainPayload(title, body, tag, url string) map[string]any {
	return map[string]any{
		"title": title,
		"body":  body,
		"tag":   tag,
		"url":   url,
	}
}

func FmtDuration(ms int64) string {
	s := (ms + 500) / 1000
	if s < 60 {
		return fmt.Sprintf("%d 秒", s)
	}
	if s < 3600 {
		return fmt.Sprintf("%d 分 %d 秒", s/60, s%60)
	}
	return fmt.Sprintf("%d 小時 %d 分", s/3600, (s%3600)/60)
}

func SchedulePayload(code, name, outcome, status string, finished time.Time, tz string, durationMS *int64, projectID, scheduleID, occurrenceID string) map[string]any {
	label := "✅"
	switch {
	case status == "unknown" || outcome == "unknown":
		label = "⚠ 結果不明"
	case outcome == "refused":
		label = "⚠ 拒絕執行"
	case status == "failed" || outcome == "failed":
		label = "❌ 失敗"
	}
	loc := time.UTC
	if tz != "" {
		if parsed, err := time.LoadLocation(tz); err == nil {
			loc = parsed
		}
	}
	hhmm := finished.In(loc).Format("15:04")
	verb := "結束"
	if label == "✅" {
		verb = "完成"
	}
	dur := ""
	if durationMS != nil && *durationMS >= 0 {
		dur = fmt.Sprintf("（%s）", FmtDuration(*durationMS))
	}
	var parts []string
	if code != "" {
		parts = append(parts, code)
	}
	if name != "" {
		parts = append(parts, name)
	}
	return map[string]any{
		"title": strings.Join(parts, " "),
		"body":  fmt.Sprintf("%s %s %s%s", label, hhmm, verb, dur),
		"tag":   "schedule:" + occurrenceID,
		"url":   fmt.Sprintf("/?schedule=%s&project=%s&occurrence=%s", scheduleID, projectID, occurrenceID),
	}
}

func ScheduleBotUnavailablePayload(code, name, reason, projectID, scheduleID, occurrenceID string) map[string]any {
	var parts []string
	if code != "" {
		parts = append(parts, code)
	}
	if name != "" {
		parts = append(parts, name)
	}
	return map[string]any{
		"title": strings.Join(parts, " "),
		"body":  fmt.Sprintf("綁定的 bot 不可用（%s）", reason),
		"tag":   "schedule:" + occurrenceID,
		"url":   fmt.Sprintf("/?schedule=%s&project=%s&occurrence=%s", scheduleID, projectID, occurrenceID),
	}
}

func FirstLine(text string, maxRunes int) string {
	line := ""
	for _, raw := range strings.Split(text, "\n") {
		t := strings.TrimSpace(raw)
		if t != "" {
			line = t
			break
		}
	}
	if line == "" {
		return ""
	}
	var out strings.Builder
	written := 0
	total := 0
	for _, r := range line {
		total++
		if unicode.IsControl(r) {
			continue
		}
		if written < maxRunes {
			out.WriteRune(r)
			written++
		}
	}
	if total > maxRunes {
		out.WriteRune('…')
	}
	return out.String()
}

func MainPayload(botID, botName, project string, kind MainKind, line string) map[string]any {
	var body, k string
	switch kind {
	case MainDone:
		k = "done"
		if line == "" {
			body = "回覆完成"
		} else {
			body = line
		}
	case MainBlocked:
		k = "blocked"
		if line == "" {
			body = "需要你回應"
		} else {
			body = "需要你回應：" + line
		}
	}
	title := botName
	if project != "" {
		title = fmt.Sprintf("%s（%s）", botName, project)
	}
	return map[string]any{
		"title": title,
		"body":  body,
		"tag":   fmt.Sprintf("bot:%s:%s", botID, k),
		"url":   "/bots/" + botID,
	}
}

func IsBuiltinSlash(text string) bool {
	t := strings.TrimSpace(text)
	rest, ok := strings.CutPrefix(t, "/")
	if !ok {
		return false
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return false
	}
	return builtinSlash[strings.ToLower(fields[0])]
}

func kindLabel(kind string) string {
	if kind == "herdr" {
		return "herdr"
	}
	return kind + " CLI"
}

func UpdateNotice(kind string, data map[string]any) (string, map[string]any, bool) {
	switch kind {
	case "upstream_update":
		notify, _ := data["notify"].(string)
		if notify == "update" {
			k, ok1 := data["kind"].(string)
			v, ok2 := data["latest_version"].(string)
			if !ok1 || !ok2 {
				return "", nil, false
			}
			return fmt.Sprintf("upstream:%s:%s", k, v), PlainPayload("有新版", fmt.Sprintf("%s 有新版 %s", kindLabel(k), v), "update:"+k, "/"), true
		}
		if notify == "error" && data["auto_update"] == true {
			k, ok := data["kind"].(string)
			if !ok {
				return "", nil, false
			}
			h, _ := data["host"].(string)
			if h == "" {
				h = "local"
			}
			text, _ := data["text"].(string)
			if text == "" {
				text = "自動更新失敗"
			}
			key := fmt.Sprintf("auto_update_error:%s:%s", h, k)
			return key, PlainPayload("自動更新失敗", text, key, "/"), true
		}
	case "cli_update_done":
		if data["ok"] == true {
			k, ok1 := data["kind"].(string)
			v, ok2 := data["target_version"].(string)
			if !ok1 || !ok2 {
				return "", nil, false
			}
			h, _ := data["host"].(string)
			if h == "" {
				h = "local"
			}
			return fmt.Sprintf("installed:%s:%s:%s", h, k, v), PlainPayload("已更新", fmt.Sprintf("%s 已更新到 %s", kindLabel(k), v), "updated:"+k, "/"), true
		}
	}
	return "", nil, false
}

func toUint64(v any) uint64 {
	switch x := v.(type) {
	case uint64:
		return x
	case int64:
		if x > 0 {
			return uint64(x)
		}
	case int:
		if x > 0 {
			return uint64(x)
		}
	case float64:
		if x > 0 {
			return uint64(x)
		}
	case interface{ Int64() (int64, error) }:
		if n, err := x.Int64(); err == nil && n > 0 {
			return uint64(n)
		}
	}
	return 0
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case interface{ Int64() (int64, error) }:
		if n, err := x.Int64(); err == nil {
			return n
		}
	}
	return 0
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case interface{ Float64() (float64, error) }:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

func SystemAlertNotice(kind string, payload map[string]any) (map[string]any, bool) {
	reason := kind
	if kind == "ops_alert" {
		r, ok := payload["reason"].(string)
		if !ok {
			return nil, false
		}
		reason = r
	}
	if !systemAlertReasons[reason] {
		return nil, false
	}
	rawDetail, _ := payload["detail"].(string)
	detail := FirstLine(rawDetail, BodyMax)
	var title, body string
	switch reason {
	case "swap_rolled_back":
		title = "換版失敗，已回滾"
		body = "AG Man 換版失敗，線上仍是舊版；之後不再自動挑這顆"
	case "swap_forward_fixed":
		title = "換版失敗，已往前修"
		body = "AG Man 換版失敗，已改用往前修復"
	case "now_failed":
		title = "立即部署失敗"
		body = "立即部署連續失敗，已收掉這次請求"
	case "disk_low":
		title = "磁碟不足"
		if detail == "" {
			body = "磁碟剩餘空間偏低"
		} else {
			body = detail
		}
	case "herdr_unexpected_restart":
		title = "herdr 非預期重啟"
		body = fmt.Sprintf("已復原 %d 顆、失敗 %d 顆、遺失 %d 顆",
			toUint64(payload["resumed_count"]),
			toUint64(payload["failed_count"]),
			toUint64(payload["children_lost_count"]),
		)
	case "openai_credit_exhausted":
		title = "OpenAI 餘額用完"
		body = "OpenAI 帳戶沒有可用餘額，語音、AI 用途與 API bot 的 OpenAI 請求會失敗；請到帳單頁儲值"
	case "gemini_credit_exhausted":
		title = "Gemini 額度用完"
		body = "Gemini 帳戶額度用完，翻譯的 Gemini 請求會失敗並改用 Claude；請到 AI Studio 儲值"
	case "agents_gone_burst":
		title = "多顆 agent 同時消失"
		host, _ := payload["host"].(string)
		if host == "" {
			host = "某主機"
		}
		body = fmt.Sprintf("%s 上 %d 顆 agent 同時不見", host, toUint64(payload["count"]))
	default:
		title = "巡檢停止，需手動重啟"
		body = fmt.Sprintf("自動重試 %d 次仍失敗；需執行 agm supervisor-start", toUint64(payload["attempts"]))
	}
	return PlainPayload(title, body, "ops:"+reason, "/"), true
}

func ShouldPushSystemAlert(enabled, hasSubs, watching bool) bool {
	return enabled && hasSubs && !watching
}

func ExhaustionMarker(cell map[string]any, now time.Time) (string, bool) {
	later := func(v any) bool {
		s, ok := v.(string)
		if !ok {
			return false
		}
		t, ok := rstime.ParseRFC3339(s)
		return ok && t.Instant.After(now)
	}
	if hit, ok := cell["limit_hit"].(map[string]any); ok {
		if hit["until"] == nil || later(hit["until"]) {
			at, _ := hit["at"].(string)
			return "hit:" + at, true
		}
	}
	for _, name := range []string{"five_hour", "seven_day"} {
		w, ok := cell[name].(map[string]any)
		if !ok {
			continue
		}
		pct, ok := toFloat64(w["used_pct"])
		if ok && pct > 99.9 && later(w["resets_at"]) {
			ra, _ := w["resets_at"].(string)
			return fmt.Sprintf("win:%s:%s", name, ra), true
		}
	}
	return "", false
}

type ResetOffer struct {
	ID        string
	Key       string
	Available int64
	Held      []string
}

func ResetOffers(snap map[string]any, now time.Time) []ResetOffer {
	kinds, ok := snap["kinds"].(map[string]any)
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(kinds))
	for k := range kinds {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []ResetOffer
	for _, key := range keys {
		cell, ok := kinds[key].(map[string]any)
		if !ok {
			continue
		}
		tail := key
		if idx := strings.LastIndex(key, "/"); idx >= 0 {
			tail = key[idx+1:]
		}
		kind := tail
		if idx := strings.Index(tail, ":"); idx >= 0 {
			kind = tail[:idx]
		}
		var available int64
		if rc, ok := cell["reset_credits"].(map[string]any); ok {
			available = toInt64(rc["available"])
		}
		if kind != "codex" || cell["stale"] == true || available <= 0 {
			continue
		}
		marker, ok := ExhaustionMarker(cell, now)
		if !ok {
			continue
		}
		var held []string
		if arr, ok := cell["held_bots"].([]any); ok {
			for _, elem := range arr {
				if s, ok := elem.(string); ok {
					held = append(held, s)
				}
			}
		}
		out = append(out, ResetOffer{
			ID:        key + "|" + marker,
			Key:       key,
			Available: available,
			Held:      held,
		})
	}
	return out
}

func encodeURIComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func ResetPayload(o ResetOffer) map[string]any {
	held := ""
	if len(o.Held) > 0 {
		held = fmt.Sprintf("（影響：%s）", strings.Join(o.Held, "、"))
	}
	return PlainPayload(
		"額度用完",
		fmt.Sprintf("codex 額度用完，有 %d 張重置券可用%s", o.Available, held),
		"reset:"+o.Key,
		"/?reset_offer="+encodeURIComponent(o.Key),
	)
}

func FormatAuthPayload(host, kind, identity string, botIDs, botNames []string) map[string]any {
	id := strings.TrimSpace(identity)
	if kind == "agy" && (id == "" || id == "agy") {
		id = agyDefaultIdentity
	}
	var identLabel string
	if id == "" {
		if host == "local" {
			identLabel = kind
		} else {
			identLabel = fmt.Sprintf("%s（%s）", kind, host)
		}
	} else {
		if host == "local" {
			identLabel = fmt.Sprintf("%s %s", kind, id)
		} else {
			identLabel = fmt.Sprintf("%s %s（%s）", kind, id, host)
		}
	}
	title := identLabel + " 被登出"
	if strings.HasSuffix(identLabel, "）") {
		title = identLabel + "被登出"
	}
	var body string
	switch len(botNames) {
	case 0:
		body = "需重新登入"
	case 1:
		body = fmt.Sprintf("%s 受影響，需重新登入", botNames[0])
	case 2:
		body = fmt.Sprintf("%s、%s 共 2 顆 bot 受影響，需重新登入", botNames[0], botNames[1])
	default:
		body = fmt.Sprintf("%s… 共 %d 顆 bot 受影響，需重新登入", strings.Join(botNames[:2], "、"), len(botNames))
	}
	url := "/"
	if len(botIDs) > 0 {
		url = "/bots/" + botIDs[0]
	} else if host != "local" {
		url = "/?host=" + host
	}
	return map[string]any{
		"title": title,
		"body":  body,
		"tag":   fmt.Sprintf("auth:%s:%s:%s", host, kind, id),
		"url":   url,
	}
}

func FormatResetTime(untilISO string, now time.Time) (string, bool) {
	t, ok := rstime.ParseRFC3339(untilISO)
	if !ok {
		return "", false
	}
	local := t.Instant.In(now.Location())
	y1, m1, d1 := local.Date()
	y2, m2, d2 := now.Date()
	if y1 == y2 && m1 == m2 && d1 == d2 {
		return local.Format("15:04") + " 重置", true
	}
	return local.Format("01/02 15:04") + " 重置", true
}

func FormatQuotaPayload(host, kind string, identity, bucket, until *string, botIDs, botNames []string, quotaKey string, now time.Time) map[string]any {
	idStr := ""
	if identity != nil {
		idStr = strings.TrimSpace(*identity)
	}
	baseLabel := kind
	if kind == "agy" && (idStr == "" || idStr == "agy") {
		baseLabel = agyDefaultIdentity
	} else if idStr != "" {
		baseLabel = idStr
	}
	bucketLabel := ""
	if bucket != nil {
		switch *bucket {
		case "five_hour":
			bucketLabel = " 5h"
		case "seven_day":
			bucketLabel = " 7d"
		}
	}
	hostLabel := ""
	if host != "local" {
		hostLabel = fmt.Sprintf("（%s）", host)
	}
	prefix := baseLabel + bucketLabel + hostLabel
	title := prefix + " 額度用完"
	if strings.HasSuffix(prefix, "）") {
		title = prefix + "額度用完"
	}
	var botPart string
	switch len(botNames) {
	case 0:
		botPart = "受影響 bot 停擺"
	case 1:
		botPart = botNames[0] + " 停擺"
	case 2:
		botPart = fmt.Sprintf("%s、%s 共 2 顆停擺", botNames[0], botNames[1])
	default:
		botPart = fmt.Sprintf("%s… 共 %d 顆停擺", strings.Join(botNames[:2], "、"), len(botNames))
	}
	body := botPart
	if until != nil {
		if resetStr, ok := FormatResetTime(*until, now); ok {
			body = botPart + "，" + resetStr
		}
	}
	url := "/"
	if len(botIDs) > 0 {
		url = "/bots/" + botIDs[0]
	}
	return map[string]any{
		"title": title,
		"body":  body,
		"tag":   "quota:" + quotaKey,
		"url":   url,
	}
}
