package schedules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	maxPromptBytes = 64 * 1024
	maxNameChars   = 80
	maxCRIDLen     = 128
	maxRebindIDs   = 100
	dryRunPrefix   = "試跑：照步驟做到最後一個會產生實際效果的動作之前停下，不要按下、不要送出，回報你看到的畫面與將會執行的動作。"
)

var cridRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

var errAbort = errors.New("schedules: write aborted")

func badRequest(msg string) *apierr.Error {
	return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "message": msg}}
}

func notFound(what string) *apierr.Error {
	return &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": what}}
}

func conflict(body map[string]any) *apierr.Error {
	return &apierr.Error{Status: http.StatusConflict, Body: body}
}

func baseNotPorted() *apierr.Error {
	return &apierr.Error{Status: http.StatusNotImplemented, Body: map[string]any{"error": "unsupported", "reason": "base_snapshot_not_ported"}}
}

func IsBaseNotPorted(e *apierr.Error) bool {
	return e != nil && e.Status == http.StatusNotImplemented && e.Body["reason"] == "base_snapshot_not_ported"
}

func CheckCRID(crid string) *apierr.Error {
	if !cridRE.MatchString(crid) {
		return badRequest("client_request_id 要是 1 到 128 個字元（英數字與 - _ . :）")
	}
	return nil
}

func checkText(name, prompt string) *apierr.Error {
	if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > maxNameChars {
		return badRequest(fmt.Sprintf("名稱不能空白，且不能超過 %d 字", maxNameChars))
	}
	if strings.TrimSpace(prompt) == "" {
		return badRequest("任務內容不能是空的")
	}
	if len(prompt) > maxPromptBytes {
		return badRequest(fmt.Sprintf("任務內容不能超過 %d 位元組", maxPromptBytes))
	}
	return nil
}

func checkNotify(notify string) *apierr.Error {
	switch notify {
	case "failure", "all", "none":
		return nil
	}
	return badRequest("notify 只能是 failure／all／none，收到 " + notify)
}

func checkRetry(count, interval, deadline int64) *apierr.Error {
	if count < 0 || count > 5 || interval < 1 || interval > 1440 || deadline < 1 || deadline > 10080 {
		return badRequest("失敗重試次數需為 0–5、間隔為 1–1440 分鐘、截止為 1–10080 分鐘")
	}
	return nil
}

func dbErr(err error) *apierr.Error {
	return apierr.FromWrite(err)
}

func stamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

type API struct {
	store  *db.CoreStore
	runner *Runner
	host   Host
	base   *BaseService
	Now    func() time.Time
}

func (a *API) clockNow() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

func (a *API) SetBase(b *BaseService) { a.base = b }

func (a *API) requireBase(ctx context.Context, q db.CoreConn, botID string) *apierr.Error {
	if a.base == nil {
		return baseNotPorted()
	}
	return RequireKindTx(ctx, q, botID)
}

func (a *API) ensureBase(botID, projectID string) {
	if a.base != nil {
		a.base.SpawnEnsure(botID, projectID)
	}
}

func NewAPI(store *db.CoreStore, runner *Runner, host Host) *API {
	return &API{store: store, runner: runner, host: host}
}

type SlotIn struct {
	_     struct{} `serde:"Slot"`
	Time  string   `json:"time"`
	Label string   `json:"label" serde:"default"`
	Until *string  `json:"until,omitempty" serde:"default"`
}

type SpecIn struct {
	Mode      string    `json:"mode"`
	At        *string   `json:"at"`
	EverySecs *int64    `json:"every_secs"`
	Time      *string   `json:"time"`
	Weekdays  *[]uint8  `json:"weekdays"`
	Slots     *[]SlotIn `json:"slots"`
	Holidays  *string   `json:"holidays,omitempty"`
}

type CreateInput struct {
	_                 struct{} `serde:"CreateIn"`
	ClientRequestID   string   `json:"client_request_id"`
	Name              string   `json:"name"`
	Prompt            string   `json:"prompt"`
	BotID             string   `json:"bot_id"`
	TZ                string   `json:"tz"`
	Spec              SpecIn   `json:"spec"`
	Notify            string   `json:"notify" serde:"default"`
	ClearAfter        bool     `json:"clear_after" serde:"default"`
	FromBase          bool     `json:"from_base" serde:"default"`
	RetryCount        int64    `json:"retry_count" serde:"default"`
	RetryIntervalMins int64    `json:"retry_interval_mins" serde:"default"`
	RetryDeadlineMins int64    `json:"retry_deadline_mins" serde:"default"`
}

func DefaultCreateInput() CreateInput {
	return CreateInput{Notify: "failure", RetryCount: 2, RetryIntervalMins: 1, RetryDeadlineMins: 10080}
}

func createFingerprint(in CreateInput) (string, error) {
	v := map[string]any{
		"name": strings.TrimSpace(in.Name), "prompt": in.Prompt, "bot_id": in.BotID, "tz": in.TZ,
		"spec": in.Spec, "notify": in.Notify,
	}
	if in.RetryCount != 2 || in.RetryIntervalMins != 1 || in.RetryDeadlineMins != 10080 {
		v["retry"] = []int64{in.RetryCount, in.RetryIntervalMins, in.RetryDeadlineMins}
	}
	if in.ClearAfter {
		v["clear_after"] = true
	}
	if in.FromBase {
		v["from_base"] = true
	}
	return serdejson.MarshalSortedString(v)
}

func (a *API) requireDedicated(ctx context.Context, q db.CoreConn, botID string) *apierr.Error {
	role, err := scalarString(ctx, q, "SELECT role FROM bots WHERE id = ?", botID)
	if err != nil {
		return dbErr(err)
	}
	if role == nil || *role != "scheduler" {
		return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": "bad_request", "reason": "schedule_bot_not_dedicated", "bot_id": botID}}
	}
	return nil
}

func scalarString(ctx context.Context, q db.CoreConn, query string, args ...any) (*string, error) {
	var v sql.NullString
	found, err := scanOne(ctx, q, query, args, &v)
	if err != nil || !found || !v.Valid {
		return nil, err
	}
	return &v.String, nil
}

func (a *API) requireEligible(ctx context.Context, q db.CoreConn, botID, projectID string) *apierr.Error {
	_, ok, err := EligibleBotTx(ctx, q, botID, &projectID)
	if err != nil {
		return dbErr(err)
	}
	if !ok {
		return badRequest("這顆 Bot 不能接收排程（需要是同專案的一般 Bot，不能是 child、分享或受限）")
	}
	return nil
}

func (a *API) Create(ctx context.Context, projectID string, in CreateInput) (*Schedule, *apierr.Error) {
	if e := CheckCRID(in.ClientRequestID); e != nil {
		return nil, e
	}
	if e := checkText(in.Name, in.Prompt); e != nil {
		return nil, e
	}
	if e := checkNotify(in.Notify); e != nil {
		return nil, e
	}
	if e := checkRetry(in.RetryCount, in.RetryIntervalMins, in.RetryDeadlineMins); e != nil {
		return nil, e
	}
	fp, err := createFingerprint(in)
	if err != nil {
		return nil, dbErr(err)
	}
	now := time.Now().UTC()
	var out *Schedule
	var apiErr *apierr.Error
	err = a.store.Write(ctx, func(q db.CoreConn) error {
		prev, err := FindByCreateKey(ctx, q, projectID, in.ClientRequestID)
		if err != nil {
			return err
		}
		if prev != nil {
			if prev.CreateFP == nil || *prev.CreateFP != fp {
				apiErr = conflict(map[string]any{"error": "client_request_id_reused", "message": "同一個 client_request_id 已用在不同內容的排程上"})
				return errAbort
			}
			if prev.DeletedAt != nil {
				apiErr = conflict(map[string]any{"error": "schedule_deleted", "message": "這個 client_request_id 對應的排程已刪除，不會重新建立；要建立請換新的 client_request_id"})
				return errAbort
			}
			out = prev
			return nil
		}
		spec, e := buildSpec(in.Spec, now)
		if e != nil {
			apiErr = e
			return errAbort
		}
		first, found, err := schedcore.ValidateAndFirst(spec, in.TZ, now)
		if err != nil {
			apiErr = timeErr(err)
			return errAbort
		}
		if apiErr = a.requireEligible(ctx, q, in.BotID, projectID); apiErr != nil {
			return errAbort
		}
		if apiErr = a.requireDedicated(ctx, q, in.BotID); apiErr != nil {
			return errAbort
		}
		if in.FromBase {
			if apiErr = a.requireBase(ctx, q, in.BotID); apiErr != nil {
				return errAbort
			}
		}
		s := &Schedule{
			ID: db.NewULID(), ProjectID: projectID, BotID: in.BotID, Name: strings.TrimSpace(in.Name), Prompt: in.Prompt,
			Mode: spec.Mode, TZ: in.TZ, Enabled: 1, Generation: 1, Notify: in.Notify,
			ClearAfter: boolInt(in.ClearAfter), FromBase: boolInt(in.FromBase),
			RetryCount: in.RetryCount, RetryIntervalMins: in.RetryIntervalMins, RetryDeadlineMins: in.RetryDeadlineMins,
			CreateCRID: &in.ClientRequestID, CreateFP: &fp, CreatedAt: stamp(now), UpdatedAt: stamp(now),
		}
		if found {
			n := stamp(first)
			s.NextDue = &n
		}
		sj, err := encodeSpec(spec)
		if err != nil {
			return err
		}
		s.SpecJSON = sj
		if err := InsertSchedule(ctx, q, s); err != nil {
			return err
		}
		out, err = GetSchedule(ctx, q, s.ID)
		return err
	})
	if apiErr != nil {
		return nil, apiErr
	}
	if err != nil {
		return nil, dbErr(err)
	}
	if out.FromBase == 1 {
		a.ensureBase(out.BotID, projectID)
	}
	a.announce(ctx, projectID, out.ID)
	return out, nil
}

func timeErr(err error) *apierr.Error {
	var re *schedcore.RangeError
	if errors.As(err, &re) {
		return &apierr.Error{Status: http.StatusBadRequest, Body: map[string]any{"error": re.Code, "message": re.Message}}
	}
	return badRequest(err.Error())
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (a *API) announce(ctx context.Context, projectID, id string) {
	a.host.Emit(ctx, "schedules_changed", map[string]any{"project_id": projectID, "id": id})
}

func (a *API) View(ctx context.Context, key string) (map[string]any, *apierr.Error) {
	var v map[string]any
	var s *Schedule
	err := a.store.Read(func(q db.CoreConn) error {
		id, err := ResolveKey(ctx, q, key)
		if err != nil {
			return err
		}
		s, err = GetSchedule(ctx, q, id)
		if err != nil || s == nil || s.DeletedAt != nil {
			s = nil
			return err
		}
		if v, err = a.withOpen(ctx, q, s); err != nil {
			return err
		}
		hist, err := History(ctx, q, s.ID, 10, 0)
		if err != nil {
			return err
		}
		recent := make([]any, 0, len(hist))
		for i := range hist {
			view, err := OccurrenceView(ctx, q, &hist[i])
			if err != nil {
				return err
			}
			recent = append(recent, view)
		}
		v["recent"] = recent
		return nil
	})
	if err != nil {
		return nil, dbErr(err)
	}
	if s == nil {
		return nil, notFound("schedule")
	}
	return v, nil
}

func ScheduleJSON(s *Schedule) map[string]any {
	var spec any
	if err := serdejson.UnmarshalString(s.SpecJSON, &spec); err != nil {
		spec = nil
	}
	return map[string]any{
		"id": s.ID, "code": s.Code(), "project_id": s.ProjectID, "bot_id": s.BotID, "name": s.Name, "prompt": s.Prompt,
		"mode": s.Mode, "tz": s.TZ, "spec": spec, "next_due": s.NextDue, "enabled": s.Enabled == 1,
		"generation": s.Generation, "notify": s.Notify, "retry_count": s.RetryCount,
		"retry_interval_mins": s.RetryIntervalMins, "retry_deadline_mins": s.RetryDeadlineMins,
		"clear_after": s.ClearAfter == 1, "from_base": s.FromBase == 1, "created_at": s.CreatedAt, "updated_at": s.UpdatedAt,
	}
}

func (a *API) withOpen(ctx context.Context, q db.CoreConn, s *Schedule) (map[string]any, error) {
	v := ScheduleJSON(s)
	_, ok, err := EligibleBotTx(ctx, q, s.BotID, &s.ProjectID)
	if err != nil {
		return nil, err
	}
	v["bot_available"] = ok
	role, err := scalarString(ctx, q, "SELECT role FROM bots WHERE id = ?", s.BotID)
	if err != nil {
		return nil, err
	}
	v["bot_dedicated"] = role != nil && *role == "scheduler"
	open, err := OpenOccurrence(ctx, q, s.ID)
	if err != nil {
		return nil, err
	}
	v["open"] = nil
	if open != nil {
		if v["open"], err = OccurrenceView(ctx, q, open); err != nil {
			return nil, err
		}
	}
	last, err := LastFinished(ctx, q, s.ID)
	if err != nil {
		return nil, err
	}
	v["last"] = nil
	if last != nil {
		if v["last"], err = OccurrenceView(ctx, q, last); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func (a *API) lockBot(ctx context.Context, botID string) (func(), *apierr.Error) {
	unlock, err := a.runner.lock(ctx, botID)
	if err != nil {
		return nil, dbErr(err)
	}
	return unlock, nil
}

func (a *API) Head(ctx context.Context, key string) (*Schedule, *apierr.Error) {
	return a.head(ctx, key)
}

func (a *API) head(ctx context.Context, key string) (*Schedule, *apierr.Error) {
	var s *Schedule
	err := a.store.Read(func(q db.CoreConn) error {
		id, err := ResolveKey(ctx, q, key)
		if err != nil {
			return err
		}
		s, err = GetSchedule(ctx, q, id)
		if s != nil && s.DeletedAt != nil {
			s = nil
		}
		return err
	})
	if err != nil {
		return nil, dbErr(err)
	}
	if s == nil {
		return nil, notFound("schedule")
	}
	return s, nil
}

type PatchInput struct {
	_                 struct{} `serde:"PatchIn"`
	Name              *string  `json:"name"`
	Prompt            *string  `json:"prompt"`
	BotID             *string  `json:"bot_id"`
	TZ                *string  `json:"tz"`
	Spec              *SpecIn  `json:"spec"`
	Notify            *string  `json:"notify"`
	ClearAfter        *bool    `json:"clear_after"`
	FromBase          *bool    `json:"from_base"`
	RetryCount        *int64   `json:"retry_count"`
	RetryIntervalMins *int64   `json:"retry_interval_mins"`
	RetryDeadlineMins *int64   `json:"retry_deadline_mins"`
	Enabled           *bool    `json:"enabled"`
	Restricted        bool     `json:"-"`
}

func slotLabelsOK(oldSpec, newSpec schedcore.Spec) bool {
	effective := func(s schedcore.Spec) []schedcore.Slot {
		if len(s.Slots) == 0 {
			if s.Time == "" {
				return nil
			}
			return []schedcore.Slot{{Time: s.Time}}
		}
		return s.Slots
	}
	atTime := map[string]string{}
	existing := map[string]bool{}
	for _, s := range effective(oldSpec) {
		atTime[s.Time] = s.Label
		existing[s.Label] = true
	}
	for _, s := range effective(newSpec) {
		if label, kept := atTime[s.Time]; kept {
			if s.Label != label {
				return false
			}
		} else if s.Label != "" && !existing[s.Label] {
			return false
		}
	}
	return true
}

func (a *API) Patch(ctx context.Context, key string, in PatchInput) (map[string]any, *apierr.Error) {
	head, e := a.head(ctx, key)
	if e != nil {
		return nil, e
	}
	unlock, e := a.lockBot(ctx, head.BotID)
	if e != nil {
		return nil, e
	}
	defer unlock()
	now := a.clockNow()
	nowS := db.Now()
	var revoked *Withdrawn
	var patched *Schedule
	var out map[string]any
	var apiErr *apierr.Error
	err := a.store.Write(ctx, func(q db.CoreConn) error {
		cur, err := GetSchedule(ctx, q, head.ID)
		if err != nil {
			return err
		}
		if cur == nil || cur.DeletedAt != nil {
			apiErr = notFound("schedule")
			return errAbort
		}
		if cur.BotID != head.BotID {
			apiErr = conflict(map[string]any{"error": "schedule_changed", "message": "排程剛剛換了 Bot，請重新整理再試"})
			return errAbort
		}
		open, err := OpenOccurrence(ctx, q, cur.ID)
		if err != nil {
			return err
		}
		name := cur.Name
		if in.Name != nil {
			name = strings.TrimSpace(*in.Name)
		}
		prompt, tz, notify := cur.Prompt, cur.TZ, cur.Notify
		if in.Prompt != nil {
			prompt = *in.Prompt
		}
		if in.TZ != nil {
			tz = *in.TZ
		}
		if in.Notify != nil {
			notify = *in.Notify
		}
		clearAfter := cur.ClearAfter == 1
		if in.ClearAfter != nil {
			clearAfter = *in.ClearAfter
		}
		fromBase := cur.FromBase == 1
		if in.FromBase != nil {
			fromBase = *in.FromBase
		}
		retryCount, retryInterval, retryDeadline := cur.RetryCount, cur.RetryIntervalMins, cur.RetryDeadlineMins
		if in.RetryCount != nil {
			retryCount = *in.RetryCount
		}
		if in.RetryIntervalMins != nil {
			retryInterval = *in.RetryIntervalMins
		}
		if in.RetryDeadlineMins != nil {
			retryDeadline = *in.RetryDeadlineMins
		}
		if apiErr = checkRetry(retryCount, retryInterval, retryDeadline); apiErr != nil {
			return errAbort
		}
		if apiErr = checkText(name, prompt); apiErr != nil {
			return errAbort
		}
		if apiErr = checkNotify(notify); apiErr != nil {
			return errAbort
		}
		botID := cur.BotID
		if in.BotID != nil {
			botID = *in.BotID
		}
		botChanged := botID != cur.BotID
		if botChanged {
			if open != nil && !(open.Status == "pending" && deref(open.WaitingReason) == "bot_unavailable") {
				apiErr = conflict(map[string]any{"error": "schedule_open", "message": "排程還有未結束的執行，換 Bot 前請先等它結束或停用"})
				return errAbort
			}
			if apiErr = a.requireEligible(ctx, q, botID, cur.ProjectID); apiErr != nil {
				return errAbort
			}
			if apiErr = a.requireDedicated(ctx, q, botID); apiErr != nil {
				return errAbort
			}
		}
		if fromBase && (botChanged || (in.FromBase != nil && *in.FromBase)) {
			if apiErr = a.requireBase(ctx, q, botID); apiErr != nil {
				return errAbort
			}
		}
		mode, specJSON := cur.Mode, cur.SpecJSON
		oldSpec := schedcore.Spec{}
		if err := serdejson.UnmarshalStringWithOptions(cur.SpecJSON, &oldSpec, specOpts); err != nil {
			return err
		}
		spec := oldSpec
		if in.Spec != nil {
			built, e := buildSpec(*in.Spec, now)
			if e != nil {
				apiErr = e
				return errAbort
			}
			if in.Restricted && !slotLabelsOK(oldSpec, built) {
				apiErr = &apierr.Error{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": "user_only"}}
				return errAbort
			}
			spec = built
			mode = spec.Mode
			sj, err := encodeSpec(spec)
			if err != nil {
				return err
			}
			specJSON = sj
		}
		if tz != cur.TZ {
			if terr := schedcore.CheckTZ(tz); terr != nil {
				apiErr = timeErr(terr)
				return errAbort
			}
		}
		enabled := cur.Enabled == 1
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		contentChanged := name != cur.Name || prompt != cur.Prompt || tz != cur.TZ || notify != cur.Notify ||
			specJSON != cur.SpecJSON || botChanged
		disabling := cur.Enabled == 1 && !enabled
		if (disabling || botChanged) && open != nil {
			if revoked, err = WithdrawOpenTx(ctx, q, cur.ID, "排程已停用或已修改", nowS); err != nil {
				return err
			}
		}
		nextDue := cur.NextDue
		dayDoneVal := cur.DayDone
		if disabling && (spec.Mode == "daily" || spec.Mode == "weekly") && (oldSpec.Mode == "daily" || oldSpec.Mode == "weekly") {
			ran, rerr := ranOccurrences(ctx, q, cur.ID)
			if rerr != nil {
				return rerr
			}
			var oldNextDue *time.Time
			if cur.NextDue != nil {
				if parsed, perr := time.Parse(time.RFC3339, *cur.NextDue); perr == nil {
					oldNextDue = &parsed
				}
			}
			if terr := schedcore.CheckTZ(tz); terr != nil {
				apiErr = timeErr(terr)
				return errAbort
			}
			doneOut, derr := schedcore.DoneAfterEdit(oldSpec, spec, cur.TZ, tz, now, oldNextDue, true, parseDayDone(cur.DayDone), ran)
			if derr != nil {
				return derr
			}
			dayDoneVal = nil
			if doneOut != nil {
				enc, merr := serdejson.MarshalSortedString(doneOut)
				if merr != nil {
					return merr
				}
				dayDoneVal = &enc
			}
		} else if disabling {
			dayDoneVal = nil
		} else if !enabled && (specJSON != cur.SpecJSON || tz != cur.TZ) && (spec.Mode == "daily" || spec.Mode == "weekly") && (oldSpec.Mode == "daily" || oldSpec.Mode == "weekly") {
			ran, rerr := ranOccurrences(ctx, q, cur.ID)
			if rerr != nil {
				return rerr
			}
			var oldNextDue *time.Time
			if cur.NextDue != nil {
				if parsed, perr := time.Parse(time.RFC3339, *cur.NextDue); perr == nil {
					oldNextDue = &parsed
				}
			}
			if terr := schedcore.CheckTZ(tz); terr != nil {
				apiErr = timeErr(terr)
				return errAbort
			}
			doneOut, derr := schedcore.DoneAfterEdit(oldSpec, spec, cur.TZ, tz, now, oldNextDue, false, parseDayDone(cur.DayDone), ran)
			if derr != nil {
				return derr
			}
			dayDoneVal = nil
			if doneOut != nil {
				enc, merr := serdejson.MarshalSortedString(doneOut)
				if merr != nil {
					return merr
				}
				dayDoneVal = &enc
			}
		} else if !enabled && (specJSON != cur.SpecJSON || tz != cur.TZ) {
			dayDoneVal = nil
		}
		if enabled {
			wasEnabled := cur.Enabled == 1
			specOrTZChanged := specJSON != cur.SpecJSON || tz != cur.TZ
			if specOrTZChanged || !wasEnabled {
				if _, _, verr := schedcore.ValidateAndFirst(spec, tz, now); verr != nil {
					apiErr = timeErr(verr)
					return errAbort
				}
				var first time.Time
				var found bool
				dayDoneVal = nil
				if (spec.Mode == "daily" || spec.Mode == "weekly") && (oldSpec.Mode == "daily" || oldSpec.Mode == "weekly") {
					ran, rerr := ranOccurrences(ctx, q, cur.ID)
					if rerr != nil {
						return rerr
					}
					var oldNextDue *time.Time
					if cur.NextDue != nil {
						if parsed, perr := time.Parse(time.RFC3339, *cur.NextDue); perr == nil {
							oldNextDue = &parsed
						}
					}
					var doneOut *schedcore.DayDone
					first, found, doneOut, err = schedcore.NextAfterEdit(oldSpec, spec, cur.TZ, tz, now, oldNextDue, wasEnabled, parseDayDone(cur.DayDone), ran, nil)
					if err != nil {
						return err
					}
					if doneOut != nil {
						enc, merr := serdejson.MarshalSortedString(doneOut)
						if merr != nil {
							return merr
						}
						dayDoneVal = &enc
					}
				} else {
					first, found, err = schedcore.ValidateAndFirst(spec, tz, now)
					if err != nil {
						apiErr = timeErr(err)
						return errAbort
					}
				}
				nextDue = nil
				if found {
					s := stamp(first)
					nextDue = &s
				}
			}
		}
		generation := cur.Generation
		if contentChanged {
			generation++
		}
		if _, err := q.ExecContext(ctx,
			`UPDATE schedules SET name = ?, prompt = ?, bot_id = ?, mode = ?, tz = ?, spec_json = ?, next_due = ?, enabled = ?, generation = ?, notify = ?, clear_after = ?, from_base = ?, retry_count = ?, retry_interval_mins = ?, retry_deadline_mins = ?, updated_at = ?, day_done = ? WHERE id = ?`,
			name, prompt, botID, mode, tz, specJSON, nextDue, boolInt(enabled), generation, notify, boolInt(clearAfter), boolInt(fromBase),
			retryCount, retryInterval, retryDeadline, nowS, dayDoneVal, cur.ID); err != nil {
			return err
		}
		if generation != cur.Generation {
			if _, err := q.ExecContext(ctx, "UPDATE schedule_occurrences SET generation = ? WHERE schedule_id = ? AND status IN ('pending','queued')", generation, cur.ID); err != nil {
				return err
			}
		}
		s, err := GetSchedule(ctx, q, cur.ID)
		if err != nil || s == nil {
			return err
		}
		patched = s
		out, err = a.withOpen(ctx, q, s)
		return err
	})
	if apiErr != nil {
		return nil, apiErr
	}
	if err != nil {
		return nil, dbErr(err)
	}
	unlock()
	if revoked != nil {
		a.host.AnnounceRevoked(ctx, revoked.TurnID, revoked.Revoked)
	}
	if patched != nil && patched.FromBase == 1 {
		a.ensureBase(patched.BotID, patched.ProjectID)
	}
	a.announce(ctx, head.ProjectID, head.ID)
	return out, nil
}

func parseDayDone(raw *string) *schedcore.DayDone {
	if raw == nil || *raw == "" {
		return nil
	}
	var d schedcore.DayDone
	if err := serdejson.UnmarshalStringWithOptions(*raw, &d, specOpts); err != nil {
		return nil
	}
	return &d
}

func ranOccurrences(ctx context.Context, q db.CoreConn, scheduleID string) ([]schedcore.RanOccurrence, error) {
	rows, err := q.QueryContext(ctx, "SELECT scheduled_for, slot_label, created_at FROM schedule_occurrences WHERE schedule_id = ? AND source = 'scheduled' AND status <> 'cancelled'", scheduleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []schedcore.RanOccurrence
	for rows.Next() {
		var when, created string
		var label *string
		if err := rows.Scan(db.StrictDests(&when, &label, &created)...); err != nil {
			return nil, err
		}
		parsed, perr := time.Parse(time.RFC3339, when)
		if perr != nil {
			continue
		}
		createdAt, _ := time.Parse(time.RFC3339, created)
		out = append(out, schedcore.RanOccurrence{When: parsed, Label: deref(label), CreatedAt: createdAt})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (a *API) Delete(ctx context.Context, key string) *apierr.Error {
	head, e := a.head(ctx, key)
	if e != nil {
		return e
	}
	unlock, e := a.lockBot(ctx, head.BotID)
	if e != nil {
		return e
	}
	defer unlock()
	nowS := db.Now()
	var revoked *Withdrawn
	var apiErr *apierr.Error
	err := a.store.Write(ctx, func(q db.CoreConn) error {
		cur, err := GetSchedule(ctx, q, head.ID)
		if err != nil {
			return err
		}
		if cur == nil || cur.DeletedAt != nil {
			apiErr = notFound("schedule")
			return errAbort
		}
		if cur.BotID != head.BotID {
			apiErr = conflict(map[string]any{"error": "schedule_changed", "message": "排程剛剛換了 Bot，請重新整理再試"})
			return errAbort
		}
		if revoked, err = WithdrawOpenTx(ctx, q, cur.ID, "排程已刪除", nowS); err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "UPDATE schedules SET deleted_at = ?, enabled = 0, next_due = NULL, updated_at = ? WHERE id = ? AND deleted_at IS NULL", nowS, nowS, cur.ID)
		return err
	})
	if apiErr != nil {
		return apiErr
	}
	if err != nil {
		return dbErr(err)
	}
	unlock()
	if revoked != nil {
		a.host.AnnounceRevoked(ctx, revoked.TurnID, revoked.Revoked)
	}
	a.announce(ctx, head.ProjectID, head.ID)
	return nil
}

type RunInput struct {
	ClientRequestID string `json:"client_request_id"`
	DryRun          bool   `json:"dry_run"`
}

func (a *API) RunNow(ctx context.Context, key string, in RunInput) (map[string]any, *apierr.Error) {
	if in.ClientRequestID != "" {
		if e := CheckCRID(in.ClientRequestID); e != nil {
			return nil, e
		}
	}
	var crid *string
	if in.ClientRequestID != "" {
		crid = &in.ClientRequestID
	}
	s, e := a.head(ctx, key)
	if e != nil {
		return nil, e
	}
	var occID string
	var apiErr *apierr.Error
	err := a.store.Write(ctx, func(q db.CoreConn) error {
		cur, err := GetSchedule(ctx, q, s.ID)
		if err != nil {
			return err
		}
		if cur == nil || cur.DeletedAt != nil {
			apiErr = notFound("schedule")
			return errAbort
		}
		if crid != nil {
			prev, err := FindRequest(ctx, q, cur.ID, *crid, in.DryRun)
			if err != nil {
				return err
			}
			if prev != nil {
				occID = *prev
				return nil
			}
		}
		if cur.Enabled != 1 {
			apiErr = conflict(map[string]any{"error": "schedule_disabled", "message": "排程已停用，先啟用再手動執行"})
			return errAbort
		}
		open, err := OpenOccurrence(ctx, q, cur.ID)
		if err != nil {
			return err
		}
		switch {
		case open != nil && !in.DryRun && open.Source != "dry_run":
			occID = open.ID
		case open != nil:
			apiErr = conflict(map[string]any{"error": "schedule_open", "message": "已有未結束的執行，試跑與正式執行不能合併；請先等它結束"})
			return errAbort
		default:
			occID, err = insertManual(ctx, q, cur, crid, in.DryRun)
			if err != nil {
				return err
			}
		}
		if crid != nil {
			return BindRequest(ctx, q, cur.ID, *crid, occID, db.Now(), in.DryRun)
		}
		return nil
	})
	if apiErr != nil {
		return nil, apiErr
	}
	if err != nil {
		return nil, dbErr(err)
	}
	if _, err := a.runner.Enqueue(ctx, occID); err != nil {
		return nil, dbErr(err)
	}
	var view map[string]any
	err = a.store.Read(func(q db.CoreConn) error {
		occ, err := GetOccurrence(ctx, q, occID)
		if err != nil || occ == nil {
			return err
		}
		view, err = OccurrenceView(ctx, q, occ)
		return err
	})
	if err != nil {
		return nil, dbErr(err)
	}
	a.announce(ctx, s.ProjectID, s.ID)
	return map[string]any{"occurrence": view}, nil
}

func insertManual(ctx context.Context, q db.CoreConn, s *Schedule, crid *string, dry bool) (string, error) {
	now := db.Now()
	kind := "manual"
	prompt := s.Prompt
	if dry {
		kind = "dry_run"
		prompt = dryRunPrefix + "\n\n" + s.Prompt
		crid = nil
	}
	var label *string
	var spec schedcore.Spec
	if err := serdejson.UnmarshalStringWithOptions(s.SpecJSON, &spec, specOpts); err == nil {
		at, _ := time.Parse(time.RFC3339Nano, now)
		if hit, ok, err := schedcore.NextSlotAfter(spec, s.TZ, at); err == nil && ok && hit.Label != "" {
			l := hit.Label
			label = &l
		}
	}
	occ := &Occurrence{
		ID: db.NewULID(), ScheduleID: s.ID, Source: kind, ScheduledFor: now, Generation: s.Generation,
		BotID: s.BotID, Prompt: prompt, SlotLabel: label, ClientRequestID: crid, Status: "pending",
		AttemptNo: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := InsertOccurrence(ctx, q, occ); err != nil {
		return "", err
	}
	return occ.ID, nil
}

func (a *API) Rebind(ctx context.Context, projectID string, ids []string, botID string) (map[string]any, *apierr.Error) {
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	if len(ids) == 0 || len(set) != len(ids) || len(set) > maxRebindIDs {
		return nil, badRequest("請選擇 1 到 100 個不重複的排程")
	}
	heads := make([]Schedule, 0, len(ids))
	bots := map[string]bool{botID: true}
	seen := map[string]bool{}
	for _, id := range ids {
		s, e := a.head(ctx, id)
		if e != nil {
			return nil, e
		}
		if s.ProjectID != projectID {
			return nil, notFound("schedule")
		}
		if seen[s.ID] {
			return nil, badRequest("請選擇 1 到 100 個不重複的排程")
		}
		seen[s.ID] = true
		bots[s.BotID] = true
		heads = append(heads, *s)
	}
	needsBase := false
	for _, h := range heads {
		if h.FromBase == 1 && h.BotID != botID {
			needsBase = true
		}
	}
	if needsBase && a.base == nil {
		return nil, baseNotPorted()
	}
	lockIDs := make([]string, 0, len(bots))
	for b := range bots {
		lockIDs = append(lockIDs, b)
	}
	sort.Strings(lockIDs)
	var unlocks []func()
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()
	for _, b := range lockIDs {
		unlock, e := a.lockBot(ctx, b)
		if e != nil {
			return nil, e
		}
		unlocks = append(unlocks, unlock)
	}
	nowS := db.Now()
	var revokes []*Withdrawn
	var apiErr *apierr.Error
	err := a.store.Write(ctx, func(q db.CoreConn) error {
		if apiErr = a.requireEligible(ctx, q, botID, projectID); apiErr != nil {
			return errAbort
		}
		if apiErr = a.requireDedicated(ctx, q, botID); apiErr != nil {
			return errAbort
		}
		for _, h := range heads {
			cur, err := GetSchedule(ctx, q, h.ID)
			if err != nil {
				return err
			}
			if cur == nil || cur.DeletedAt != nil || cur.ProjectID != projectID || cur.BotID != h.BotID ||
				cur.Generation != h.Generation || cur.UpdatedAt != h.UpdatedAt {
				apiErr = conflict(map[string]any{"error": "schedule_changed", "message": "排程已變更，請重新整理再試"})
				return errAbort
			}
			if cur.BotID == botID {
				continue
			}
			if cur.FromBase == 1 {
				if apiErr = a.requireBase(ctx, q, botID); apiErr != nil {
					return errAbort
				}
			}
			open, err := OpenOccurrence(ctx, q, cur.ID)
			if err != nil {
				return err
			}
			if open != nil {
				if open.Status != "pending" || deref(open.WaitingReason) != "bot_unavailable" {
					apiErr = conflict(map[string]any{"error": "schedule_open", "message": "排程還有未結束的執行，換 Bot 前請先等它結束或停用"})
					return errAbort
				}
				w, err := WithdrawOpenTx(ctx, q, cur.ID, "排程已改綁 Bot", nowS)
				if err != nil {
					return err
				}
				if w != nil {
					revokes = append(revokes, w)
				}
			}
			if _, err := q.ExecContext(ctx, "UPDATE schedules SET bot_id = ?, generation = generation + 1, updated_at = ? WHERE id = ?", botID, nowS, cur.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if apiErr != nil {
		return nil, apiErr
	}
	if err != nil {
		return nil, dbErr(err)
	}
	for _, w := range revokes {
		a.host.AnnounceRevoked(ctx, w.TurnID, w.Revoked)
	}
	if needsBase {
		a.ensureBase(botID, projectID)
	}
	for _, id := range ids {
		a.announce(ctx, projectID, id)
	}
	return map[string]any{"ok": true, "schedule_ids": ids}, nil
}

func buildSpec(in SpecIn, now time.Time) (schedcore.Spec, *apierr.Error) {
	holidays := ""
	if in.Holidays != nil {
		holidays = *in.Holidays
	}
	switch in.Mode {
	case "once":
		if in.At == nil {
			return schedcore.Spec{}, badRequest("單次需要 at（本地時間）")
		}
		return schedcore.Spec{Mode: "once", At: *in.At, Holidays: holidays}, nil
	case "interval":
		if in.EverySecs == nil {
			return schedcore.Spec{}, badRequest("固定間隔需要 every_secs")
		}
		anchor := now
		return schedcore.Spec{Mode: "interval", EverySecs: *in.EverySecs, Anchor: &anchor, Holidays: holidays}, nil
	case "daily", "weekly":
		slots, err := slotsOf(in)
		if err != nil {
			return schedcore.Spec{}, err
		}
		spec := schedcore.Spec{Mode: in.Mode, Time: slots[0].Time, Slots: slots, Holidays: holidays}
		if in.Mode == "weekly" {
			if in.Weekdays != nil {
				spec.Weekdays = *in.Weekdays
			}
		}
		return spec, nil
	}
	return schedcore.Spec{}, badRequest("mode 只能是 once／interval／daily／weekly，收到 " + in.Mode)
}

func slotsOf(in SpecIn) ([]schedcore.Slot, *apierr.Error) {
	if in.Slots != nil && len(*in.Slots) > 0 {
		out := make([]schedcore.Slot, 0, len(*in.Slots))
		for _, s := range *in.Slots {
			out = append(out, schedcore.Slot{Time: s.Time, Label: s.Label, Until: s.Until})
		}
		return out, nil
	}
	if in.Time == nil {
		return nil, badRequest("每日／每週需要 time 或 slots")
	}
	return []schedcore.Slot{{Time: *in.Time}}, nil
}
