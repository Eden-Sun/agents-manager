package ports

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

type BotID = string
type HostID = string
type RunID = string
type SessionID = string
type TurnID = string
type QuotaKey = string
type UnixMillis = int64
type EventSeq = uint64

type Mode string

const (
	ModeLive   Mode = "live"
	ModeReplay Mode = "replay"
)

type ModeMarker interface {
	PortMode() Mode
}

type PaneReadSource string

const (
	PaneReadVisible         PaneReadSource = "visible"
	PaneReadRecent          PaneReadSource = "recent"
	PaneReadRecentUnwrapped PaneReadSource = "recent_unwrapped"
)

func (s PaneReadSource) String() string {
	return string(s)
}

type HostFence struct {
	HostID     HostID
	Generation uint64
	Ticket     uint64
}

func (f HostFence) SameAuthority(other HostFence) bool {
	return f.HostID == other.HostID && f.Generation == other.Generation
}

type Window struct {
	UsedPct    float64 `json:"used_pct"`
	ResetsAt   *string `json:"resets_at"`
	ObservedAt *string `json:"observed_at"`
}

func (w *Window) Clone() *Window {
	if w == nil {
		return nil
	}
	cp := *w
	cp.ResetsAt = cloneStringPtr(w.ResetsAt)
	cp.ObservedAt = cloneStringPtr(w.ObservedAt)
	return &cp
}

type ResetCredit struct {
	ID        string  `json:"id"`
	Title     *string `json:"title"`
	Status    string  `json:"status"`
	GrantedAt *string `json:"granted_at"`
	ExpiresAt *string `json:"expires_at"`
}

type ResetCredits struct {
	Available int64         `json:"available"`
	Title     *string       `json:"title"`
	ExpiresAt *string       `json:"expires_at"`
	Credits   []ResetCredit `json:"credits"`
}

func (r *ResetCredits) Clone() *ResetCredits {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Title = cloneStringPtr(r.Title)
	cp.ExpiresAt = cloneStringPtr(r.ExpiresAt)
	if r.Credits != nil {
		cp.Credits = make([]ResetCredit, len(r.Credits))
		for i, c := range r.Credits {
			cp.Credits[i] = ResetCredit{
				ID:        c.ID,
				Title:     cloneStringPtr(c.Title),
				Status:    c.Status,
				GrantedAt: cloneStringPtr(c.GrantedAt),
				ExpiresAt: cloneStringPtr(c.ExpiresAt),
			}
		}
	}
	return &cp
}

type LimitHit struct {
	Message string  `json:"message"`
	Until   *string `json:"until"`
	At      string  `json:"at"`
	Bucket  *string `json:"bucket"`
}

func (h *LimitHit) Clone() *LimitHit {
	if h == nil {
		return nil
	}
	cp := *h
	cp.Until = cloneStringPtr(h.Until)
	cp.Bucket = cloneStringPtr(h.Bucket)
	return &cp
}

type QuotaSnapshot struct {
	FiveHour          *Window       `json:"five_hour"`
	SevenDay          *Window       `json:"seven_day"`
	Fable             *Window       `json:"fable"`
	ArgonWeekly       *Window       `json:"argon_weekly"`
	ClaudeGPTFiveHour *Window       `json:"claude_gpt_five_hour"`
	ClaudeGPTWeekly   *Window       `json:"claude_gpt_weekly"`
	ResetCredits      *ResetCredits `json:"reset_credits"`
	LimitHit          *LimitHit     `json:"limit_hit"`
	Plan              *string       `json:"plan"`
	UpdatedAt         string        `json:"updated_at"`
	Source            string        `json:"source"`
	Account           *string       `json:"account"`
	Host              string        `json:"host"`
}

func (q QuotaSnapshot) Clone() QuotaSnapshot {
	return QuotaSnapshot{
		FiveHour:          q.FiveHour.Clone(),
		SevenDay:          q.SevenDay.Clone(),
		Fable:             q.Fable.Clone(),
		ArgonWeekly:       q.ArgonWeekly.Clone(),
		ClaudeGPTFiveHour: q.ClaudeGPTFiveHour.Clone(),
		ClaudeGPTWeekly:   q.ClaudeGPTWeekly.Clone(),
		ResetCredits:      q.ResetCredits.Clone(),
		LimitHit:          q.LimitHit.Clone(),
		Plan:              cloneStringPtr(q.Plan),
		UpdatedAt:         q.UpdatedAt,
		Source:            q.Source,
		Account:           cloneStringPtr(q.Account),
		Host:              q.Host,
	}
}

func cloneStringPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

type PromptRequest struct {
	BotID           BotID
	Text            string
	ClientRequestID *string
	ExpectedRunID   *RunID
}

type NoticeRequest struct {
	BotID     BotID
	Text      string
	DedupeKey *string
}

type PromptOut struct {
	TurnID    TurnID  `json:"turn_id"`
	MessageID string  `json:"message_id"`
	Delivery  string  `json:"delivery"`
	SendNow   *string `json:"send_now,omitempty"`
}

type MessageRecord struct {
	ID             string  `json:"id"`
	ConversationID string  `json:"conversation_id"`
	TurnID         *string `json:"turn_id,omitempty"`
	Role           string  `json:"role"`
	Content        string  `json:"content"`
	Source         string  `json:"source"`
	Incomplete     bool    `json:"incomplete"`
	Snapshot       *string `json:"snapshot,omitempty"`
	CreatedAt      string  `json:"created_at"`
}

type Revoked struct {
	BotID   BotID
	Message MessageRecord
}

type StartOpts struct {
	ResumeNative         bool    `json:"resume_native"`
	ResumeRequired       bool    `json:"resume_required"`
	ForkSession          *string `json:"fork_session"`
	ForkSourceBot        *string `json:"fork_source_bot"`
	RequireIdle          bool    `json:"require_idle"`
	RefuseBackgroundJobs bool    `json:"refuse_background_jobs"`
	ResumeSession        *string `json:"resume_session"`
	ExpectedRestartRun   *string `json:"expected_restart_run,omitempty"`
	RequireEmptyComposer bool    `json:"require_empty_composer,omitempty"`

	Phone       *PhoneLaunch `json:"-"`
	PhoneReturn bool         `json:"-"`
}

type PhoneLaunch struct {
	Env       map[string]string
	StopJobs  uint32
	Launching func(run RunID) error
}

type JobsRule struct {
	Refuse   bool
	MustRead bool
	Allowed  uint32
}

func (o StartOpts) JobsRule() JobsRule {
	rule := JobsRule{Refuse: o.RefuseBackgroundJobs}
	if o.Phone != nil {
		rule.MustRead, rule.Allowed = true, o.Phone.StopJobs
	}
	return rule
}

func (r JobsRule) Busy(read bool, n uint32, known bool) string {
	switch {
	case !r.Refuse:
		return ""
	case r.MustRead && (!read || !known):
		return "background_jobs_unreadable"
	case known && n > r.Allowed:
		return "background_jobs"
	}
	return ""
}

type QueueClass string

const (
	QueueClassUser         QueueClass = "user"
	QueueClassRelay        QueueClass = "relay"
	QueueClassDaemonNotice QueueClass = "daemon"
)

func (q QueueClass) String() string {
	return string(q)
}

type WindowHeld struct {
	Resource  string `json:"resource"`
	Owner     string `json:"held_by"`
	Fence     int64  `json:"fence"`
	ExpiresAt string `json:"expires_at"`
}

const UnreadableRetrySecs int64 = 10

type WindowUnreadable struct {
	Resource string `json:"resource"`
	Error    string `json:"error"`
}

type TurnEventKind string

const (
	TurnEventCompleted       TurnEventKind = "completed"
	TurnEventDeliveryChanged TurnEventKind = "delivery_changed"
)

type TurnEvent struct {
	Kind   TurnEventKind
	BotID  BotID
	RunID  RunID
	TurnID *TurnID
	State  string
}

type EventEnvelope struct {
	Kind        string
	BotID       *BotID
	PayloadJSON string
}

type RemoteRollout struct {
	Text string
	Next uint64
}

type TranscriptChunk struct {
	Text string
	Next uint64
}

type ExecResult struct {
	Stdout          string
	Stderr          string
	ExitCode        int
	StdoutTruncated bool
	StderrTruncated bool
}

type BackgroundJobsDuration struct {
	OldestUnixSecs int64
	ElapsedSecs    int64
	HasRunning     bool
}

type SpoolFoldStuck struct {
	Rounds uint32
	Bytes  int64
}

type PortErrorKind string

const (
	PortNotFound     PortErrorKind = "not_found"
	PortConflict     PortErrorKind = "conflict"
	PortUnavailable  PortErrorKind = "unavailable"
	PortInvalidInput PortErrorKind = "invalid_input"
	PortFailed       PortErrorKind = "failed"
)

type PortError struct {
	Kind    PortErrorKind
	Message string
	Cause   error
}

func (e *PortError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return string(e.Kind)
}

func (e *PortError) Unwrap() error {
	return e.Cause
}

func (e *PortError) Is(target error) bool {
	var other *PortError
	if !errors.As(target, &other) {
		return false
	}
	return e.Kind == other.Kind && (other.Message == "" || e.Message == other.Message)
}

func NewPortError(kind PortErrorKind, message string) *PortError {
	return &PortError{Kind: kind, Message: message}
}

func NewPortErrorCause(kind PortErrorKind, message string, cause error) *PortError {
	return &PortError{Kind: kind, Message: message, Cause: cause}
}

type TurnErrorKind string

const (
	TurnBotNotFound    TurnErrorKind = "bot_not_found"
	TurnBusy           TurnErrorKind = "busy"
	TurnQuotaBlocked   TurnErrorKind = "quota_blocked"
	TurnInvalidRequest TurnErrorKind = "invalid_request"
	TurnUnavailable    TurnErrorKind = "unavailable"
	TurnFailed         TurnErrorKind = "failed"
)

type TurnError struct {
	Kind    TurnErrorKind
	BotID   BotID
	Message string
	Cause   error
}

func (e *TurnError) Error() string {
	switch e.Kind {
	case TurnBotNotFound:
		if e.Message != "" {
			return e.Message
		}
		return fmt.Sprintf("bot %s was not found", e.BotID)
	case TurnBusy:
		if e.Message != "" {
			return e.Message
		}
		return fmt.Sprintf("bot %s is busy", e.BotID)
	case TurnQuotaBlocked, TurnInvalidRequest, TurnUnavailable, TurnFailed:
		if e.Message != "" {
			return e.Message
		}
		if e.Cause != nil {
			return e.Cause.Error()
		}
		return string(e.Kind)
	default:
		return e.Message
	}
}

func (e *TurnError) Unwrap() error {
	return e.Cause
}

func (e *TurnError) Is(target error) bool {
	var other *TurnError
	if !errors.As(target, &other) {
		return false
	}
	return e.Kind == other.Kind && (other.BotID == "" || e.BotID == other.BotID) && (other.Message == "" || e.Message == other.Message)
}

func NewTurnError(kind TurnErrorKind, botID BotID, message string) *TurnError {
	return &TurnError{Kind: kind, BotID: botID, Message: message}
}

func NewTurnErrorCause(kind TurnErrorKind, botID BotID, message string, cause error) *TurnError {
	return &TurnError{Kind: kind, BotID: botID, Message: message, Cause: cause}
}

type LcErrorKind string

const (
	LcNotFound      LcErrorKind = "not_found"
	LcNotFoundValue LcErrorKind = "not_found_value"
	LcConflict      LcErrorKind = "conflict"
	LcBad           LcErrorKind = "bad"
	LcBadValue      LcErrorKind = "bad_value"
	LcUnprocessable LcErrorKind = "unprocessable"
	LcForbidden     LcErrorKind = "forbidden"
	LcUnavailable   LcErrorKind = "unavailable"
	LcUncommitted   LcErrorKind = "uncommitted"
	LcUpstream      LcErrorKind = "upstream"
)

type LcError struct {
	Kind    LcErrorKind
	Message string
	Body    map[string]any
	Cause   error
}

func (e *LcError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if len(e.Body) > 0 {
		if raw, err := json.Marshal(e.Body); err == nil {
			return string(raw)
		}
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return string(e.Kind)
}

func (e *LcError) Unwrap() error {
	return e.Cause
}

func (e *LcError) Is(target error) bool {
	var other *LcError
	if !errors.As(target, &other) {
		return false
	}
	return e.Kind == other.Kind && (other.Message == "" || e.Message == other.Message)
}

func (e *LcError) HTTPStatus() int {
	switch e.Kind {
	case LcNotFound, LcNotFoundValue:
		return http.StatusNotFound
	case LcConflict:
		return http.StatusConflict
	case LcBad, LcBadValue:
		return http.StatusBadRequest
	case LcUnprocessable:
		return http.StatusUnprocessableEntity
	case LcForbidden:
		return http.StatusForbidden
	case LcUnavailable, LcUncommitted:
		return http.StatusServiceUnavailable
	case LcUpstream:
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

func (e *LcError) IsRetryable() bool {
	switch e.Kind {
	case LcUpstream:
		return true
	case LcConflict, LcUnavailable, LcUncommitted, LcUnprocessable:
		v, ok := e.Body["retryable"].(bool)
		return ok && v
	case LcNotFound, LcNotFoundValue, LcBad, LcBadValue, LcForbidden:
		return false
	default:
		return false
	}
}

const ReasonStopUnconfirmed = "stop_unconfirmed"

func IsStopUnconfirmed(err error) bool {
	var lc *LcError
	return errors.As(err, &lc) && lc.Body["reason"] == ReasonStopUnconfirmed
}

func NewLcConflict(reason string, extra map[string]any) *LcError {
	body := map[string]any{
		"error":  "conflict",
		"reason": reason,
	}
	for k, v := range extra {
		body[k] = v
	}
	return &LcError{Kind: LcConflict, Body: body}
}

func NewLcUncommitted(what, runID, message, detail string) *LcError {
	return &LcError{
		Kind: LcUncommitted,
		Body: map[string]any{
			"error":     what,
			"run_id":    runID,
			"retryable": true,
			"message":   message,
			"detail":    detail,
		},
	}
}
