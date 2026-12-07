package projects

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
)

const eligibleBotSQL = `SELECT b.kind, b.project_id FROM bots b JOIN projects p ON p.id = b.project_id
	WHERE b.id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL
	AND b.managed_by = 'user' AND b.parent_bot_id IS NULL
	AND NOT EXISTS (SELECT 1 FROM bot_shares s WHERE s.bot_id = b.id)
	AND NOT EXISTS (SELECT 1 FROM shared_bots s WHERE s.bot_id = b.id AND s.profile = 'restricted')`

type schedule struct {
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

type occurrence struct {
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

type occurrenceView struct {
	occurrence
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

const occurrenceCols = `id, schedule_id, source, scheduled_for, generation, bot_id, prompt, slot_label,
	client_request_id, status, waiting_reason, merged_count, conversation_id, turn_id, error, outcome,
	outcome_summary, reply_message_id, attempt_no, next_retry_at, first_started_at, attempt_started_at,
	runner_json, created_at, updated_at`

func scanOccurrence(s rowScanner) (occurrence, error) {
	var o occurrence
	var slot, crid, waiting, conv, turn, errText, outcome, summary, reply, nextRetry, firstStarted, attemptStarted sql.NullString
	err := s.Scan(&o.ID, &o.ScheduleID, &o.Source, &o.ScheduledFor, &o.Generation, &o.BotID, &o.Prompt, &slot,
		&crid, &o.Status, &waiting, &o.MergedCount, &conv, &turn, &errText, &outcome,
		&summary, &reply, &o.AttemptNo, &nextRetry, &firstStarted, &attemptStarted,
		&o.runnerJSON, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return occurrence{}, err
	}
	o.SlotLabel = nullStr(slot)
	o.ClientRequestID = nullStr(crid)
	o.WaitingReason = nullStr(waiting)
	o.ConversationID = nullStr(conv)
	o.TurnID = nullStr(turn)
	o.Error = nullStr(errText)
	o.Outcome = nullStr(outcome)
	o.OutcomeSummary = nullStr(summary)
	o.ReplyMessageID = nullStr(reply)
	o.NextRetryAt = nullStr(nextRetry)
	o.FirstStartedAt = nullStr(firstStarted)
	o.AttemptStartedAt = nullStr(attemptStarted)
	return o, nil
}

func (d Deps) occurrenceView(r *http.Request, occ occurrence) (occurrenceView, error) {
	ctx := r.Context()
	v := occurrenceView{occurrence: occ}
	var turnStatus, turnDelivery, turnStartError sql.NullString
	var turnAwaits sql.NullInt64
	hasTurn := false
	if occ.TurnID != nil {
		err := d.DB.QueryRowContext(ctx, "SELECT status, delivery, start_error, awaits_start FROM turns WHERE id = ?", *occ.TurnID).
			Scan(&turnStatus, &turnDelivery, &turnStartError, &turnAwaits)
		switch {
		case err == nil:
			hasTurn = true
		case err != sql.ErrNoRows:
			return occurrenceView{}, err
		}
	}
	if hasTurn {
		v.TurnStatus = nullStr(turnStatus)
		v.TurnDelivery = nullStr(turnDelivery)
		v.TurnStartError = nullStr(turnStartError)
		v.TurnAwaitsStart = nullInt(turnAwaits)
	}

	rows, err := d.DB.QueryContext(ctx, `SELECT attempt_no, turn_id, reply_message_id, outcome, outcome_summary,
		finished_at, started_at, runner_json FROM schedule_attempts WHERE occurrence_id = ? ORDER BY attempt_no`, occ.ID)
	if err != nil {
		return occurrenceView{}, err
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
		if err := rows.Scan(&a.AttemptNo, &turn, &reply, &a.Outcome, &a.OutcomeSummary, &finished, &started, &runner); err != nil {
			return occurrenceView{}, err
		}
		a.TurnID = nullStr(turn)
		a.ReplyMessageID = nullStr(reply)
		a.StartedAt = nullStr(started)
		a.FinishedAt = finished
		if a.StartedAt != nil {
			if ms, ok := spanMS(*a.StartedAt, finished); ok {
				a.DurationMS = &ms
				add(ms)
			}
		}
		if a.AttemptNo == occ.AttemptNo {
			hasCurrent = true
		}
		a.Runner = runnerValue(runner)
		v.Attempts = append(v.Attempts, a)
	}
	if err := rows.Err(); err != nil {
		return occurrenceView{}, err
	}

	open := occ.Status == "pending" || occ.Status == "queued"
	var runningSince *string
	if occ.AttemptStartedAt != nil {
		if open {
			start := *occ.AttemptStartedAt
			runningSince = &start
		} else if !hasCurrent {
			if ms, ok := spanMS(*occ.AttemptStartedAt, occ.UpdatedAt); ok {
				add(ms)
			}
		}
	}
	v.Runner = runnerValue(occ.runnerJSON)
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

func runnerValue(raw sql.NullString) any {
	if !raw.Valid {
		return nil
	}
	return jsonOrNull(raw.String)
}

const openOccurrenceSQL = `SELECT ` + occurrenceCols + ` FROM schedule_occurrences
	WHERE schedule_id = ? AND status IN ('pending','queued') LIMIT 1`

const lastOccurrenceSQL = `SELECT ` + occurrenceCols + ` FROM schedule_occurrences
	WHERE schedule_id = ? AND status NOT IN ('pending','queued') ORDER BY created_at DESC, id DESC LIMIT 1`

func (d Deps) optionalOccurrence(r *http.Request, query, scheduleID string) (any, error) {
	occ, err := scanOccurrence(d.DB.QueryRowContext(r.Context(), query, scheduleID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return d.occurrenceView(r, occ)
}

type scheduleRow struct {
	schedule
	specJSON string
	codeNo   int64
	enabled  int64
	clear    int64
	fromBase int64
}

func listScheduleRows(ctx context.Context, db *sql.DB, projectID string) ([]scheduleRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, project_id, bot_id, name, prompt, mode, tz, spec_json, next_due, enabled,
		generation, notify, clear_after, retry_count, retry_interval_mins, retry_deadline_mins, from_base, code_no, created_at, updated_at
		FROM schedules WHERE project_id = ? AND deleted_at IS NULL ORDER BY created_at, id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []scheduleRow{}
	for rows.Next() {
		var sr scheduleRow
		var nextDue sql.NullString
		if err := rows.Scan(&sr.ID, &sr.ProjectID, &sr.BotID, &sr.Name, &sr.Prompt, &sr.Mode, &sr.TZ, &sr.specJSON, &nextDue,
			&sr.enabled, &sr.Generation, &sr.Notify, &sr.clear, &sr.RetryCount, &sr.RetryIntervalMins, &sr.RetryDeadlineMins,
			&sr.fromBase, &sr.codeNo, &sr.CreatedAt, &sr.UpdatedAt); err != nil {
			return nil, err
		}
		sr.NextDue = nullStr(nextDue)
		out = append(out, sr)
	}
	return out, rows.Err()
}

func botAvailable(ctx context.Context, db *sql.DB, botID, projectID string) (bool, error) {
	var kind, owner string
	err := db.QueryRowContext(ctx, eligibleBotSQL, botID).Scan(&kind, &owner)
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
	err := db.QueryRowContext(ctx, "SELECT role FROM bots WHERE id = ?", botID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return role.Valid && role.String == "scheduler", nil
}

func schedulesForProject(d Deps, w http.ResponseWriter, r *http.Request) *apiError {
	ctx := r.Context()
	id := r.PathValue("id")
	rows, err := listScheduleRows(ctx, d.DB, id)
	if err != nil {
		return dbError(err)
	}
	out := []schedule{}
	for _, sr := range rows {
		s := sr.schedule
		s.Code = "S" + strconv.FormatInt(sr.codeNo, 10)
		s.Spec = jsonOrNull(sr.specJSON)
		s.Enabled = sr.enabled != 0
		s.ClearAfter = sr.clear != 0
		s.FromBase = sr.fromBase != 0
		if s.BotAvailable, err = botAvailable(ctx, d.DB, s.BotID, s.ProjectID); err != nil {
			return dbError(err)
		}
		if s.BotDedicated, err = botDedicated(ctx, d.DB, s.BotID); err != nil {
			return dbError(err)
		}
		if s.Open, err = d.optionalOccurrence(r, openOccurrenceSQL, s.ID); err != nil {
			return dbError(err)
		}
		if s.Last, err = d.optionalOccurrence(r, lastOccurrenceSQL, s.ID); err != nil {
			return dbError(err)
		}
		out = append(out, s)
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": out})
	return nil
}
