package deploywait

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/swapwindow"
)

const (
	NotifyAfterSecs          int64 = 180
	StaleSecs                      = swapwindow.DeployStaleSecs
	SwapCycleThrottleSecs    int64 = 30 * 60
	keepEndedSecs            int64 = 10 * 60
	File                           = "deploy-wait.json"
	eventKind                      = "deploy_wait"
	inboxKind                      = "deploy_waiting"
	whyWorking                     = "working"
	whyDelivering                  = "delivering"
	whyCall                        = "call"
	whyUnreadable                  = "unreadable"
	whyLease                       = "lease"
	whyPhone                       = "phone"
	phoneBlockerName               = "手機"
	unknownBlocker                 = "?"
	noBlockers                     = "（沒有回報擋住的人）"
	userEscalatedSummary           = "使用者已按「現在換版」，working 不再擋"
	userInterruptCallSummary       = "使用者已按「仍要換版」，working 與通話中不再擋"
	autoEscalatedSummary           = "已自動放寬，working 不再擋"
	dismissedSummary               = "使用者已按「先等」，通知收起"
	alreadyEscalatedNoTime         = "已放寬"
)

type Phase string

const (
	PhaseWaiting   Phase = "waiting"
	PhaseSwapping  Phase = "swapping"
	PhaseDone      Phase = "done"
	PhaseAbandoned Phase = "abandoned"
)

func (p *Phase) UnmarshalJSON(raw []byte) error {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	switch v := Phase(s); v {
	case PhaseWaiting, PhaseSwapping, PhaseDone, PhaseAbandoned:
		*p = v
		return nil
	}
	return fmt.Errorf("unknown variant `%s`", s)
}

type Blocker struct {
	BotID *string `json:"bot_id"`
	Name  string  `json:"name"`
	Why   string  `json:"why"`
}

type PendingFirst struct {
	Rev     uint32         `json:"rev"`
	Payload map[string]any `json:"payload"`
}

type PendingEvent struct {
	Key     string         `json:"key"`
	Payload map[string]any `json:"payload"`
}

type Wait struct {
	ID              string            `json:"id"`
	Owner           string            `json:"owner"`
	ApprovalID      string            `json:"approval_id"`
	Commit          string            `json:"commit"`
	Since           string            `json:"since"`
	LastAttemptAt   string            `json:"last_attempt_at"`
	Blockers        []Blocker         `json:"blockers"`
	EscalatesAt     *string           `json:"escalates_at"`
	UserEscalated   bool              `json:"user_escalated"`
	InterruptCall   bool              `json:"interrupt_call" serde:"default"`
	AutoEscalated   bool              `json:"auto_escalated" serde:"default"`
	NotifiedAt      *string           `json:"notified_at"`
	PendingFirst    *PendingFirst     `json:"pending_first,omitempty" serde:"default"`
	PendingEvents   []PendingEvent    `json:"pending_events,omitempty" serde:"default"`
	Dismissed       bool              `json:"dismissed"`
	Phase           Phase             `json:"phase"`
	Rev             uint32            `json:"rev"`
	EndedAt         *string           `json:"ended_at"`
	SwapAnnouncedAt map[string]string `json:"swap_announced_at" serde:"default"`
	PhoneUntil      *string           `json:"phone_until,omitempty" serde:"default"`
}

func (w *Wait) clone() Wait {
	out := *w
	out.Blockers = slices.Clone(w.Blockers)
	out.PendingEvents = slices.Clone(w.PendingEvents)
	out.SwapAnnouncedAt = maps.Clone(w.SwapAnnouncedAt)
	return out
}

func (w *Wait) phoneBlocks() bool {
	return slices.ContainsFunc(w.Blockers, func(b Blocker) bool { return b.Why == whyPhone })
}

func (w *Wait) visible() bool { return w.NotifiedAt != nil || w.PhoneUntil != nil }

func (w *Wait) noticeSince() string {
	if w.PhoneUntil != nil && store.CmpTS(*w.PhoneUntil, w.Since) > 0 {
		return *w.PhoneUntil
	}
	return w.Since
}

type announcement int

const (
	announceNone announcement = iota
	announceFirst
	announceUserAction
	announceAutoEscalated
	announceSwapping
	announceDone
	announceAbandoned
	announceQuiet
)

func evaluate(w *Wait, transition announcement, now string) announcement {
	if w.NotifiedAt == nil {
		if w.Phase == PhaseWaiting && !w.phoneBlocks() && maint.WaitedSecs(w.noticeSince(), now) >= NotifyAfterSecs {
			w.NotifiedAt = &now
			w.Rev++
			w.PendingFirst = &PendingFirst{Rev: w.Rev, Payload: map[string]any{
				"deploy_wait": viewOf(w, now), "text": Summary(w, now), "wake": !ClearsItself(w),
			}}
			return announceFirst
		}
		return announceNone
	}
	if transition != announceNone {
		w.Rev++
	}
	return transition
}

func Summary(w *Wait, now string) string {
	short := w.Commit[:min(len(w.Commit), 8)]
	mins := maint.WaitedSecs(w.Since, now) / 60
	who := noBlockers
	if len(w.Blockers) > 0 {
		parts := make([]string, len(w.Blockers))
		for i, b := range w.Blockers {
			parts[i] = b.Name + "（" + b.Why + "）"
		}
		who = strings.Join(parts, "、")
	}
	switch w.Phase {
	case PhaseWaiting:
		when := alreadyEscalatedNoTime
		switch {
		case w.UserEscalated && w.InterruptCall:
			when = userInterruptCallSummary
		case w.UserEscalated:
			when = userEscalatedSummary
		case w.AutoEscalated:
			when = autoEscalatedSummary
		case w.Dismissed:
			when = dismissedSummary
		case w.EscalatesAt != nil:
			when = "預計 " + *w.EscalatesAt + " 自動放寬"
		}
		return fmt.Sprintf("部署 %s 等換版窗口 %d 分鐘了，被 %s 擋住；%s。請使用者調度：網頁 header「現在換版」或「先等」。", short, mins, who, when)
	case PhaseSwapping:
		relaxed := ""
		if w.AutoEscalated {
			relaxed = "（已自動放寬）"
		}
		return fmt.Sprintf("部署 %s%s 拿到換版窗口，換版中（等了 %d 分鐘）。", short, relaxed, mins)
	case PhaseDone:
		return fmt.Sprintf("部署 %s 換版完成（等了 %d 分鐘）。", short, mins)
	case PhaseAbandoned:
	}
	return fmt.Sprintf("部署 %s 不等了（等了 %d 分鐘，沒拿到窗口或換版後回滾），之後的部署會重新計時。", short, mins)
}

func viewOf(w *Wait, now string) map[string]any {
	return map[string]any{
		"id":             w.ID,
		"commit":         w.Commit,
		"since":          w.Since,
		"waited_secs":    maint.WaitedSecs(w.Since, now),
		"blockers":       append([]Blocker{}, w.Blockers...),
		"escalates_at":   w.EscalatesAt,
		"user_escalated": w.UserEscalated,
		"interrupt_call": w.InterruptCall,
		"auto_escalated": w.AutoEscalated,
		"dismissed":      w.Dismissed,
		"phase":          w.Phase,
		"rev":            w.Rev,
		"notified_at":    w.NotifiedAt,
		"ended_at":       w.EndedAt,
		"summary":        Summary(w, now),
	}
}

func ClearsItself(w *Wait) bool {
	if w.EscalatesAt == nil && !w.AutoEscalated && !w.UserEscalated {
		return false
	}
	return len(w.Blockers) > 0 && !slices.ContainsFunc(w.Blockers, func(b Blocker) bool { return b.Why != whyWorking })
}

func noticeKey(id string, rev uint32) string { return fmt.Sprintf("%s:%s:%d", inboxKind, id, rev) }

func carryPending(old *Wait) []PendingEvent {
	var out []PendingEvent
	if p := old.PendingFirst; p != nil {
		old.PendingFirst = nil
		out = append(out, PendingEvent{Key: noticeKey(old.ID, p.Rev), Payload: p.Payload})
	}
	out = append(out, old.PendingEvents...)
	old.PendingEvents = nil
	return out
}
