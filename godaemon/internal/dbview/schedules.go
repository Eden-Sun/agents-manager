package dbview

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	coredb "github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const ScheduleColumns = `id, project_id, bot_id, name, prompt, mode, tz, spec_json, next_due, enabled,
	generation, notify, clear_after, retry_count, retry_interval_mins, retry_deadline_mins, from_base, code_no, created_at, updated_at`

const eligibleBotSQL = `SELECT b.kind, b.project_id FROM bots b JOIN projects p ON p.id = b.project_id
	WHERE b.id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL
	AND b.managed_by = 'user' AND b.parent_bot_id IS NULL
	AND NOT EXISTS (SELECT 1 FROM bot_shares s WHERE s.bot_id = b.id)
	AND NOT EXISTS (SELECT 1 FROM shared_bots s WHERE s.bot_id = b.id AND s.profile = 'restricted')`

const OccurrenceColumns = `id, schedule_id, source, scheduled_for, generation, bot_id, prompt, slot_label,
	client_request_id, status, waiting_reason, merged_count, conversation_id, turn_id, error, outcome,
	outcome_summary, reply_message_id, attempt_no, next_retry_at, first_started_at, attempt_started_at,
	runner_json, created_at, updated_at`

type Schedule struct {
	ID                string  `json:"id"`
	Code              string  `json:"code"`
	ProjectID         string  `json:"project_id"`
	BotID             string  `json:"bot_id"`
	BotAvailable      bool    `json:"bot_available"`
	Name              string  `json:"name"`
	Prompt            string  `json:"prompt"`
	Mode              string  `json:"mode"`
	TZ                string  `json:"tz"`
	Spec              any     `json:"spec"`
	NextDue           *string `json:"next_due"`
	Enabled           bool    `json:"enabled"`
	Generation        int64   `json:"generation"`
	Notify            string  `json:"notify"`
	RetryCount        int64   `json:"retry_count"`
	RetryIntervalMins int64   `json:"retry_interval_mins"`
	RetryDeadlineMins int64   `json:"retry_deadline_mins"`
	ClearAfter        bool    `json:"clear_after"`
	FromBase          bool    `json:"from_base"`
	BotDedicated      bool    `json:"bot_dedicated"`
	CreatedAt         string  `json:"created_at"`
	UpdatedAt         string  `json:"updated_at"`
	Open              any     `json:"open"`
	Last              any     `json:"last"`
}

func ScanSchedule(s RowScanner) (Schedule, error) {
	var sc Schedule
	var nextDue sql.NullString
	var specJSON string
	var codeNo, enabled, clearAfter, fromBase int64
	err := s.Scan(coredb.StrictDests(&sc.ID, &sc.ProjectID, &sc.BotID, &sc.Name, &sc.Prompt, &sc.Mode, &sc.TZ, &specJSON, &nextDue,
		&enabled, &sc.Generation, &sc.Notify, &clearAfter, &sc.RetryCount, &sc.RetryIntervalMins, &sc.RetryDeadlineMins,
		&fromBase, &codeNo, &sc.CreatedAt, &sc.UpdatedAt)...)
	if err != nil {
		return Schedule{}, err
	}
	sc.Code = "S" + strconv.FormatInt(codeNo, 10)
	sc.Spec = JSONOrNull(specJSON)
	sc.NextDue = NullStr(nextDue)
	sc.Enabled = enabled != 0
	sc.ClearAfter = clearAfter != 0
	sc.FromBase = fromBase != 0
	return sc, nil
}

func Enrich(ctx context.Context, db *sql.DB, sc *Schedule) error {
	var err error
	if sc.BotAvailable, err = botAvailable(ctx, db, sc.BotID, sc.ProjectID); err != nil {
		return err
	}
	if sc.BotDedicated, err = botDedicated(ctx, db, sc.BotID); err != nil {
		return err
	}
	if sc.Open, err = optionalView(ctx, db, `SELECT `+OccurrenceColumns+` FROM schedule_occurrences
		WHERE schedule_id = ? AND status IN ('pending','queued') LIMIT 1`, sc.ID); err != nil {
		return err
	}
	if sc.Last, err = optionalView(ctx, db, `SELECT `+OccurrenceColumns+` FROM schedule_occurrences
		WHERE schedule_id = ? AND status NOT IN ('pending','queued') ORDER BY created_at DESC, id DESC LIMIT 1`, sc.ID); err != nil {
		return err
	}
	return nil
}

func botAvailable(ctx context.Context, db *sql.DB, botID, projectID string) (bool, error) {
	var kind, owner string
	err := db.QueryRowContext(ctx, eligibleBotSQL, botID).Scan(coredb.StrictDests(&kind, &owner)...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return owner == projectID, nil
}

func botDedicated(ctx context.Context, db *sql.DB, botID string) (bool, error) {
	var role sql.NullString
	err := db.QueryRowContext(ctx, "SELECT role FROM bots WHERE id = ?", botID).Scan(coredb.StrictDests(&role)...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return role.Valid && role.String == "scheduler", nil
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
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
	runnerJSON       sql.NullString
}

func ScanOccurrence(s RowScanner) (Occurrence, error) {
	var o Occurrence
	var slot, crid, waiting, conv, turn, errText, outcome, summary, reply, nextRetry, firstStarted, attemptStarted sql.NullString
	err := s.Scan(coredb.StrictDests(&o.ID, &o.ScheduleID, &o.Source, &o.ScheduledFor, &o.Generation, &o.BotID, &o.Prompt, &slot,
		&crid, &o.Status, &waiting, &o.MergedCount, &conv, &turn, &errText, &outcome,
		&summary, &reply, &o.AttemptNo, &nextRetry, &firstStarted, &attemptStarted,
		&o.runnerJSON, &o.CreatedAt, &o.UpdatedAt)...)
	if err != nil {
		return Occurrence{}, err
	}
	o.SlotLabel = NullStr(slot)
	o.ClientRequestID = NullStr(crid)
	o.WaitingReason = NullStr(waiting)
	o.ConversationID = NullStr(conv)
	o.TurnID = NullStr(turn)
	o.Error = NullStr(errText)
	o.Outcome = NullStr(outcome)
	o.OutcomeSummary = NullStr(summary)
	o.ReplyMessageID = NullStr(reply)
	o.NextRetryAt = NullStr(nextRetry)
	o.FirstStartedAt = NullStr(firstStarted)
	o.AttemptStartedAt = NullStr(attemptStarted)
	return o, nil
}

type attemptView struct {
	AttemptNo      int64   `json:"attempt_no"`
	TurnID         *string `json:"turn_id"`
	ReplyMessageID *string `json:"reply_message_id"`
	Outcome        string  `json:"outcome"`
	OutcomeSummary string  `json:"outcome_summary"`
	StartedAt      *string `json:"started_at"`
	FinishedAt     string  `json:"finished_at"`
	DurationMS     *int64  `json:"duration_ms"`
	Runner         any     `json:"runner"`
}

type OccurrenceView struct {
	Occurrence
	Attempts        []attemptView `json:"attempts"`
	Runner          any           `json:"runner"`
	StartedAt       *string       `json:"started_at"`
	DurationMS      *int64        `json:"duration_ms"`
	RunningSince    *string       `json:"running_since"`
	TurnStatus      *string       `json:"turn_status"`
	TurnDelivery    *string       `json:"turn_delivery"`
	TurnStartError  *string       `json:"turn_start_error"`
	TurnAwaitsStart *int64        `json:"turn_awaits_start"`
}

func optionalView(ctx context.Context, db *sql.DB, query string, scheduleID string) (any, error) {
	occ, err := ScanOccurrence(db.QueryRowContext(ctx, query, scheduleID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ViewOccurrence(ctx, db, occ)
}

func ViewOccurrence(ctx context.Context, db *sql.DB, occ Occurrence) (OccurrenceView, error) {
	v := OccurrenceView{Occurrence: occ}
	var turnStatus, turnDelivery, turnStartError sql.NullString
	var turnAwaits sql.NullInt64
	hasTurn := false
	if occ.TurnID != nil {
		err := db.QueryRowContext(ctx, "SELECT status, delivery, start_error, awaits_start FROM turns WHERE id = ?", *occ.TurnID).
			Scan(coredb.StrictDests(&turnStatus, &turnDelivery, &turnStartError, &turnAwaits)...)
		switch {
		case err == nil:
			hasTurn = true
		case !errors.Is(err, sql.ErrNoRows):
			return OccurrenceView{}, err
		}
	}
	if hasTurn {
		v.TurnStatus = NullStr(turnStatus)
		v.TurnDelivery = NullStr(turnDelivery)
		v.TurnStartError = NullStr(turnStartError)
		v.TurnAwaitsStart = NullInt(turnAwaits)
	}

	rows, err := db.QueryContext(ctx, `SELECT attempt_no, turn_id, reply_message_id, outcome, outcome_summary,
		finished_at, started_at, runner_json FROM schedule_attempts WHERE occurrence_id = ? ORDER BY attempt_no`, occ.ID)
	if err != nil {
		return OccurrenceView{}, err
	}
	defer rows.Close()
	v.Attempts = []attemptView{}
	var done *int64
	add := func(ms int64) {
		total := ms
		if done != nil {
			total += *done
		}
		done = &total
	}
	hasCurrent := false
	for rows.Next() {
		var a attemptView
		var turn, reply, started, runner sql.NullString
		var finished string
		if err := rows.Scan(coredb.StrictDests(&a.AttemptNo, &turn, &reply, &a.Outcome, &a.OutcomeSummary, &finished, &started, &runner)...); err != nil {
			return OccurrenceView{}, err
		}
		a.TurnID = NullStr(turn)
		a.ReplyMessageID = NullStr(reply)
		a.StartedAt = NullStr(started)
		a.FinishedAt = finished
		if a.StartedAt != nil {
			if ms, ok := SpanMS(*a.StartedAt, finished); ok {
				a.DurationMS = &ms
				add(ms)
			}
		}
		if a.AttemptNo == occ.AttemptNo {
			hasCurrent = true
		}
		a.Runner = RunnerValue(runner)
		v.Attempts = append(v.Attempts, a)
	}
	if err := rows.Err(); err != nil {
		return OccurrenceView{}, err
	}

	open := occ.Status == "pending" || occ.Status == "queued"
	var runningSince *string
	if occ.AttemptStartedAt != nil {
		if open {
			start := *occ.AttemptStartedAt
			runningSince = &start
		} else if !hasCurrent {
			if ms, ok := SpanMS(*occ.AttemptStartedAt, occ.UpdatedAt); ok {
				add(ms)
			}
		}
	}
	v.Runner = RunnerValue(occ.runnerJSON)
	v.StartedAt = occ.FirstStartedAt
	v.RunningSince = runningSince
	switch {
	case done != nil:
		v.DurationMS = done
	case runningSince != nil:
		zero := int64(0)
		v.DurationMS = &zero
	}
	return v, nil
}

func History(ctx context.Context, db *sql.DB, scheduleID string, limit, offset int64) ([]OccurrenceView, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+OccurrenceColumns+` FROM schedule_occurrences
		WHERE schedule_id = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, scheduleID, limit, offset)
	if err != nil {
		return nil, err
	}
	var occs []Occurrence
	for rows.Next() {
		o, err := ScanOccurrence(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		occs = append(occs, o)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := []OccurrenceView{}
	for _, o := range occs {
		v, err := ViewOccurrence(ctx, db, o)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func ResolveKey(ctx context.Context, db *sql.DB, key string) (string, error) {
	n, ok := parseCode(key)
	if !ok {
		return key, nil
	}
	var id string
	err := db.QueryRowContext(ctx, "SELECT id FROM schedules WHERE code_no = ?", n).Scan(coredb.StrictDests(&id)...)
	if errors.Is(err, sql.ErrNoRows) {
		return key, nil
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

func parseCode(key string) (int64, bool) {
	if len(key) < 2 || (key[0] != 'S' && key[0] != 's') {
		return 0, false
	}
	digits := key[1:]
	if len(digits) > 9 {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}
