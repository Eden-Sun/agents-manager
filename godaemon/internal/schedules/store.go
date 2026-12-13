package schedules

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Schedule struct {
	ID                string  `json:"id"`
	ProjectID         string  `json:"project_id"`
	BotID             string  `json:"bot_id"`
	Name              string  `json:"name"`
	Prompt            string  `json:"prompt"`
	Mode              string  `json:"mode"`
	TZ                string  `json:"tz"`
	SpecJSON          string  `json:"spec_json"`
	NextDue           *string `json:"next_due"`
	Enabled           int64   `json:"enabled"`
	Generation        int64   `json:"generation"`
	Notify            string  `json:"notify"`
	ClearAfter        int64   `json:"clear_after"`
	RetryCount        int64   `json:"retry_count"`
	RetryIntervalMins int64   `json:"retry_interval_mins"`
	RetryDeadlineMins int64   `json:"retry_deadline_mins"`
	FromBase          int64   `json:"from_base"`
	CodeNo            int64   `json:"-"`
	CreateCRID        *string `json:"-"`
	CreateFP          *string `json:"-"`
	CreatedAt         string  `json:"created_at"`
	UpdatedAt         string  `json:"updated_at"`
	DeletedAt         *string `json:"deleted_at"`
}

func (s *Schedule) Code() string { return CodeOf(s.CodeNo) }

func CodeOf(codeNo int64) string { return "S" + strconv.FormatInt(codeNo, 10) }

var codeKeyRE = regexp.MustCompile(`^[Ss]([0-9]{1,9})$`)

func ParseCode(key string) (int64, bool) {
	m := codeKeyRE.FindStringSubmatch(key)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func ResolveKey(ctx context.Context, q db.CoreConn, key string) (string, error) {
	n, ok := ParseCode(key)
	if !ok {
		return key, nil
	}
	var id string
	found, err := scanOne(ctx, q, "SELECT id FROM schedules WHERE code_no = ?", []any{n}, &id)
	if err != nil {
		return "", err
	}
	if !found {
		return key, nil
	}
	return id, nil
}

type Occurrence struct {
	ID               string  `json:"id"`
	ScheduleID       string  `json:"schedule_id"`
	Source           string  `json:"source"`
	ScheduledFor     string  `json:"scheduled_for"`
	Generation       int64   `json:"generation"`
	BotID            string  `json:"bot_id"`
	Prompt           string  `json:"prompt"`
	SlotLabel        *string `json:"slot_label"`
	ClientRequestID  *string `json:"client_request_id"`
	Status           string  `json:"status"`
	WaitingReason    *string `json:"waiting_reason"`
	MergedCount      int64   `json:"merged_count"`
	ConversationID   *string `json:"conversation_id"`
	TurnID           *string `json:"turn_id"`
	Error            *string `json:"error"`
	Outcome          *string `json:"outcome"`
	OutcomeSummary   *string `json:"outcome_summary"`
	ReplyMessageID   *string `json:"reply_message_id"`
	AttemptNo        int64   `json:"attempt_no"`
	NextRetryAt      *string `json:"next_retry_at"`
	FirstStartedAt   *string `json:"first_started_at"`
	AttemptStartedAt *string `json:"attempt_started_at"`
	RunnerJSON       *string `json:"-"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
}

type Transition struct {
	ScheduleID   string
	ScheduleName string
	ScheduleCode string
	ProjectID    string
	OccurrenceID string
	Status       string
	Notify       string
	Error        *string
	BotID        string
	ClearAfter   bool
	Outcome      string
	AttemptNo    int64
}

func WantsNotice(notify, outcome string) bool {
	switch notify {
	case "all":
		return outcome == "success" || outcome == "failed" || outcome == "refused" || outcome == "unknown"
	case "failure":
		return outcome == "failed" || outcome == "refused" || outcome == "unknown"
	}
	return false
}

const scheduleCols = "id, project_id, bot_id, name, prompt, mode, tz, spec_json, next_due, enabled, generation, notify, clear_after, retry_count, retry_interval_mins, retry_deadline_mins, from_base, code_no, create_crid, create_fp, created_at, updated_at, deleted_at"

const occurrenceCols = "id, schedule_id, source, scheduled_for, generation, bot_id, prompt, slot_label, client_request_id, status, waiting_reason, merged_count, conversation_id, turn_id, error, outcome, outcome_summary, reply_message_id, attempt_no, next_retry_at, first_started_at, attempt_started_at, runner_json, created_at, updated_at"

func scanSchedule(sc interface{ Scan(...any) error }) (*Schedule, error) {
	s := &Schedule{}
	err := sc.Scan(db.StrictDests(&s.ID, &s.ProjectID, &s.BotID, &s.Name, &s.Prompt, &s.Mode, &s.TZ, &s.SpecJSON, &s.NextDue, &s.Enabled, &s.Generation, &s.Notify, &s.ClearAfter, &s.RetryCount, &s.RetryIntervalMins, &s.RetryDeadlineMins, &s.FromBase, &s.CodeNo, &s.CreateCRID, &s.CreateFP, &s.CreatedAt, &s.UpdatedAt, &s.DeletedAt)...)
	return s, err
}

func scanOccurrence(sc interface{ Scan(...any) error }) (*Occurrence, error) {
	o := &Occurrence{}
	err := sc.Scan(db.StrictDests(&o.ID, &o.ScheduleID, &o.Source, &o.ScheduledFor, &o.Generation, &o.BotID, &o.Prompt, &o.SlotLabel, &o.ClientRequestID, &o.Status, &o.WaitingReason, &o.MergedCount, &o.ConversationID, &o.TurnID, &o.Error, &o.Outcome, &o.OutcomeSummary, &o.ReplyMessageID, &o.AttemptNo, &o.NextRetryAt, &o.FirstStartedAt, &o.AttemptStartedAt, &o.RunnerJSON, &o.CreatedAt, &o.UpdatedAt)...)
	return o, err
}

func querySchedules(ctx context.Context, q db.CoreConn, where string, args ...any) ([]Schedule, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+scheduleCols+" FROM schedules "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func queryOccurrences(ctx context.Context, q db.CoreConn, where string, args ...any) ([]Occurrence, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+occurrenceCols+" FROM schedule_occurrences "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Occurrence{}
	for rows.Next() {
		o, err := scanOccurrence(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

func one[T any](items []T, err error) (*T, error) {
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return &items[0], nil
}

func InsertSchedule(ctx context.Context, q db.CoreConn, s *Schedule) error {
	_, err := q.ExecContext(ctx, `INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, next_due, enabled, generation, notify, clear_after, retry_count, retry_interval_mins, retry_deadline_mins, from_base, create_crid, create_fp, created_at, updated_at, deleted_at, code_no)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,NULL,(SELECT COALESCE(MAX(code_no),0)+1 FROM schedules))`,
		s.ID, s.ProjectID, s.BotID, s.Name, s.Prompt, s.Mode, s.TZ, s.SpecJSON, s.NextDue, s.Enabled, s.Generation, s.Notify, s.ClearAfter, s.RetryCount, s.RetryIntervalMins, s.RetryDeadlineMins, s.FromBase, s.CreateCRID, s.CreateFP, s.CreatedAt, s.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert schedule：%w", err)
	}
	return nil
}

func GetSchedule(ctx context.Context, q db.CoreConn, id string) (*Schedule, error) {
	return one(querySchedules(ctx, q, "WHERE id = ?", id))
}

func FindByCreateKey(ctx context.Context, q db.CoreConn, projectID, crid string) (*Schedule, error) {
	return one(querySchedules(ctx, q, "WHERE project_id = ? AND create_crid = ?", projectID, crid))
}

func ListSchedules(ctx context.Context, q db.CoreConn, projectID string) ([]Schedule, error) {
	return querySchedules(ctx, q, "WHERE project_id = ? AND deleted_at IS NULL ORDER BY created_at, id", projectID)
}

func ListDue(ctx context.Context, q db.CoreConn, now string) ([]Schedule, error) {
	return querySchedules(ctx, q, "WHERE enabled = 1 AND deleted_at IS NULL AND next_due IS NOT NULL AND next_due <= ? ORDER BY next_due, id", now)
}

func OpenOccurrence(ctx context.Context, q db.CoreConn, scheduleID string) (*Occurrence, error) {
	return one(queryOccurrences(ctx, q, "WHERE schedule_id = ? AND status IN ('pending','queued') LIMIT 1", scheduleID))
}

func OpenOccurrences(ctx context.Context, q db.CoreConn) ([]Occurrence, error) {
	return queryOccurrences(ctx, q, "WHERE status IN ('pending','queued') ORDER BY created_at, id")
}

func GetOccurrence(ctx context.Context, q db.CoreConn, id string) (*Occurrence, error) {
	return one(queryOccurrences(ctx, q, "WHERE id = ?", id))
}

func InsertOccurrence(ctx context.Context, q db.CoreConn, o *Occurrence) error {
	_, err := q.ExecContext(ctx, `INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, slot_label, client_request_id, status, merged_count, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,'pending',0,?,?)`,
		o.ID, o.ScheduleID, o.Source, o.ScheduledFor, o.Generation, o.BotID, o.Prompt, o.SlotLabel, o.ClientRequestID, o.CreatedAt, o.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert schedule occurrence：%w", err)
	}
	return nil
}

func MergeIntoOpen(ctx context.Context, q db.CoreConn, occurrenceID, now string) error {
	_, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET merged_count = merged_count + 1, updated_at = ? WHERE id = ?", now, occurrenceID)
	return err
}

func SetNextDue(ctx context.Context, q db.CoreConn, scheduleID string, next *string, now string) error {
	_, err := q.ExecContext(ctx, "UPDATE schedules SET next_due = ?, updated_at = ? WHERE id = ?", next, now, scheduleID)
	return err
}

func runnerSnapshot(ctx context.Context, q db.CoreConn, occurrenceID string) (*string, error) {
	var name, kind string
	var model, effort, identity, runID, runModel, runEffort, runIdentity sql.NullString
	found, err := scanOne(ctx, q, `SELECT b.name, b.kind, b.model, b.effort, b.identity, r.id, r.runtime_model, r.runtime_effort, r.runtime_identity
		FROM schedule_occurrences o JOIN bots b ON b.id = o.bot_id
		LEFT JOIN runs r ON r.bot_id = b.id AND r.state IN ('starting','running','stopping')
		WHERE o.id = ? LIMIT 1`, []any{occurrenceID}, &name, &kind, &model, &effort, &identity, &runID, &runModel, &runEffort, &runIdentity)
	if err != nil || !found {
		return nil, err
	}
	live := runID.Valid && runModel.Valid
	pick := func(run, bot sql.NullString) any {
		if live {
			if run.Valid {
				return run.String
			}
			if bot.Valid {
				return bot.String
			}
			return nil
		}
		if bot.Valid {
			return bot.String
		}
		return nil
	}
	source := "bot"
	if live {
		source = "run"
	}
	raw, err := serdejson.MarshalSorted(map[string]any{
		"bot_name": name,
		"kind":     kind,
		"model":    pick(runModel, model),
		"effort":   pick(runEffort, effort),
		"identity": pick(runIdentity, identity),
		"source":   source,
	})
	if err != nil {
		return nil, err
	}
	s := string(raw)
	return &s, nil
}

func MarkStarted(ctx context.Context, q db.CoreConn, occurrenceID, now string) error {
	runner, err := runnerSnapshot(ctx, q, occurrenceID)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE schedule_occurrences SET first_started_at = COALESCE(first_started_at, ?), attempt_started_at = COALESCE(attempt_started_at, ?), runner_json = CASE WHEN attempt_started_at IS NULL THEN ? ELSE runner_json END WHERE id = ? AND status = 'pending'`,
		now, now, runner, occurrenceID)
	return err
}

func BindQueued(ctx context.Context, q db.CoreConn, occurrenceID, conversationID, turnID, now string) error {
	res, err := q.ExecContext(ctx, `UPDATE schedule_occurrences SET status = 'queued', conversation_id = ?, turn_id = ?, waiting_reason = NULL, next_retry_at = NULL, outcome = NULL, outcome_summary = NULL, reply_message_id = NULL, error = NULL, updated_at = ?
		WHERE id = ? AND status = 'pending'`, conversationID, turnID, now, occurrenceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("occurrence %s 已不是 pending，不能綁定 turn", occurrenceID)
	}
	return nil
}

func SetWaitingReason(ctx context.Context, q db.CoreConn, occurrenceID string, reason *string, now string) (bool, error) {
	res, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET waiting_reason = ?, updated_at = ? WHERE id = ? AND status = 'pending' AND waiting_reason IS NOT ?",
		reason, now, occurrenceID, reason)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func FinishOpen(ctx context.Context, q db.CoreConn, occurrenceID, status, why, now string) error {
	_, err := q.ExecContext(ctx, `UPDATE schedule_occurrences SET status = ?, error = ?, waiting_reason = NULL, outcome = CASE WHEN ? = 'failed' THEN 'failed' ELSE 'unknown' END, outcome_summary = ?, updated_at = ? WHERE id = ? AND status IN ('pending','queued')`,
		status, why, status, schedcore.Summary(why), now, occurrenceID)
	return err
}

func minutes(n int64) time.Duration { return time.Duration(n) * time.Minute }

func LastFinished(ctx context.Context, q db.CoreConn, scheduleID string) (*Occurrence, error) {
	return one(queryOccurrences(ctx, q, "WHERE schedule_id = ? AND status NOT IN ('pending','queued') ORDER BY created_at DESC, id DESC LIMIT 1", scheduleID))
}

func History(ctx context.Context, q db.CoreConn, scheduleID string, limit, offset int64) ([]Occurrence, error) {
	return queryOccurrences(ctx, q, "WHERE schedule_id = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?", scheduleID, limit, offset)
}

func FindRequest(ctx context.Context, q db.CoreConn, scheduleID, crid string, dry bool) (*string, error) {
	table := "schedule_manual_requests"
	if dry {
		table = "schedule_dry_run_requests"
	}
	var id string
	found, err := scanOne(ctx, q, "SELECT occurrence_id FROM "+table+" WHERE schedule_id = ? AND client_request_id = ?", []any{scheduleID, crid}, &id)
	if err != nil || !found {
		return nil, err
	}
	return &id, nil
}

func BindRequest(ctx context.Context, q db.CoreConn, scheduleID, crid, occurrenceID, now string, dry bool) error {
	table := "schedule_manual_requests"
	if dry {
		table = "schedule_dry_run_requests"
	}
	_, err := q.ExecContext(ctx, "INSERT INTO "+table+" (schedule_id, client_request_id, occurrence_id, created_at) VALUES (?,?,?,?)", scheduleID, crid, occurrenceID, now)
	if err != nil {
		return fmt.Errorf("bind manual request：%w", err)
	}
	return nil
}

func RetryAt(s *Schedule, o *Occurrence, outcome, now string) *string {
	if o.Source == "dry_run" || outcome != "failed" || s.Enabled != 1 || s.DeletedAt != nil || s.Generation != o.Generation || o.AttemptNo > s.RetryCount {
		return nil
	}
	due, ok := rstime.ParseRFC3339(o.ScheduledFor)
	if !ok {
		return nil
	}
	at, ok := rstime.ParseRFC3339(now)
	if !ok {
		return nil
	}
	retry := at.Add(minutes(s.RetryIntervalMins))
	deadline := due.Add(minutes(s.RetryDeadlineMins))
	if millis(retry) > millis(deadline) {
		return nil
	}
	v := retry.ISOMillis()
	return &v
}

func millis(t rstime.Time) int64 {
	sec, nanos := t.Split()
	return sec*1000 + int64(nanos/1_000_000)
}

func spanMS(from, to string) (int64, bool) {
	a, ok := rstime.ParseRFC3339(from)
	if !ok {
		return 0, false
	}
	b, ok := rstime.ParseRFC3339(to)
	if !ok {
		return 0, false
	}
	d := millis(b) - millis(a)
	if d < 0 {
		d = 0
	}
	return d, true
}

func scanOne(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	return true, rows.Scan(db.StrictDests(dest...)...)
}
