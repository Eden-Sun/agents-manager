package quota

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	LocalHost                = "local"
	CodexPoll                = 300 * time.Second
	CodexPanePoll            = 60 * time.Second
	LowRemainingPct          = 30.0
	CriticalRemainingPct     = 5.0
	StaleAfter               = 30 * time.Minute
	FiveHourLen              = 5 * time.Hour
	SevenDayLen              = 7 * 24 * time.Hour
	SameWindowSlack          = 5 * time.Minute
	GrokPctClearsMax         = 256
	AgyGeminiBucket          = "gemini"
	AgyGeminiWeeklyBucket    = "gemini_weekly"
	AgyClaudeGPTBucket       = "claude_gpt"
	AgyClaudeGPTWeeklyBucket = "claude_gpt_weekly"
	ParkedSource             = "parked-assignment"
	HeldSource               = "queued-prompt-hold"
	ErrorReasonLoginExpired  = "login_expired"
)

var KINDS = config.ProbedCLIKinds

type Bucket int

const (
	FiveHour Bucket = iota
	SevenDay
	Fable
)

func (b Bucket) Len() time.Duration {
	if b == FiveHour {
		return FiveHourLen
	}
	return SevenDayLen
}

type Window struct {
	UsedPct    float64
	ResetsAt   *string
	ObservedAt *string
}

type windowJSON struct {
	UsedPct    float64 `json:"used_pct"`
	ResetsAt   *string `json:"resets_at"`
	ObservedAt *string `json:"observed_at"`
	Low        bool    `json:"low"`
	Critical   bool    `json:"critical"`
}

func (w Window) MarshalJSON() ([]byte, error) {
	return json.Marshal(w.view(w.Low(), w.Critical()))
}

func (w *Window) view(low, critical bool) windowJSON {
	return windowJSON{UsedPct: w.UsedPct, ResetsAt: w.ResetsAt, ObservedAt: w.ObservedAt, Low: low, Critical: critical}
}

type ResetCredits struct {
	Available int64         `json:"available"`
	Title     *string       `json:"title"`
	ExpiresAt *string       `json:"expires_at"`
	Credits   []ResetCredit `json:"credits"`
}

func (rc *ResetCredits) UnmarshalJSON(raw []byte) error {
	var in struct {
		Available int64          `json:"available"`
		Title     *string        `json:"title"`
		ExpiresAt *string        `json:"expires_at"`
		Credits   *[]ResetCredit `json:"credits"`
	}
	if err := serdejson.Unmarshal(raw, &in); err != nil {
		return err
	}
	credits := []ResetCredit{}
	if in.Credits != nil {
		credits = *in.Credits
	}
	*rc = ResetCredits{Available: in.Available, Title: in.Title, ExpiresAt: in.ExpiresAt, Credits: credits}
	return nil
}

type ResetCredit struct {
	ID        string  `json:"id"`
	Title     *string `json:"title"`
	Status    string  `json:"status"`
	GrantedAt *string `json:"granted_at"`
	ExpiresAt *string `json:"expires_at"`
}

type LimitHit struct {
	Message string  `json:"message"`
	Until   *string `json:"until"`
	At      string  `json:"at"`
	Bucket  *string `json:"bucket"`
}

type Quota struct {
	FiveHour          *Window
	SevenDay          *Window
	Fable             *Window
	ArgonWeekly       *Window
	ClaudeGPTFiveHour *Window
	ClaudeGPTWeekly   *Window
	ResetCredits      *ResetCredits
	LimitHit          *LimitHit
	Plan              *string
	PlanObservedAt    *string
	UpdatedAt         string
	Source            string
	Account           *string
	Host              string
	ErrorReason       *string
	fableText         bool
	fablePending      bool
}

type quotaJSON struct {
	FiveHour          *windowJSON   `json:"five_hour"`
	SevenDay          *windowJSON   `json:"seven_day"`
	Fable             *windowJSON   `json:"fable"`
	ArgonWeekly       *windowJSON   `json:"argon_weekly,omitempty"`
	ClaudeGPTFiveHour *windowJSON   `json:"claude_gpt_five_hour,omitempty"`
	ClaudeGPTWeekly   *windowJSON   `json:"claude_gpt_weekly,omitempty"`
	ResetCredits      *ResetCredits `json:"reset_credits"`
	LimitHit          *LimitHit     `json:"limit_hit"`
	Plan              *string       `json:"plan"`
	PlanObservedAt    *string       `json:"plan_observed_at,omitempty"`
	UpdatedAt         string        `json:"updated_at"`
	Source            string        `json:"source"`
	Account           *string       `json:"account"`
	Host              string        `json:"host"`
	ErrorReason       *string       `json:"error_reason,omitempty"`
}

func bucketJSON(w *Window, len time.Duration, now time.Time, plan *string) *windowJSON {
	if w == nil {
		return nil
	}
	v := w.view(w.LowPacedForPlan(len, now, plan), w.Critical())
	return &v
}

func (q Quota) MarshalJSON() ([]byte, error) {
	now := clock()
	return json.Marshal(quotaJSON{
		FiveHour:          bucketJSON(q.FiveHour, FiveHourLen, now, q.Plan),
		SevenDay:          bucketJSON(q.SevenDay, SevenDayLen, now, q.Plan),
		Fable:             bucketJSON(q.Fable, SevenDayLen, now, q.Plan),
		ArgonWeekly:       bucketJSON(q.ArgonWeekly, SevenDayLen, now, q.Plan),
		ClaudeGPTFiveHour: bucketJSON(q.ClaudeGPTFiveHour, FiveHourLen, now, q.Plan),
		ClaudeGPTWeekly:   bucketJSON(q.ClaudeGPTWeekly, SevenDayLen, now, q.Plan),
		ResetCredits:      q.ResetCredits,
		LimitHit:          q.LimitHit,
		Plan:              q.Plan,
		PlanObservedAt:    q.PlanObservedAt,
		UpdatedAt:         q.UpdatedAt,
		Source:            q.Source,
		Account:           q.Account,
		Host:              q.Host,
		ErrorReason:       q.ErrorReason,
	})
}

type windowIn struct {
	UsedPct    float64 `json:"used_pct"`
	ResetsAt   *string `json:"resets_at"`
	ObservedAt *string `json:"observed_at"`
}

type quotaIn struct {
	FiveHour          *windowIn     `json:"five_hour"`
	SevenDay          *windowIn     `json:"seven_day"`
	Fable             *windowIn     `json:"fable"`
	ArgonWeekly       *windowIn     `json:"argon_weekly"`
	ClaudeGPTFiveHour *windowIn     `json:"claude_gpt_five_hour"`
	ClaudeGPTWeekly   *windowIn     `json:"claude_gpt_weekly"`
	ResetCredits      *ResetCredits `json:"reset_credits"`
	LimitHit          *LimitHit     `json:"limit_hit"`
	Plan              *string       `json:"plan"`
	PlanObservedAt    *string       `json:"plan_observed_at"`
	UpdatedAt         *string       `json:"updated_at"`
	Source            *string       `json:"source"`
	Account           *string       `json:"account"`
	Host              *string       `json:"host"`
	ErrorReason       *string       `json:"error_reason"`
}

func (q *Quota) UnmarshalJSON(raw []byte) error {
	var in quotaIn
	if err := serdejson.Unmarshal(raw, &in); err != nil {
		return err
	}
	if in.UpdatedAt == nil || in.Source == nil || in.Host == nil {
		return errMissingField
	}
	*q = Quota{
		FiveHour:          in.FiveHour.window(),
		SevenDay:          in.SevenDay.window(),
		Fable:             in.Fable.window(),
		ArgonWeekly:       in.ArgonWeekly.window(),
		ClaudeGPTFiveHour: in.ClaudeGPTFiveHour.window(),
		ClaudeGPTWeekly:   in.ClaudeGPTWeekly.window(),
		ResetCredits:      in.ResetCredits,
		LimitHit:          in.LimitHit,
		Plan:              in.Plan,
		PlanObservedAt:    in.PlanObservedAt,
		UpdatedAt:         *in.UpdatedAt,
		Source:            *in.Source,
		Account:           in.Account,
		Host:              *in.Host,
		ErrorReason:       in.ErrorReason,
	}
	return nil
}

func (in *windowIn) window() *Window {
	if in == nil {
		return nil
	}
	return &Window{UsedPct: in.UsedPct, ResetsAt: in.ResetsAt, ObservedAt: in.ObservedAt}
}

type quotaError string

func (e quotaError) Error() string { return string(e) }

const errMissingField = quotaError("quota: required field missing")

func (w *Window) Clone() *Window {
	if w == nil {
		return nil
	}
	c := *w
	return &c
}

func (q Quota) Clone() Quota {
	q.FiveHour = q.FiveHour.Clone()
	q.SevenDay = q.SevenDay.Clone()
	q.Fable = q.Fable.Clone()
	q.ArgonWeekly = q.ArgonWeekly.Clone()
	q.ClaudeGPTFiveHour = q.ClaudeGPTFiveHour.Clone()
	q.ClaudeGPTWeekly = q.ClaudeGPTWeekly.Clone()
	if q.ResetCredits != nil {
		rc := *q.ResetCredits
		rc.Credits = slices.Clone(rc.Credits)
		q.ResetCredits = &rc
	}
	if q.LimitHit != nil {
		h := *q.LimitHit
		q.LimitHit = &h
	}
	if q.ErrorReason != nil {
		r := *q.ErrorReason
		q.ErrorReason = &r
	}
	q.PlanObservedAt = copyStr(q.PlanObservedAt)
	return q
}

func strp(s string) *string { return &s }
