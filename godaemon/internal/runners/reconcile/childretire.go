package reconcile

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	RetireRecordKind             = "retire_child"
	RestoreGraceSecs       int64 = 10 * 60
	retireNoticeWindow           = 3600
	retireRefusedKind            = "child_retire_refused"
	retireHoldKind               = "child_retirement_hold"
	retireGraceKind              = "child_retirement_grace"
	retireHoldCleared            = "cleared:"
	retireHoldNameTaken          = "agent_name_taken: herdr refused to start `%s`; ownership is uncertain"
	retireHoldClearedBody        = retireHoldCleared + " a later in-pane restart succeeded"
	retireISOLayout              = "2006-01-02T15:04:05.000Z"
	msgRetirePromote             = "the child has an unfinished promote"
	msgRetireGrace               = "child retirement grace period ends at %s"
	msgRetireRefusedAction       = "daemon 沒有刪它：這顆是 AGM 的（%s），隱式退役要人決定。確定不要了就 `agm bot delete %s --confirm-supervisor`；還要用就查它的 pane 為什麼不見了"
	sqlRetireSoftDelete          = `UPDATE bots SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL
               AND (? = 0 OR NOT EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = bots.id AND r.state IN ('starting','running','stopping')))`
	sqlRetireStillHere    = "SELECT EXISTS(SELECT 1 FROM bots WHERE id = ? AND deleted_at IS NULL)"
	sqlRetireLastRunID    = "SELECT id FROM runs WHERE bot_id = ? ORDER BY rowid DESC LIMIT 1"
	sqlRetireLastRunBrief = "SELECT state, agent_status, pane_id FROM runs WHERE bot_id = ? ORDER BY rowid DESC LIMIT 1"
	sqlRetireNoticeKey    = `SELECT event_key FROM supervisor_inbox
          WHERE supervisor_id=? AND kind='child_retire_refused' AND bot_id=? AND created_at >= ?
          ORDER BY created_at DESC, rowid DESC LIMIT 1`
	sqlPromoteTargetRan = `SELECT EXISTS(SELECT 1 FROM intents i
		JOIN bots b ON b.id=json_extract(i.payload_json,'$.new_id') AND b.deleted_at IS NULL
		JOIN runs r ON r.bot_id=b.id
		WHERE i.id=? AND (r.state IN ('running','stopping') OR
			(r.state<>'starting' AND r.ended_at<>r.started_at AND r.agent_status<>'unknown')))`
	sqlRetireHold        = "SELECT body FROM supervisor_notes WHERE supervisor_id=? AND kind='child_retirement_hold' ORDER BY created_at DESC, rowid DESC LIMIT 1"
	sqlRetireGrace       = "SELECT body FROM supervisor_notes WHERE supervisor_id=? AND kind='child_retirement_grace' ORDER BY created_at DESC, rowid DESC LIMIT 1"
	sqlRetireGraceInsert = "INSERT INTO supervisor_notes (id, supervisor_id, kind, body, version, created_at) VALUES (?,?,?,?,1,?)"
)

type RetireMode int

const (
	RetireImplicit RetireMode = iota
	RetireExplicit
)

func (m RetireMode) String() string {
	if m == RetireImplicit {
		return "implicit"
	}
	return "explicit"
}

type RetireOutcome string

const (
	RetireRetired     RetireOutcome = "retired"
	RetireAlreadyGone RetireOutcome = "already_gone"
	RetireRefused     RetireOutcome = "refused"
	RetireUnreadable  RetireOutcome = "unreadable"
	RetireHandedOff   RetireOutcome = "handed_off"
	RetireShareBot    RetireOutcome = "share_bot"
	RetireProtected   RetireOutcome = "protected"
)

type RetirePane string

const (
	RetirePaneGone    RetirePane = "gone"
	RetirePanePresent RetirePane = "present"
	RetirePaneUnknown RetirePane = "unknown"
)

var retireObservedClose = []string{"pane exited", "workspace closed"}

func RetireCause(why string, exitReason *string, pane RetirePane) string {
	switch why {
	case "promoted", "promote_recovered":
		return "promoted"
	case "parent_replaced_child":
		return "parent_replaced_child"
	case "herdr_maintenance_closed":
		return "herdr_restarted"
	}
	switch {
	case pane == RetirePaneGone && exitReason != nil && (*exitReason == retireObservedClose[0] || *exitReason == retireObservedClose[1]):
		return "pane_closed"
	case pane == RetirePanePresent:
		return "agent_missing"
	}
	return "unconfirmed"
}

type RetireOwned interface {
	Owns(b db.Bot) bool
	Role(b db.Bot) string
}

type RetireRoutes interface {
	CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	SessionForRun(ctx context.Context, run ports.RunID) (*ports.SessionID, error)
}

type RetireHerdr interface {
	PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error)
}

type RetireMaintenance interface {
	HerdrMaintenanceActive(ctx context.Context) (bool, error)
}

type RetireDrafts interface {
	ClearKeys(ctx context.Context, keys []string)
}

type RetireDeps struct {
	Store        *db.CoreStore
	Routes       RetireRoutes
	Herdr        RetireHerdr
	Owned        func(ctx context.Context) (RetireOwned, error)
	Maintenance  RetireMaintenance
	Drafts       RetireDrafts
	Events       Events
	Clock        ports.Clock
	BootID       func() string
	AfterRetired func()
	Log          *slog.Logger
}

type ChildRetire struct {
	deps     RetireDeps
	beforeTx func(botID string)
}

func NewChildRetire(deps RetireDeps) (*ChildRetire, error) {
	if deps.Store == nil || deps.Routes == nil || deps.Herdr == nil || deps.Owned == nil || deps.Maintenance == nil ||
		deps.Drafts == nil || deps.Events == nil || deps.Clock == nil || deps.BootID == nil || deps.AfterRetired == nil {
		return nil, ErrNotReady
	}
	return &ChildRetire{deps: deps}, nil
}

func (c *ChildRetire) log() *slog.Logger {
	if c.deps.Log != nil {
		return c.deps.Log
	}
	return slog.Default()
}

var errRetireRollback = errors.New("child retirement rolled back")

func retireCallSite(skip int) string {
	_, file, line, ok := runtime.Caller(skip + 1)
	if !ok {
		return "-"
	}
	if at := strings.LastIndex(file, "/godaemon/"); at >= 0 {
		file = file[at+1:]
	}
	return fmt.Sprintf("%s:%d", file, line)
}

func (c *ChildRetire) Retire(ctx context.Context, botID, why string, mode RetireMode) (RetireOutcome, error) {
	return c.retireAt(ctx, botID, why, mode, retireCallSite(1), "")
}

func (c *ChildRetire) RetirePromoted(ctx context.Context, botID, why, intentID string) (RetireOutcome, error) {
	if intentID == "" {
		return "", intents.ErrPromoteSuperseded
	}
	return c.retireAt(ctx, botID, why, RetireExplicit, retireCallSite(1), intentID)
}

func (c *ChildRetire) RetireChild(ctx context.Context, botID, why string) (bool, error) {
	out, err := c.retireThroughPort(ctx, botID, why, RetireImplicit, retireCallSite(1))
	return out == RetireUnreadable, err
}

func (c *ChildRetire) RetireExplicitly(ctx context.Context, botID, why string) (bool, error) {
	out, err := c.retireThroughPort(ctx, botID, why, RetireExplicit, retireCallSite(1))
	return out == RetireRetired, err
}

func (c *ChildRetire) retireThroughPort(ctx context.Context, botID, why string, mode RetireMode, at string) (RetireOutcome, error) {
	out, err := c.retireAt(ctx, botID, why, mode, at, "")
	if err == nil && out == RetireRetired {
		c.deps.AfterRetired()
	}
	return out, err
}

func (c *ChildRetire) HerdrMaintenanceActive(ctx context.Context) (bool, error) {
	return c.deps.Maintenance.HerdrMaintenanceActive(ctx)
}

func (c *ChildRetire) RetirementBlock(ctx context.Context, botID string) (*string, error) {
	var reason *string
	err := c.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		reason, err = RetirementBlockOn(ctx, q, botID)
		return err
	})
	return reason, err
}

func retireFirstString(ctx context.Context, q db.CoreConn, stmt string, args ...any) (*string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var v sql.NullString
	if err := rows.Scan(db.StrictDests(&v)...); err != nil {
		return nil, err
	}
	if !v.Valid {
		return nil, rows.Err()
	}
	return &v.String, rows.Err()
}

func retireCmpTS(a, b string) int {
	ta, okA := rstime.ParseRFC3339(a)
	tb, okB := rstime.ParseRFC3339(b)
	if okA && okB {
		return ta.Compare(tb)
	}
	return strings.Compare(a, b)
}

func RetirementBlockOn(ctx context.Context, q db.CoreConn, botID string) (*string, error) {
	protected, err := intents.PromoteProtectedOn(ctx, q, botID)
	if err != nil {
		return nil, fmt.Errorf("read open promote intent: %w", err)
	}
	if protected {
		reason := msgRetirePromote
		return &reason, nil
	}
	hold, err := retireFirstString(ctx, q, sqlRetireHold, botID)
	if err != nil {
		return nil, err
	}
	if hold != nil && !strings.HasPrefix(*hold, retireHoldCleared) {
		return hold, nil
	}
	until, err := retireFirstString(ctx, q, sqlRetireGrace, botID)
	if err != nil {
		return nil, err
	}
	if until != nil && retireCmpTS(*until, db.Now()) > 0 {
		reason := fmt.Sprintf(msgRetireGrace, *until)
		return &reason, nil
	}
	return nil, nil
}

func retireNote(ctx context.Context, q db.CoreConn, botID, kind, body string) error {
	_, err := q.ExecContext(ctx, sqlRetireGraceInsert, db.NewULID(), botID, kind, body, db.Now())
	return err
}

func RecordRetirementGraceOn(ctx context.Context, q db.CoreConn, botID string) (string, error) {
	until := db.IsoIn(RestoreGraceSecs)
	if err := retireNote(ctx, q, botID, retireGraceKind, until); err != nil {
		return "", err
	}
	return until, nil
}

type ChildSafety struct{ Store *db.CoreStore }

func (s ChildSafety) note(ctx context.Context, botID, kind, body string) error {
	return s.Store.Write(ctx, func(q db.CoreConn) error { return retireNote(ctx, q, botID, kind, body) })
}

func (s ChildSafety) RecordRetirementGrace(ctx context.Context, botID string) error {
	return s.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := RecordRetirementGraceOn(ctx, q, botID)
		return err
	})
}

func (s ChildSafety) HoldAfterNameTaken(ctx context.Context, botID, agent string) error {
	return s.note(ctx, botID, retireHoldKind, fmt.Sprintf(retireHoldNameTaken, agent))
}

func (s ChildSafety) ClearAfterSuccessfulRestart(ctx context.Context, botID string) error {
	return s.note(ctx, botID, retireHoldKind, retireHoldClearedBody)
}

func (s ChildSafety) ClearRetirementGrace(ctx context.Context, botID string) error {
	return s.note(ctx, botID, retireGraceKind, db.Now())
}

func (c *ChildRetire) retireAt(ctx context.Context, botID, why string, mode RetireMode, at string, intentID string) (RetireOutcome, error) {
	var bot *db.Bot
	if err := c.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	}); err != nil {
		return "", err
	}
	if bot == nil || bot.DeletedAt != nil {
		return RetireAlreadyGone, nil
	}
	implicit := mode == RetireImplicit
	if implicit {
		var to *string
		if err := c.deps.Store.Read(func(q db.CoreConn) error {
			var err error
			to, err = db.BotHandedOffTo(ctx, q, bot.ID)
			return err
		}); err != nil {
			return "", err
		}
		if to != nil {
			c.log().Info("child not retired: the project was handed off", "bot", bot.Name, "bot_id", bot.ID, "why", why, "handed_off_to", *to)
			return RetireHandedOff, nil
		}
		share := true
		shareErr := c.deps.Store.Read(func(q db.CoreConn) error {
			var err error
			share, err = db.IsShareBot(ctx, q, bot.ID)
			return err
		})
		if shareErr != nil || share {
			c.log().Info("bot not retired: it is a share bot (or that could not be read)", "bot", bot.Name, "bot_id", bot.ID, "why", why)
			return RetireShareBot, nil
		}
		if out := c.agmGuard(ctx, *bot, why); out != RetireRetired {
			return out, nil
		}
	}
	var host string
	if err := c.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return "", err
	}
	record, err := c.recordPayload(ctx, *bot, why, mode, at)
	if err != nil {
		return "", err
	}
	if c.beforeTx != nil {
		c.beforeTx(botID)
	}
	outcome := RetireRetired
	gate := int64(0)
	if implicit {
		gate = 1
	}
	err = c.deps.Store.Write(ctx, func(q db.CoreConn) error {
		if intentID != "" {
			if err := intents.CheckPromoteOwnerOn(ctx, q, bot.ID, intentID); err != nil {
				return err
			}
			ran, err := scanCount(ctx, q, sqlPromoteTargetRan, intentID)
			if err != nil {
				return err
			}
			if ran == 0 {
				return errors.New("the promoted bot has no confirmed start")
			}
		}
		if implicit {
			to, err := db.BotHandedOffTo(ctx, q, bot.ID)
			switch {
			case err != nil:
				c.log().Warn("child kept because its handoff could not be rechecked", "bot", bot.Name, "bot_id", bot.ID, "why", why, "error", err)
				outcome = RetireUnreadable
				return errRetireRollback
			case to != nil:
				c.log().Info("child not retired: handoff was committed during reconcile", "bot", bot.Name, "bot_id", bot.ID, "why", why, "handed_off_to", *to)
				outcome = RetireHandedOff
				return errRetireRollback
			}
			reason, err := RetirementBlockOn(ctx, q, bot.ID)
			switch {
			case err != nil:
				c.log().Warn("child kept because its retirement guard could not be rechecked", "bot", bot.Name, "bot_id", bot.ID, "why", why, "error", err)
				outcome = RetireUnreadable
				return errRetireRollback
			case reason != nil:
				c.log().Info("child not retired: a retirement guard was committed during reconcile", "bot", bot.Name, "bot_id", bot.ID, "why", why, "reason", *reason)
				outcome = RetireProtected
				return errRetireRollback
			}
		}
		if _, err := intents.RecordDone(ctx, q, RetireRecordKind, bot.ID, host, record); err != nil {
			return err
		}
		res, err := q.ExecContext(ctx, sqlRetireSoftDelete, db.Now(), bot.ID, gate)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if intentID != "" {
				return intents.CompletePromoteRetirementOn(ctx, q, bot.ID, intentID)
			}
			return nil
		}
		still, err := retireStillHere(ctx, q, bot.ID)
		if err != nil {
			return err
		}
		outcome = RetireAlreadyGone
		if still {
			c.log().Info("child not retired: it came back with a live run after the retirement was decided", "bot", bot.Name, "bot_id", bot.ID, "why", why, "caller", at)
			outcome = RetireProtected
		}
		return errRetireRollback
	})
	if errors.Is(err, errRetireRollback) {
		return outcome, nil
	}
	if err != nil {
		return "", err
	}
	c.log().Info("child retired", "bot", bot.Name, "bot_id", bot.ID, "why", why, "cause", record["cause"], "caller", at,
		"http", configcheck.HTTPCaller(ctx), "mode", mode.String())
	c.deps.Drafts.ClearKeys(ctx, []string{"bot:" + bot.ID})
	if err := c.deps.Events.Emit(ctx, "project_changed", map[string]any{"project_id": bot.ProjectID}); err != nil {
		c.log().Warn("child retired but project_changed could not be emitted", "bot_id", bot.ID, "error", err)
	}
	return RetireRetired, nil
}

func retireStillHere(ctx context.Context, q db.CoreConn, botID string) (bool, error) {
	rows, err := q.QueryContext(ctx, sqlRetireStillHere, botID)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	var still bool
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&still)...); err != nil {
			return false, err
		}
	}
	return still, rows.Err()
}

func retireOpt(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

func (c *ChildRetire) recordPayload(ctx context.Context, bot db.Bot, why string, mode RetireMode, at string) (map[string]any, error) {
	var run *db.Run
	if err := c.deps.Store.Read(func(q db.CoreConn) error {
		id, err := retireFirstString(ctx, q, sqlRetireLastRunID, bot.ID)
		if err != nil || id == nil {
			return err
		}
		run, err = db.Fetch[db.Run](ctx, q, *id)
		return err
	}); err != nil {
		return nil, err
	}
	pane := RetirePaneUnknown
	var exitReason *string
	var last any
	if run != nil {
		exitReason = run.ExitReason
		pane = c.paneState(ctx, *run)
		last = map[string]any{
			"id": run.ID, "state": run.State, "pane_id": retireOpt(run.PaneID), "ended_at": retireOpt(run.EndedAt), "exit_reason": retireOpt(exitReason),
		}
	}
	return map[string]any{
		"why":           why,
		"cause":         RetireCause(why, exitReason, pane),
		"mode":          mode.String(),
		"call_site":     at,
		"requested_by":  configcheck.HTTPCaller(ctx),
		"boot_id":       c.deps.BootID(),
		"name":          bot.Name,
		"project_id":    bot.ProjectID,
		"parent_bot_id": retireOpt(bot.ParentBotID),
		"pane":          string(pane),
		"last_run":      last,
	}, nil
}

func (c *ChildRetire) paneState(ctx context.Context, run db.Run) RetirePane {
	if run.PaneID == nil {
		return RetirePaneUnknown
	}
	var to *string
	var host string
	if err := c.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		if to, err = db.BotHandedOffTo(ctx, q, run.BotID); err != nil {
			return err
		}
		host, err = db.BotHost(ctx, q, run.BotID)
		return err
	}); err != nil || to != nil {
		return RetirePaneUnknown
	}
	session, err := c.deps.Routes.SessionForRun(ctx, run.ID)
	if err != nil || session == nil {
		return RetirePaneUnknown
	}
	fence, err := c.deps.Routes.CurrentFence(ctx, host)
	if err != nil || fence == nil {
		return RetirePaneUnknown
	}
	got, err := c.deps.Herdr.PaneGet(ctx, *fence, *session, *run.PaneID)
	switch {
	case err != nil:
		return RetirePaneUnknown
	case got == nil:
		return RetirePaneGone
	}
	return RetirePanePresent
}

func (c *ChildRetire) agmGuard(ctx context.Context, bot db.Bot, why string) RetireOutcome {
	owned, err := c.deps.Owned(ctx)
	if err != nil || owned == nil {
		c.log().Warn("cannot read which bots are AGM's; child kept this pass", "bot", bot.Name, "why", why, "error", err)
		return RetireUnreadable
	}
	if !owned.Owns(bot) {
		return RetireRetired
	}
	role := owned.Role(bot)
	payload := map[string]any{
		"bot_id":        bot.ID,
		"name":          bot.Name,
		"project_id":    bot.ProjectID,
		"parent_bot_id": retireOpt(bot.ParentBotID),
		"role":          role,
		"why":           why,
		"last_run":      c.lastRunBrief(ctx, bot.ID),
		"action":        fmt.Sprintf(msgRetireRefusedAction, role, bot.ID),
	}
	key := c.noticeKey(ctx, bot.ID, c.deps.Clock.Now())
	if _, _, err := supervisorinbox.PushInbox(ctx, c.deps.Store, key, retireRefusedKind, nil, &bot.ID, nil, payload); err != nil {
		c.log().Error("refused to retire an AGM child; the inbox row could not be written", "bot", bot.Name, "role", role, "why", why, "error", err)
	} else {
		c.log().Warn("refused to retire an AGM child; patrol notified", "bot", bot.Name, "role", role, "why", why)
	}
	return RetireRefused
}

func (c *ChildRetire) lastRunBrief(ctx context.Context, botID string) any {
	var last any
	_ = c.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlRetireLastRunBrief, botID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		if !rows.Next() {
			return rows.Err()
		}
		var state, status string
		var pane sql.NullString
		if err := rows.Scan(db.StrictDests(&state, &status, &pane)...); err != nil {
			return err
		}
		brief := map[string]any{"state": state, "agent_status": status, "pane_id": nil}
		if pane.Valid {
			brief["pane_id"] = pane.String
		}
		last = brief
		return rows.Err()
	})
	return last
}

func (c *ChildRetire) noticeKey(ctx context.Context, botID string, now time.Time) string {
	since := now.Add(-retireNoticeWindow * time.Second).UTC().Format(retireISOLayout)
	var found *string
	err := c.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		found, err = retireFirstString(ctx, q, sqlRetireNoticeKey, supervisorinbox.SupervisorID, botID, since)
		return err
	})
	switch {
	case err != nil:
		c.log().Warn("cannot look for an earlier retire refusal; opening a new dedupe window", "bot_id", botID, "error", err)
	case found != nil:
		return *found
	}
	return freshRetireNoticeKey(botID, now)
}

func freshRetireNoticeKey(botID string, now time.Time) string {
	secs := now.Unix()
	slot := secs / retireNoticeWindow
	if secs%retireNoticeWindow < 0 {
		slot--
	}
	return fmt.Sprintf("child_retire_refused:%s:%d", botID, slot)
}
