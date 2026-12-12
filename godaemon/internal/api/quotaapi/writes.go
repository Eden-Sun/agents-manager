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

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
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
	id       string
	hasID    bool
	count    int64
	at       time.Time
	snapshot time.Time
	once     string
}

var resetState = struct {
	sync.Mutex
	keys    map[string]bool
	credits map[string]bool
	pending map[string][]pendingReset
	once    map[string]string
}{keys: map[string]bool{}, credits: map[string]bool{}, pending: map[string][]pendingReset{}, once: map[string]string{}}

func resetBusy(host string) error {
	return ports.NewLcConflict("reset_credit_in_progress", map[string]any{"host": host})
}

func useResetCredit(rt *Runtime, r *http.Request) (response, error) {
	var in useBody
	if err := axumbody.Decode(r, &in); err != nil {
		return response{}, err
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
	var selected pendingReset
	currentTime := now()
	snapshotTime, _ := time.Parse(time.RFC3339Nano, stored.UpdatedAt)
	resetState.Lock()
	pending := resetState.pending[key]
	kept := pending[:0]
	var retryCount *pendingReset
	var retryID *pendingReset
	for _, item := range pending {
		older := !item.snapshot.IsZero() && !snapshotTime.After(item.snapshot)
		if !item.hasID {
			if !older && stored.ResetCredits.Available < item.count {
				continue
			}
			if currentTime.Sub(item.at) >= 10*time.Minute {
				copy := item
				retryCount = &copy
			}
		} else if len(stored.ResetCredits.Credits) == 0 {
			if currentTime.Sub(item.at) >= 10*time.Minute && retryID == nil {
				copy := item
				retryID = &copy
			}
		} else {
			found := false
			for _, credit := range stored.ResetCredits.Credits {
				if credit.ID == item.id {
					found = true
					break
				}
			}
			if !found && !older && (creditID == nil || *creditID == item.id) {
				continue
			}
		}
		kept = append(kept, item)
	}
	resetState.pending[key] = kept
	if len(stored.ResetCredits.Credits) == 0 {
		if creditID != nil {
			resetState.Unlock()
			return response{}, notFound("credit")
		}
		for _, item := range kept {
			if currentTime.Sub(item.at) < 10*time.Minute {
				resetState.Unlock()
				return response{}, resetBusy(host)
			}
		}
		if retryID != nil {
			if resetState.credits[retryID.id] {
				resetState.Unlock()
				return response{}, resetBusy(host)
			}
			heldID, heldCredit = retryID.id, true
			resetState.credits[heldID] = true
			wireID = heldID
			selected.once = retryID.once
		}
	} else if retryCount == nil || creditID != nil {
		if creditID == nil {
			for _, credit := range stored.ResetCredits.Credits {
				if resetState.credits[credit.ID] {
					resetState.Unlock()
					return response{}, resetBusy(host)
				}
			}
		}
		for _, item := range kept {
			if !item.hasID && currentTime.Sub(item.at) < 10*time.Minute {
				resetState.Unlock()
				return response{}, resetBusy(host)
			}
		}
		wanted := creditID
		if wanted == nil {
			for i := range kept {
				if kept[i].hasID {
					wanted = &kept[i].id
					break
				}
			}
		}
		if wanted == nil {
			for i := range stored.ResetCredits.Credits {
				credit := &stored.ResetCredits.Credits[i]
				if _, exists := resetState.once[credit.ID]; exists && (credit.Status == "available" || credit.Status == "redeeming") {
					wanted = &credit.ID
					break
				}
			}
		}
		credit := rq.PickCredit(stored.ResetCredits, wanted)
		if credit == nil {
			resetState.Unlock()
			if creditID == nil && wanted != nil {
				return response{}, resetBusy(host)
			}
			return response{}, notFound("credit")
		}
		if resetState.credits[credit.ID] {
			resetState.Unlock()
			return response{}, resetBusy(host)
		}
		heldID, heldCredit = credit.ID, true
		resetState.credits[heldID] = true
		wireID = credit.ID
		selected.once = resetState.once[heldID]
	}
	if retryCount != nil && creditID == nil && !heldCredit {
		selected.once = retryCount.once
	}
	resetState.Unlock()
	var home *string
	if identity != nil {
		var err error
		if home, err = d.Home(ctx, host, *identity); err != nil {
			return response{}, upstream(err.Error())
		}
	}
	if selected.once == "" {
		var err error
		selected.once, err = rq.NewIdempotencyKey()
		if err != nil {
			return response{}, upstream(err.Error())
		}
	}
	selected.id, selected.hasID, selected.count, selected.at = heldID, heldCredit, stored.ResetCredits.Available, now()
	selected.snapshot = snapshotTime
	resetState.Lock()
	if heldCredit {
		resetState.once[heldID] = selected.once
	}
	items := resetState.pending[key]
	replaced := false
	for i := range items {
		if items[i].hasID == selected.hasID && (!selected.hasID || items[i].id == selected.id) {
			if items[i].snapshot.After(selected.snapshot) {
				selected.snapshot = items[i].snapshot
			}
			if selected.hasID {
				selected.at = items[i].at
			} else {
				selected.count = items[i].count
			}
			items[i] = selected
			replaced = true
			break
		}
	}
	if !replaced {
		items = append(items, selected)
	}
	resetState.pending[key] = items
	resetState.Unlock()
	raw, err := d.Consume(ctx, host, home, rq.CreditConsumeMethod, map[string]any{"idempotencyKey": selected.once, "creditId": wireID})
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
		if selected.hasID {
			delete(resetState.once, selected.id)
		}
		items := resetState.pending[key]
		kept := items[:0]
		for _, item := range items {
			if item.hasID != selected.hasID || (item.hasID && item.id != selected.id) {
				kept = append(kept, item)
			}
		}
		resetState.pending[key] = kept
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
	if err := axumbody.Decode(r, &in); err != nil {
		return response{}, err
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
