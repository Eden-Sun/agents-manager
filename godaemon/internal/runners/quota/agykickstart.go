package quota

import (
	"strings"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	KickTick    = 60 * time.Second
	KickTimeout = 90 * time.Second
	KickGrace   = 15 * time.Second
	KickRetry   = 10 * time.Minute
	KickMaxTry  = 3
	KickKeep    = 30 * 24 * time.Hour
)

type Mark struct {
	Raw string
	At  time.Time
}

func ParseMark(raw string) (Mark, bool) {
	at, ok := parseRFC3339(raw)
	if !ok {
		return Mark{}, false
	}
	return Mark{Raw: raw, At: at}, true
}

func MarkOf(seven *qm.Window) (Mark, bool) {
	if seven == nil || seven.ResetsAt == nil {
		return Mark{}, false
	}
	return ParseMark(*seven.ResetsAt)
}

type KeyedQuota struct {
	Key   string
	Quota qm.Quota
}

func FirstMark(rows []KeyedQuota) (Mark, bool) {
	if len(rows) == 0 {
		return Mark{}, false
	}
	return MarkOf(rows[0].Quota.SevenDay)
}

type KickRow struct {
	State     string
	Attempts  int64
	UpdatedAt time.Time
}

type StepKind int

const (
	StepIdle StepKind = iota
	StepArm
	StepAttempt
)

type StepResult struct {
	Kind    StepKind
	Mark    Mark
	Attempt int64
}

func StepKickstart(enabled bool, reading, armed *Mark, now time.Time, row *KickRow) StepResult {
	idle := StepResult{Kind: StepIdle}
	if !enabled {
		return idle
	}
	var base Mark
	switch {
	case armed != nil:
		base = *armed
	case reading == nil:
		return idle
	case reading.At.After(now):
		return StepResult{Kind: StepArm, Mark: *reading}
	default:
		base = *reading
	}
	if now.Before(base.At.Add(KickGrace)) {
		return idle
	}
	if row == nil {
		return StepResult{Kind: StepAttempt, Mark: base, Attempt: 1}
	}
	if row.State == "pending" {
		if row.Attempts < KickMaxTry && !now.Before(row.UpdatedAt.Add(KickRetry)) {
			return StepResult{Kind: StepAttempt, Mark: base, Attempt: row.Attempts + 1}
		}
		return idle
	}
	if reading != nil && reading.At.After(base.At) {
		return StepResult{Kind: StepArm, Mark: *reading}
	}
	return idle
}

func ConfirmedReset(old Mark, fresh *Mark) bool {
	return fresh != nil && fresh.At.After(old.At)
}

func AfterConfirm(holds int) string {
	if holds > 0 {
		return "released"
	}
	return "kick"
}

func LightestFlash(snapshot map[string]any) (string, bool) {
	models, ok := snapshot["models"].([]any)
	if !ok {
		return "", false
	}
	var ids []string
	for _, m := range models {
		obj, ok := m.(map[string]any)
		if !ok {
			continue
		}
		id, ok := obj["id"].(string)
		if ok && strings.Contains(id, "flash") {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		if strings.HasSuffix(id, "-low") {
			return id, true
		}
	}
	if len(ids) > 0 {
		return ids[0], true
	}
	return "", false
}

type MissKind int

const (
	MissAuth MissKind = iota
	MissNotReset
	MissFailed
)

type Miss struct {
	Kind    MissKind
	Message string
}

func (m Miss) Error() string {
	_, msg := m.Describe()
	return msg
}

func (m Miss) Describe() (bool, string) {
	switch m.Kind {
	case MissAuth:
		return true, "agy 未登入，需要重新登入"
	case MissNotReset:
		return false, "重刷後的 7d 重置時間沒有變"
	case MissFailed:
		return false, m.Message
	}
	return false, m.Message
}

func KickTaipei(at time.Time) string {
	return at.In(userTZ).Format("01/02 15:04") + " (+8)"
}

func KickPlace(host string) string {
	if host == "local" {
		return "本機"
	}
	return host
}

func KickPushTag(key string, old Mark) string {
	return "agy_kickstart:" + key + ":" + old.Raw
}
