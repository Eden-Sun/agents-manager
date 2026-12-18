package health

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	KindHostDisconnected       = "host_disconnected"
	KindBotStopped             = "bot_stopped"
	KindAssignmentStalled      = "assignment_stalled"
	KindAssignmentUndelivered  = "assignment_undelivered"
	KindApprovalStalled        = "approval_stalled"
	KindResponderUndeliverable = "responder_undeliverable"
	KindSpoolFoldStuck         = "remote_spool_stuck"
	KindRemoteShimStale        = "remote_shim_stale"
	KindRemoteGuardPending     = "remote_guard_pending_restart"
	ResourceResponder          = "responder"
	ResourceInbox              = "inbox"
)

const (
	actionLogin       = "在那顆 bot 的 pane 跑 /login（Keychain 鎖著時先在另一個終端 security unlock-keychain）；恢復後排著的核准會在下一輪 notify 被裁示"
	actionNotifyStall = "看那顆 bot 的 pane：notify 回合一直沒完成，核准與 bot 申請都沒有人在裁示"
)

type HostLink struct {
	Name      string
	Connected bool
}

type SpoolStuck struct {
	Rounds uint32
	Bytes  int64
}

type GuardPending struct {
	Host    string
	BotID   string
	BotName string
	Kind    string
	RunID   string
}

type RoleFaultView struct {
	Reason      *string
	Since       *string
	FailedTurns int
	ProbeFailed bool
}

type ObserveSources struct {
	Now              time.Time
	Hosts            []HostLink
	ClassifyFailures uint32
	SpoolStuck       map[string]SpoolStuck
	RemoteShimStale  map[string]string
	GuardPending     []GuardPending
	GuardReported    func(host string) bool
	RoleFault        func(role store.Role) RoleFaultView
	Blind            []string
}

func encodeDetail(m map[string]any) string {
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func Observe(ctx context.Context, s *db.CoreStore, src ObserveSources, t Thresholds) Probed {
	var p Probed
	out := &p.Seen
	fail := func(kind string) { p.Failed = append(p.Failed, kind) }
	p.Failed = append(p.Failed, src.Blind...)

	for _, h := range src.Hosts {
		if !h.Connected {
			*out = append(*out, Observation{Kind: KindHostDisconnected, Resource: h.Name, Severity: "degraded",
				Detail: encodeDetail(map[string]any{"host": h.Name})})
		}
	}

	observeBotStopped(ctx, s, out, &p)

	cutoff := NeverStalledCutoff
	if c, ok := StalledCutoff(src.Now, t.AssignmentStalledSecs); ok {
		cutoff = c
	}
	var idle, undelivered []probeAssignment
	err := s.Read(func(q db.CoreConn) error {
		var err error
		if idle, err = assignmentsIdleSince(ctx, q, cutoff); err != nil {
			return err
		}
		undelivered, err = assignmentsUndeliveredSince(ctx, q, cutoff)
		return err
	})
	if err != nil {
		fail(KindAssignmentStalled)
		fail(KindAssignmentUndelivered)
	} else {
		for _, a := range idle {
			*out = append(*out, Observation{Kind: KindAssignmentStalled, Resource: a.ID, Severity: "degraded",
				Detail: encodeDetail(map[string]any{"assignment_id": a.ID, "bot_id": a.TargetBotID, "status": a.Status, "updated_at": a.UpdatedAt})})
		}
		for _, a := range undelivered {
			*out = append(*out, Observation{Kind: KindAssignmentUndelivered, Resource: a.ID, Severity: "degraded",
				Detail: encodeDetail(map[string]any{"assignment_id": a.ID, "bot_id": a.TargetBotID, "attempts": a.Attempts,
					"last_error": a.Error, "next_attempt_at": a.NextAttemptAt, "created_at": a.CreatedAt})})
		}
	}

	observeExhausted(ctx, s, out, &p, t)
	observeRoles(ctx, s, src, out, &p)
	observeResponderUndelivered(ctx, s, out, &p)
	observeStalledApprovals(ctx, s, src, out, &p, t)

	if src.ClassifyFailures >= t.ClassifyFailures {
		*out = append(*out, Observation{Kind: KindClassifyFailing, Resource: ResourceInbox, Severity: "critical",
			Detail: encodeDetail(map[string]any{
				"consecutive_failures": src.ClassifyFailures,
				"action":               "看 daemon.log 裡「roles::classify 失敗」那幾行的 error；分類不通時 bot 申請與核准都不會被送出",
			})})
	}

	resources := make([]string, 0, len(src.SpoolStuck))
	for r := range src.SpoolStuck {
		resources = append(resources, r)
	}
	sort.Strings(resources)
	for _, r := range resources {
		st := src.SpoolStuck[r]
		if st.Rounds < t.SpoolFoldStuckRounds {
			continue
		}
		*out = append(*out, Observation{Kind: KindSpoolFoldStuck, Resource: r, Severity: "critical",
			Detail: encodeDetail(map[string]any{
				"rounds":      st.Rounds,
				"claim_bytes": st.Bytes,
				"action":      "那台機器上 `df -h` 與 `ls -l <bot 目錄>`：.replaying 寫不進去（磁碟滿、quota、權限或被改成目錄）；修好之後下一輪 drain 會自己整份補上，不必手動搬檔",
			})})
	}

	hosts := make([]string, 0, len(src.RemoteShimStale))
	for h := range src.RemoteShimStale {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		*out = append(*out, Observation{Kind: KindRemoteShimStale, Resource: h, Severity: "degraded",
			Detail: encodeDetail(map[string]any{
				"why":    src.RemoteShimStale[h],
				"action": "那台機器：`ssh <host> df -h` 與 `ls -l <bot 目錄>/bin`（磁碟滿、權限、被改成目錄都會讓 mv 失敗）；修好之後等它重連、或重啟 daemon 會再補一次，急的話重啟那顆 bot 的 pane 也會重寫",
			})})
	}

	observeGuardPending(ctx, s, src, out, &p)

	return p
}

func observeBotStopped(ctx context.Context, s *db.CoreStore, out *[]Observation, p *Probed) {
	var bots []liveAutostartBot
	err := s.Read(func(q db.CoreConn) error {
		var err error
		bots, err = autostartBots(ctx, q)
		return err
	})
	if err != nil {
		p.Failed = append(p.Failed, KindBotStopped)
		return
	}
	for _, bot := range bots {
		var running bool
		var last *string
		err := s.Read(func(q db.CoreConn) error {
			run, err := db.ActiveRun(ctx, q, bot.ID)
			if err != nil {
				return err
			}
			running = run != nil
			if running {
				return nil
			}
			last, err = lastRunState(ctx, q, bot.ID)
			return err
		})
		if err != nil {
			p.Failed = append(p.Failed, KindBotStopped)
			continue
		}
		if running || (last != nil && *last == "stopped") {
			continue
		}
		*out = append(*out, Observation{Kind: KindBotStopped, Resource: bot.ID, Severity: "degraded",
			Detail: encodeDetail(map[string]any{"bot_id": bot.ID, "name": bot.Name, "expected": "autostart"})})
	}
}

func observeExhausted(ctx context.Context, s *db.CoreStore, out *[]Observation, p *Probed, t Thresholds) {
	var ex exhaustedInbox
	err := s.Read(func(q db.CoreConn) error {
		var err error
		ex, err = exhaustedInboxProbe(ctx, q, t.NotifyMaxAttempts)
		return err
	})
	if err != nil {
		p.Failed = append(p.Failed, KindNotifyExhausted)
		return
	}
	if ex.Total == 0 {
		return
	}
	worst := maxByNotifyAttempts(ex.Events)
	var oldest *probeInbox
	if len(ex.Events) > 0 {
		oldest = &ex.Events[0]
	}
	detail := map[string]any{
		"events":  ex.Total,
		"sampled": len(ex.Events),
		"action":  "`bin/agm inbox` 看這些事件在等什麼：巡檢收不到通知（常見是它的 CLI 停在 /login），處理完 ack",
	}
	if oldest != nil {
		detail["oldest_event_id"] = oldest.ID
		detail["oldest_event_key"] = oldest.EventKey
		detail["oldest_kind"] = oldest.Kind
		detail["oldest_created_at"] = oldest.CreatedAt
	}
	if worst != nil {
		detail["max_attempts"] = worst.NotifyAttempts
		detail["error"] = worst.NotifyError
	}
	*out = append(*out, Observation{Kind: KindNotifyExhausted, Resource: store.RolePatrol.AsStr(), Severity: "critical",
		Detail: encodeDetail(detail)})
}

func maxByNotifyAttempts(events []probeInbox) *probeInbox {
	var worst *probeInbox
	for i := range events {
		if worst == nil || events[i].NotifyAttempts >= worst.NotifyAttempts {
			worst = &events[i]
		}
	}
	return worst
}
