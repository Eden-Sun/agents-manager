package muse

import (
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func ParseStopAt(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, ok := rstime.ParseRFC3339(s); ok {
		return t.Instant, true
	}
	parsed, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func AutoStopDue(cfg ports.MuseAPIConfig, now time.Time) (due bool, at time.Time, atText string) {
	atText = strings.TrimSpace(cfg.StopAt)
	parsed, ok := ParseStopAt(atText)
	if !ok {
		atText = ports.MuseAPIStopAtDefault
		parsed, _ = ParseStopAt(atText)
	}
	if !cfg.AutoStop {
		return false, parsed, atText
	}
	return !now.Before(parsed), parsed, atText
}

func LaunchedMetaAPI(kind string, botModel *string, runtimeModel *string, launchStale bool) bool {
	if IsMetaAPIBot(kind, botModel) {
		return true
	}
	if runtimeModel == nil || !launchStale {
		return false
	}
	id := strings.TrimSpace(*runtimeModel)
	if cut, _, _ := strings.Cut(id, "["); cut != id {
		id = strings.TrimSpace(cut)
	}
	return strings.EqualFold(id, APIModelRealID)
}

func RunOnMetaAPI(kind string, botModel, launchModel, runtimeModel *string, launchStale bool) bool {
	if launchModel != nil {
		return MetaLaunchModel(kind, *launchModel)
	}
	if !launchStale && botModel != nil && MetaLaunchModel(kind, *botModel) {
		return true
	}
	return LaunchedMetaAPI(kind, botModel, runtimeModel, launchStale)
}

func MetaLaunchModel(kind, model string) bool {
	switch kind {
	case Kind:
		return IsAPIModel(model)
	case kinds.MuseClaude, "claude":
		return IsClaudeAPIModel(model)
	}
	return false
}

func IsMetaAPIBot(kind string, model *string) bool {
	if model == nil {
		return false
	}
	if kind == Kind {
		return IsAPIModel(*model)
	}
	if kind == kinds.MuseClaude {
		return IsClaudeAPIModel(*model)
	}
	return false
}

func SwitchedMetaModel(kind string, model *string, runtime *string) (string, bool) {
	if !IsMetaAPIBot(kind, model) || runtime == nil {
		return "", false
	}
	id := strings.TrimSpace(*runtime)
	if cut, _, _ := strings.Cut(id, "["); cut != id {
		id = strings.TrimSpace(cut)
	}
	if id == "" || strings.EqualFold(id, APIModelRealID) {
		return "", false
	}
	return id, true
}

func ModelSwitchedMessage(switched string) string {
	return fmt.Sprintf("偵測到這個 bot 的模型已被切換為 %s，不是 muse-ember-1.1：已拒絕送出，避免誤用其他模型被計費。請把模型切回 muse-ember-1.1-api 或重啟這個 bot。", switched)
}

func AutoStopMessage(stopAt string) string {
	return fmt.Sprintf("Meta API 免費期已結束（auto_stop，截止 %s）：拒絕送出，之後的呼叫會被計費。排隊訊息保留不丟；取消勾選自動停止或把時間往後改即可再啟動。", stopAt)
}

func AutoStopStartMessage(stopAt string) string {
	return "拒絕啟動：" + AutoStopMessage(stopAt)
}
