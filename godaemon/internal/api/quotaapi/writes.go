package quotaapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/resetsnooze"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	probeKind    = "claude"
	creditKind   = "codex"
	maxKeyBytes  = 200
	resumePrefix = "reset-credit-"
)

func nonBlank(s *string) *string {
	if s == nil {
		return nil
	}
	if t := strings.TrimSpace(*s); t != "" {
		return &t
	}
	return nil
}

func probeQuota(rt *Runtime, r *http.Request) (response, error) {
	q, ok := plainQuery(r)
	if !ok {
		return response{}, errToRust
	}
	if kind, given := q["kind"]; given && kind != probeKind {
		return response{}, &ports.LcError{Kind: ports.LcBad, Message: "kind `" + kind + "` has no forced usage probe; only `claude`"}
	}
	host := q["host"]
	if host == "" {
		host = localHost
	}
	if !rt.Known(r.Context(), host) {
		return response{}, notFound("host")
	}
	account := q["account"]
	key, quota, err := rt.Probe(context.WithoutCancel(r.Context()), host, nonBlank(&account))
	switch {
	case errors.Is(err, rq.ErrClaudeUnknownAccount):
		return response{}, notFound("identity")
	case errors.Is(err, rq.ErrClaudeNotInstalled):
		return response{}, ports.NewLcConflict("claude_not_installed", map[string]any{"host": host})
	case err != nil:
		return response{}, upstream(err.Error())
	}
	value, err := qm.QuotaValue(quota, false)
	if err != nil {
		return response{}, upstream(err.Error())
	}
	return response{body: map[string]any{"key": key, "quota": value}}, nil
}

type useBody struct {
	Host     *string `json:"host" serde:"default"`
	Identity *string `json:"identity" serde:"default"`
	CreditID *string `json:"credit_id" serde:"default"`
}

type pendingReset struct {
	id    string
	hasID bool
	count int64
	at    time.Time
}

var resetState = struct {
	sync.Mutex
	keys    map[string]bool
	credits map[string]bool
	pending map[string]pendingReset
}{keys: map[string]bool{}, credits: map[string]bool{}, pending: map[string]pendingReset{}}

func resetBusy(host string) error {
	return ports.NewLcConflict("reset_credit_in_progress", map[string]any{"host": host})
}

func useResetCredit(rt *Runtime, r *http.Request) (response, error) {
	var in useBody
	if !decodeBody(r, &in) {
		return response{}, errToRust
	}
	host := localHost
	if in.Host != nil && *in.Host != "" {
		host = *in.Host
	}
	if !rt.Known(r.Context(), host) {
		return response{}, unknownHost(host)
	}
	return rt.Redeem.redeem(context.WithoutCancel(r.Context()), host, nonBlank(in.Identity), nonBlank(in.CreditID), rt.Now)
}

func (d *Redeem) redeem(ctx context.Context, host string, identity, creditID *string, now func() time.Time) (response, error) {
	base := d.Base(host, identity)
	key := qm.QuotaKey(host, base)
	resetState.Lock()
	if resetState.keys[key] {
		resetState.Unlock()
		return response{}, resetBusy(host)
	}
	resetState.keys[key] = true
	resetState.Unlock()
	var heldID string
	heldCredit := false
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			resetState.Lock()
			delete(resetState.keys, key)
			if heldCredit {
				delete(resetState.credits, heldID)
			}
			resetState.Unlock()
		})
	}
	defer release()
	stored, ok := d.Get(key)
	if !ok || stored.ResetCredits == nil || stored.ResetCredits.Available <= 0 {
		return response{}, ports.NewLcConflict("no_reset_credit", map[string]any{"host": host})
	}
	var wireID any
	resetState.Lock()
	pending, hasPending := resetState.pending[key]
	resetState.Unlock()
	if len(stored.ResetCredits.Credits) > 0 {
		if hasPending && pending.hasID && rq.PickCredit(stored.ResetCredits, &pending.id) == nil {
			resetState.Lock()
			delete(resetState.pending, key)
			resetState.Unlock()
			hasPending = false
		}
		wanted := creditID
		if wanted == nil && hasPending && pending.hasID {
			wanted = &pending.id
		}
		credit := rq.PickCredit(stored.ResetCredits, wanted)
		if credit == nil {
			return response{}, notFound("credit")
		}
		resetState.Lock()
		if resetState.credits[credit.ID] {
			resetState.Unlock()
			return response{}, resetBusy(host)
		}
		heldID = credit.ID
		heldCredit = true
		resetState.credits[heldID] = true
		resetState.Unlock()
		wireID = credit.ID
	} else if hasPending && !pending.hasID && pending.count == stored.ResetCredits.Available && now().Sub(pending.at) < 10*time.Minute {
		return response{}, resetBusy(host)
	}
	var home *string
	if identity != nil {
		var err error
		if home, err = d.Home(ctx, host, *identity); err != nil {
			return response{}, upstream(err.Error())
		}
	}
	once, err := rq.NewIdempotencyKey()
	if err != nil {
		return response{}, upstream(err.Error())
	}
	resetState.Lock()
	resetState.pending[key] = pendingReset{id: heldID, hasID: heldCredit, count: stored.ResetCredits.Available, at: now()}
	resetState.Unlock()
	raw, err := d.Consume(ctx, host, home, rq.CreditConsumeMethod, map[string]any{"idempotencyKey": once, "creditId": wireID})
	if err != nil {
		return response{}, upstream(err.Error())
	}
	answer, _ := raw.(map[string]any)
	outcome, err := rq.ParseOutcome(answer)
	if err != nil {
		return response{}, unexpectedOutcome(answer, raw)
	}
	if outcome == rq.OutcomeNothingToReset || outcome == rq.OutcomeNoCredit {
		resetState.Lock()
		delete(resetState.pending, key)
		resetState.Unlock()
	}
	if _, err := d.RefreshCodex(ctx, host); err != nil {
		slog.Warn("reset credit used; quota refresh failed", "host", host, "error", err)
	}
	release()
	resumed := []string{}
	if outcome == rq.OutcomeReset {
		resumed = d.resumeHeld(ctx, host, base)
	}
	return response{body: map[string]any{"outcome": outcome.String(), "key": key, "resumed": resumed}}, nil
}

func unexpectedOutcome(answer map[string]any, raw any) error {
	got := "None"
	if s, ok := answer["outcome"].(string); ok {
		got = "Some(" + strconv.Quote(s) + ")"
	}
	text, err := serdejson.MarshalSorted(raw)
	if err != nil {
		text = []byte("null")
	}
	return upstream("unexpected reset-credit outcome " + got + ": " + string(text))
}

func (d *Redeem) resumeHeld(ctx context.Context, host, base string) []string {
	resumed := []string{}
	for _, bot := range d.Held(ctx) {
		if at, err := d.BotHost(ctx, bot.ID); err != nil || at != host {
			continue
		}
		if d.Base(host, bot.Identity) != base {
			continue
		}
		once, err := rq.NewIdempotencyKey()
		if err == nil {
			err = d.Prompt(ctx, bot.ID, rq.ResumeText, resumePrefix+once)
		}
		if err != nil {
			slog.Warn("reset credit: resume prompt not queued", "bot", bot.ID, "error", err)
			continue
		}
		resumed = append(resumed, bot.ID)
	}
	return resumed
}

type snoozeBody struct {
	Key   string `json:"key"`
	Hours int64  `json:"hours"`
}

func putSnooze(rt *Runtime, r *http.Request) (response, error) {
	var in snoozeBody
	if !decodeBody(r, &in) {
		return response{}, errToRust
	}
	key := strings.TrimSpace(in.Key)
	if key == "" || len(key) > maxKeyBytes {
		return response{}, badValue(map[string]any{"error": "bad_key", "message": "key 必須是額度 key（例 m4p/codex:co0）"})
	}
	if !slices.Contains(resetsnooze.SnoozeHours[:], in.Hours) {
		return response{}, badValue(map[string]any{"error": "bad_hours", "allowed": resetsnooze.SnoozeHours})
	}
	now := rt.Now()
	until, err := rt.Snooze.Set(context.WithoutCancel(r.Context()), key, now.Add(time.Duration(in.Hours)*time.Hour), now)
	if err != nil {
		return response{}, upstream(rustio.Format(err))
	}
	return response{body: map[string]any{"key": key, "snoozed_until": until}}, nil
}

func deleteSnooze(rt *Runtime, r *http.Request) (response, error) {
	q, ok := plainQuery(r)
	if !ok {
		return response{}, errToRust
	}
	key := strings.TrimSpace(q["key"])
	if key == "" {
		return response{}, badValue(map[string]any{"error": "bad_key", "message": "缺 key"})
	}
	cleared, err := rt.Snooze.Clear(context.WithoutCancel(r.Context()), key, rt.Now())
	if err != nil {
		return response{}, upstream(rustio.Format(err))
	}
	return response{body: map[string]any{"key": key, "cleared": cleared}}, nil
}
