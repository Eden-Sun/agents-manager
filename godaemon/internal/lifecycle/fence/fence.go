package fence

import (
	"context"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	WhyOtherProcess = "事件是另一個 run 的行程送的"
	WhyPriorSession = "這個 session 屬於這顆 bot 更早一代的 run"
	WhyNoSession    = "事件沒帶 session id"
	WhyNoPriorRun   = "這個 session 不屬於任何更早的 run"
	WhyLookupFailed = "查不到舊 run"
)

const priorRunSQL = "SELECT id FROM runs WHERE bot_id = ? AND native_session_id = ?\n" +
	"           AND rowid < (SELECT rowid FROM runs WHERE id = ?)\n" +
	"         ORDER BY rowid DESC LIMIT 1"

type EventIdentity struct {
	RunID     *string
	SessionID *string
}

type Generation struct {
	RunID           string
	SessionID       *string
	ResumeSessionID *string
	Adopted         bool
}

type Kind int

const (
	Stale Kind = iota
	Current
	Unproven
)

type Ownership struct {
	Kind       Kind
	PriorRunID string
	Why        string
}

func (o Ownership) MayMutate() bool { return o.Kind == Current || o.Kind == Unproven }

type Admitted struct{ runID string }

func (a Admitted) RunID() string { return a.runID }

func (o Ownership) Admit(runID string) (Admitted, bool) {
	if !o.MayMutate() {
		return Admitted{}, false
	}
	return Admitted{runID: runID}, true
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func Decide(now Generation, ev EventIdentity, priorRunID *string) Ownership {
	if rid := trimmed(ev.RunID); rid != "" {
		if rid == now.RunID {
			return Ownership{Kind: Current}
		}
		if !now.Adopted {
			return Ownership{Kind: Stale, PriorRunID: rid, Why: WhyOtherProcess}
		}
	}
	sid := trimmed(ev.SessionID)
	if sid == "" {
		return Ownership{Kind: Unproven, Why: WhyNoSession}
	}
	if trimmed(now.SessionID) == sid || trimmed(now.ResumeSessionID) == sid {
		return Ownership{Kind: Current}
	}
	if priorRunID != nil {
		return Ownership{Kind: Stale, PriorRunID: *priorRunID, Why: WhyPriorSession}
	}
	return Ownership{Kind: Unproven, Why: WhyNoPriorRun}
}

func Classify(ctx context.Context, q db.CoreConn, botID string, run db.Run, ev EventIdentity) Ownership {
	now := Generation{RunID: run.ID, SessionID: run.NativeSessionID, ResumeSessionID: run.ResumeSessionID, Adopted: run.Adopted != 0}
	quick := Decide(now, ev, nil)
	if quick.Kind != Unproven || quick.Why != WhyNoPriorRun {
		return quick
	}
	prior, err := priorRun(ctx, q, botID, trimmed(ev.SessionID), run.ID)
	if err != nil {
		slog.Warn("世代圍籬查不到舊 run；這一則照既有規則處理", "bot", botID, "error", err)
		return Ownership{Kind: Unproven, Why: WhyLookupFailed}
	}
	return Decide(now, ev, prior)
}

func priorRun(ctx context.Context, q db.CoreConn, botID, sessionID, runID string) (*string, error) {
	rows, err := q.QueryContext(ctx, priorRunSQL, botID, sessionID, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var id string
	if err := rows.Scan(db.StrictDests(&id)...); err != nil {
		return nil, err
	}
	return &id, nil
}
