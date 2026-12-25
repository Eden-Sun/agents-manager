package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	RetentionSecs              int64 = 7 * 24 * 3600
	MaxCheckpointBytes               = 8 * 1024 * 1024
	MaxRejectedResponsesPerBot int64 = 200
	CheckpointVersion                = 2
	ProviderAnthropic                = "anthropic"
	ProviderOpenAI                   = "openai"
	maxUsageBytes                    = 16 * 1024
)

var ErrStaleRevision = errors.New("stale checkpoint revision")

type StaleFence struct {
	Msg string
}

func (e *StaleFence) Error() string { return e.Msg }

type ReserveRefused int

const (
	ReserveRefusedTurnBudget ReserveRefused = iota + 1
	ReserveRefusedHourlyLimit
)

func (r ReserveRefused) Error() string {
	if r == ReserveRefusedHourlyLimit {
		return "API bot request rate exhausted"
	}
	return "API bot turn budget exhausted"
}

type TotalCapRefused struct {
	CapMicrousd   int64
	SpentMicrousd int64
}

func (e *TotalCapRefused) Error() string { return "API bot total spend cap reached" }

func pendingSettledAfterFailedOwner(apiPending, toolPending, ownerFailed bool) bool {
	return !toolPending && (!apiPending || ownerFailed)
}

var checkpointFields = map[string]bool{
	"messages": true, "responses": true, "api_pending": true, "tool_pending": true,
	"completed_tool_ids": true, "system": true, "v": true, "provider": true,
}

type Checkpoint struct {
	raw string
	obj map[string]any
}

func (c Checkpoint) String() string { return "Checkpoint(<private>)" }

func (c Checkpoint) GoString() string { return "db.Checkpoint(<private>)" }

func NewCheckpoint(value any) (Checkpoint, error) {
	v, raw, err := normalizeJSON(value)
	if err != nil {
		return Checkpoint{}, err
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return Checkpoint{}, errors.New("checkpoint must be an object")
	}
	for k := range obj {
		if !checkpointFields[k] {
			return Checkpoint{}, errors.New("unsupported checkpoint field")
		}
	}
	if !checkpointTagged(obj) {
		return Checkpoint{}, errors.New("invalid checkpoint version tag")
	}
	if !checkpointShaped(obj) {
		return Checkpoint{}, errors.New("invalid checkpoint shape")
	}
	if len(raw) > MaxCheckpointBytes {
		return Checkpoint{}, errors.New("checkpoint size limit exceeded")
	}
	return Checkpoint{raw: raw, obj: obj}, nil
}

func checkpointFromStored(raw string) (Checkpoint, error) {
	v, err := decodeJSON(raw)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("invalid stored checkpoint: %w", err)
	}
	return NewCheckpoint(v)
}

func checkpointTagged(obj map[string]any) bool {
	v, hasV := obj["v"]
	p, hasP := obj["provider"]
	switch {
	case !hasV && !hasP:
		return true
	case hasV && hasP:
		name, isStr := p.(string)
		if !isStr || !isUint(v, CheckpointVersion) {
			return false
		}
		if len(name) < 1 || len(name) > 32 {
			return false
		}
		for i := 0; i < len(name); i++ {
			b := name[i]
			if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' || b == '-') {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func checkpointShaped(obj map[string]any) bool {
	_, msgs := obj["messages"].([]any)
	_, resp := obj["responses"].([]any)
	_, apiPending := obj["api_pending"].(bool)
	_, toolIDs := obj["completed_tool_ids"].([]any)
	toolPending := obj["tool_pending"]
	if !(msgs && resp && apiPending && toolIDs) {
		return false
	}
	if toolPending != nil {
		if _, ok := toolPending.(string); !ok {
			return false
		}
	}
	if sys, ok := obj["system"]; ok && sys != nil {
		if _, isStr := sys.(string); !isStr {
			return false
		}
	}
	return true
}

func isUint(v any, want uint64) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	got, err := strconv.ParseUint(n.String(), 10, 64)
	return err == nil && got == want
}

func (c Checkpoint) Value() map[string]any {
	v, err := decodeJSON(c.raw)
	if err != nil {
		panic("validated checkpoint")
	}
	return v.(map[string]any)
}

func (c Checkpoint) apiPending() bool {
	b, _ := c.obj["api_pending"].(bool)
	return b
}

func (c Checkpoint) toolPendingSet() bool {
	return c.obj["tool_pending"] != nil
}

func (c Checkpoint) pending() bool {
	return c.apiPending() || c.toolPendingSet()
}

func (c Checkpoint) settledAfterFailedOwner(ownerFailed bool) bool {
	return pendingSettledAfterFailedOwner(c.apiPending(), c.toolPendingSet(), ownerFailed)
}

type Fence struct {
	Session    string
	Bot        string
	Run        string
	Turn       string
	Generation int64
	Revision   int64
}

type apiSessionRow struct {
	OwnerRunID     *string
	OwnerTurnID    *string
	Generation     int64
	Revision       int64
	CheckpointJSON string
}

func checkAPIBotOwner(ctx context.Context, q CoreConn, f Fence) error {
	valid, err := scanExists(ctx, q,
		"SELECT EXISTS(SELECT 1 FROM bots b JOIN runs r ON r.bot_id=b.id JOIN turns t ON t.run_id=r.id JOIN conversations c ON c.id=t.conversation_id WHERE b.id=? AND b.kind IN "+kinds.APISQLList+" AND b.deleted_at IS NULL AND r.id=? AND r.state='running' AND t.id=? AND t.status='in_flight' AND c.bot_id=b.id)",
		f.Bot, f.Run, f.Turn)
	if err != nil {
		return err
	}
	if !(valid && f.Generation > 0 && f.Revision >= 0) {
		return &StaleFence{"stale API bot owner"}
	}
	return nil
}

func currentAPISession(ctx context.Context, q CoreConn, f Fence, at string) (apiSessionRow, error) {
	if err := checkAPIBotOwner(ctx, q, f); err != nil {
		return apiSessionRow{}, err
	}
	var row apiSessionRow
	ok, err := scanOne(ctx, q,
		"SELECT owner_run_id,owner_turn_id,generation,revision,checkpoint_json FROM api_bot_sessions WHERE id=? AND bot_id=? AND retired_at IS NULL AND expires_at>?",
		[]any{f.Session, f.Bot, at},
		StrictDests(&row.OwnerRunID, &row.OwnerTurnID, &row.Generation, &row.Revision, &row.CheckpointJSON)...)
	if err != nil {
		return apiSessionRow{}, err
	}
	if !ok {
		return apiSessionRow{}, &StaleFence{"API bot session unavailable"}
	}
	if !(ptrIs(row.OwnerRunID, f.Run) && ptrIs(row.OwnerTurnID, f.Turn) && row.Generation == f.Generation) {
		return apiSessionRow{}, &StaleFence{"stale API bot session fence"}
	}
	return row, nil
}

func casAPISession(ctx context.Context, q CoreConn, f Fence, cp Checkpoint, at string) (int64, error) {
	if f.Revision == math.MaxInt64 {
		return 0, errors.New("checkpoint revision overflow")
	}
	next := f.Revision + 1
	changed, err := execN(ctx, q,
		"UPDATE api_bot_sessions SET checkpoint_json=?,revision=?,updated_at=?,expires_at=? WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND revision=? AND retired_at IS NULL AND expires_at>?",
		cp.raw, next, at, IsoIn(RetentionSecs), f.Session, f.Bot, f.Run, f.Turn, f.Generation, f.Revision, at)
	if err != nil {
		return 0, err
	}
	if changed != 1 {
		return 0, ErrStaleRevision
	}
	return next, nil
}

func APIBotCreate(ctx context.Context, s *CoreStore, f Fence, cp Checkpoint) error {
	if f.Revision != 0 || cp.pending() {
		return errors.New("initial checkpoint must be settled at revision zero")
	}
	return s.Write(ctx, func(q CoreConn) error {
		if err := checkAPIBotOwner(ctx, q, f); err != nil {
			return err
		}
		at := Now()
		_, err := execN(ctx, q,
			"INSERT INTO api_bot_sessions(id,bot_id,owner_run_id,owner_turn_id,generation,checkpoint_json,created_at,updated_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?)",
			f.Session, f.Bot, f.Run, f.Turn, f.Generation, cp.raw, at, at, IsoIn(RetentionSecs))
		return err
	})
}

func APIBotLoad(ctx context.Context, s *CoreStore, f Fence) (Checkpoint, error) {
	var out Checkpoint
	err := s.Write(ctx, func(q CoreConn) error {
		row, err := currentAPISession(ctx, q, f, Now())
		if err != nil {
			return err
		}
		if row.Revision != f.Revision {
			return ErrStaleRevision
		}
		out, err = checkpointFromStored(row.CheckpointJSON)
		return err
	})
	return out, err
}

func APIBotSave(ctx context.Context, s *CoreStore, f Fence, cp Checkpoint) (int64, error) {
	var rev int64
	err := s.Write(ctx, func(q CoreConn) error {
		at := Now()
		row, err := currentAPISession(ctx, q, f, at)
		if err != nil {
			return err
		}
		before, err := checkpointFromStored(row.CheckpointJSON)
		if err != nil {
			return err
		}
		if before.apiPending() != cp.apiPending() {
			return errors.New("HTTP marker changes require attempt accounting")
		}
		rev, err = casAPISession(ctx, q, f, cp, at)
		return err
	})
	return rev, err
}

type Attempt struct {
	ID               string
	Ordinal          int64
	RequestHash      string
	Speed            string
	ReservedMicrousd int64
	PricingVersion   string
}

type apiAttemptRow struct {
	SessionID         *string
	RunID             *string
	TurnID            *string
	Generation        int64
	Ordinal           int64
	RequestHash       string
	RequestedSpeed    string
	ReservedMicrousd  int64
	PricingVersion    string
	State             string
	ActualSpeed       *string
	UsageJSON         *string
	EstimatedMicrousd *int64
}

func apiAttempt(ctx context.Context, q CoreConn, id string) (apiAttemptRow, bool, error) {
	var r apiAttemptRow
	ok, err := scanOne(ctx, q,
		"SELECT session_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,reserved_microusd,pricing_version,state,actual_speed,usage_json,estimated_microusd FROM api_bot_attempts WHERE id=?",
		[]any{id},
		StrictDests(&r.SessionID, &r.RunID, &r.TurnID, &r.Generation, &r.Ordinal, &r.RequestHash, &r.RequestedSpeed,
			&r.ReservedMicrousd, &r.PricingVersion, &r.State, &r.ActualSpeed, &r.UsageJSON, &r.EstimatedMicrousd)...)
	return r, ok, err
}

func sameAPIAttempt(r apiAttemptRow, f Fence, a Attempt) bool {
	return ptrIs(r.SessionID, f.Session) && ptrIs(r.RunID, f.Run) && ptrIs(r.TurnID, f.Turn) &&
		r.Generation == f.Generation && r.Ordinal == a.Ordinal && r.RequestHash == a.RequestHash &&
		r.RequestedSpeed == a.Speed && r.ReservedMicrousd == a.ReservedMicrousd && r.PricingVersion == a.PricingVersion
}

type Reservation struct {
	Fresh    bool
	Revision int64
	State    string
}

type TotalCap struct {
	Since       string
	CapMicrousd int64
}

type ProviderScope struct {
	Provider    string
	ServiceTier *string
	TotalCap    *TotalCap
}

var AnthropicScope = ProviderScope{Provider: ProviderAnthropic}

func ProviderSpentMicrousd(ctx context.Context, q CoreConn, provider, since string) (int64, error) {
	return scanInt(ctx, q,
		`SELECT COALESCE(SUM(CASE WHEN state='recorded' THEN COALESCE(estimated_microusd, 0)
	                                  WHEN state='reserved' THEN reserved_microusd
	                                  WHEN state='unknown' THEN COALESCE(estimated_microusd, reserved_microusd)
	                                  ELSE 0 END), 0)
	           FROM api_bot_attempts
	          WHERE provider = ? AND created_at >= ? AND state IN ('recorded','reserved','unknown')`,
		provider, since)
}

func fitsWithin(base, add, limit int64) bool {
	if add > 0 && base > math.MaxInt64-add {
		return false
	}
	return base+add <= limit
}

func APIBotReserve(ctx context.Context, s *CoreStore, f Fence, a Attempt, cp Checkpoint, maxTurn, maxPerHour int64) (Reservation, error) {
	return APIBotReserveScoped(ctx, s, f, a, cp, maxTurn, maxPerHour, AnthropicScope)
}

func APIBotReserveScoped(ctx context.Context, s *CoreStore, f Fence, a Attempt, cp Checkpoint, maxTurn, maxPerHour int64, scope ProviderScope) (Reservation, error) {
	if scope.Provider != ProviderAnthropic && scope.Provider != ProviderOpenAI {
		return Reservation{}, errors.New("unknown provider")
	}
	if !(a.ID != "" && a.Ordinal >= 0 && len(a.RequestHash) == 64 && isHex(a.RequestHash) &&
		(a.Speed == "fast" || a.Speed == "standard") && a.ReservedMicrousd > 0 && a.PricingVersion != "" &&
		maxTurn > 0 && maxPerHour >= 0) {
		return Reservation{}, errors.New("invalid attempt limits")
	}
	if !(cp.apiPending() && !cp.toolPendingSet()) {
		return Reservation{}, errors.New("reservation requires HTTP-only pending checkpoint")
	}
	var out Reservation
	err := s.Write(ctx, func(q CoreConn) error {
		at := Now()
		row, err := currentAPISession(ctx, q, f, at)
		if err != nil {
			return err
		}
		existing, found, err := apiAttempt(ctx, q, a.ID)
		if err != nil {
			return err
		}
		if found {
			if !sameAPIAttempt(existing, f, a) {
				return errors.New("attempt id conflict")
			}
			out = Reservation{Revision: row.Revision, State: existing.State}
			return nil
		}
		before, err := checkpointFromStored(row.CheckpointJSON)
		if err != nil {
			return err
		}
		if before.pending() {
			return errors.New("unresolved checkpoint cannot send again")
		}
		spent, err := scanInt(ctx, q,
			"SELECT COALESCE(SUM(COALESCE(estimated_microusd,reserved_microusd)),0) FROM api_bot_attempts WHERE turn_id=?", f.Turn)
		if err != nil {
			return err
		}
		if !fitsWithin(spent, a.ReservedMicrousd, maxTurn) {
			return ReserveRefusedTurnBudget
		}
		count, err := scanInt(ctx, q,
			"SELECT COUNT(*) FROM api_bot_attempts WHERE created_at>=? AND provider=?", IsoIn(-3600), scope.Provider)
		if err != nil {
			return err
		}
		if maxPerHour > 0 && count >= maxPerHour {
			return ReserveRefusedHourlyLimit
		}
		if scope.TotalCap != nil {
			used, err := ProviderSpentMicrousd(ctx, q, scope.Provider, scope.TotalCap.Since)
			if err != nil {
				return err
			}
			if !fitsWithin(used, a.ReservedMicrousd, scope.TotalCap.CapMicrousd) {
				return &TotalCapRefused{CapMicrousd: scope.TotalCap.CapMicrousd, SpentMicrousd: used}
			}
		}
		rev, err := casAPISession(ctx, q, f, cp, at)
		if err != nil {
			return err
		}
		_, err = execN(ctx, q,
			"INSERT INTO api_bot_attempts(id,session_id,bot_id,run_id,turn_id,generation,ordinal,request_hash,requested_speed,state,reserved_microusd,pricing_version,created_at,provider,service_tier) VALUES(?,?,?,?,?,?,?,?,?,'reserved',?,?,?,?,?)",
			a.ID, f.Session, f.Bot, f.Run, f.Turn, f.Generation, a.Ordinal, a.RequestHash, a.Speed,
			a.ReservedMicrousd, a.PricingVersion, at, scope.Provider, scope.ServiceTier)
		if err != nil {
			return err
		}
		out = Reservation{Fresh: true, Revision: rev}
		return nil
	})
	return out, err
}

func looksLikeAPIKey(text string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], "sk-")
		if j < 0 {
			return false
		}
		at := i + j
		boundary := true
		if at > 0 {
			r, _ := utf8.DecodeLastRuneInString(text[:at])
			boundary = !isASCIIAlnum(r)
		}
		n := 0
		for _, r := range text[at+3:] {
			if !(isASCIIAlnum(r) || r == '-' || r == '_') {
				break
			}
			n++
		}
		if boundary && n >= 8 {
			return true
		}
		i = at + 3
	}
}

func isASCIIAlnum(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			return false
		}
	}
	return true
}

var bannedUsageKeys = map[string]bool{
	"key": true, "api_key": true, "key_file": true, "authorization": true, "x-api-key": true,
	"access_token": true, "token": true, "content": true, "messages": true, "prompt": true,
}

func usageSafe(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if bannedUsageKeys[asciiLowerString(k)] || !usageSafe(val) {
				return false
			}
		}
		return true
	case []any:
		for _, val := range x {
			if !usageSafe(val) {
				return false
			}
		}
		return true
	case string:
		return !looksLikeAPIKey(x)
	default:
		return true
	}
}

func asciiLowerString(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func usageJSON(usage any) (*string, error) {
	if usage == nil {
		return nil, nil
	}
	v, raw, err := normalizeJSON(usage)
	if err != nil {
		return nil, err
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("invalid usage")
	}
	if !usageSafe(v) {
		return nil, errors.New("usage contains non-accounting data")
	}
	for _, key := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		n, present := obj[key]
		if !present {
			continue
		}
		num, isNum := n.(json.Number)
		if !isNum {
			return nil, errors.New("invalid usage token count")
		}
		if _, err := strconv.ParseUint(num.String(), 10, 64); err != nil {
			return nil, errors.New("invalid usage token count")
		}
	}
	if len(raw) > maxUsageBytes {
		return nil, errors.New("usage size limit exceeded")
	}
	return &raw, nil
}

type Receipt struct {
	State             string
	ActualSpeed       *string
	Usage             any
	EstimatedMicrousd *int64
}

func APIBotRecord(ctx context.Context, s *CoreStore, f Fence, id string, r Receipt, cp Checkpoint) (int64, error) {
	if !(r.State == "recorded" || r.State == "failed" || r.State == "unknown") ||
		(r.ActualSpeed != nil && *r.ActualSpeed != "fast" && *r.ActualSpeed != "standard") ||
		(r.EstimatedMicrousd != nil && *r.EstimatedMicrousd < 0) {
		return 0, errors.New("invalid receipt")
	}
	if cp.apiPending() != (r.State == "unknown") {
		return 0, errors.New("unknown HTTP remains pending; known response must settle marker")
	}
	if r.State == "unknown" && r.EstimatedMicrousd != nil {
		return 0, errors.New("unknown usage cannot be zero cost")
	}
	if r.Usage != nil {
		uv, _, err := normalizeJSON(r.Usage)
		if err != nil {
			return 0, err
		}
		if obj, ok := uv.(map[string]any); ok {
			if speed, ok := obj["speed"].(string); ok && (r.ActualSpeed == nil || *r.ActualSpeed != speed) {
				return 0, errors.New("usage speed and receipt disagree")
			}
		}
	}
	usage, err := usageJSON(r.Usage)
	if err != nil {
		return 0, err
	}
	var out int64
	err = s.Write(ctx, func(q CoreConn) error {
		at := Now()
		row, err := currentAPISession(ctx, q, f, at)
		if err != nil {
			return err
		}
		existing, found, err := apiAttempt(ctx, q, id)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("attempt missing")
		}
		if !(ptrIs(existing.SessionID, f.Session) && ptrIs(existing.RunID, f.Run) && ptrIs(existing.TurnID, f.Turn) && existing.Generation == f.Generation) {
			return errors.New("attempt owner conflict")
		}
		if existing.State != "reserved" {
			if !(existing.State == r.State && ptrEq(existing.ActualSpeed, r.ActualSpeed) &&
				ptrEq(existing.UsageJSON, usage) && int64PtrEq(existing.EstimatedMicrousd, r.EstimatedMicrousd)) {
				return errors.New("receipt conflict")
			}
			out = row.Revision
			return nil
		}
		before, err := checkpointFromStored(row.CheckpointJSON)
		if err != nil {
			return err
		}
		if !before.apiPending() {
			return errors.New("missing pending HTTP checkpoint")
		}
		rev, err := casAPISession(ctx, q, f, cp, at)
		if err != nil {
			return err
		}
		if _, err := execN(ctx, q,
			"UPDATE api_bot_attempts SET state=?,actual_speed=?,usage_json=?,estimated_microusd=?,finished_at=? WHERE id=? AND state='reserved'",
			r.State, r.ActualSpeed, usage, r.EstimatedMicrousd, at, id); err != nil {
			return err
		}
		out = rev
		return nil
	})
	return out, err
}

func APIBotRecoverUnknown(ctx context.Context, s *CoreStore, runID string) (int64, error) {
	var n int64
	err := s.Write(ctx, func(q CoreConn) error {
		var err error
		n, err = execN(ctx, q,
			"UPDATE api_bot_attempts SET state='unknown',estimated_microusd=NULL,finished_at=? WHERE state='reserved' AND run_id=? AND NOT EXISTS(SELECT 1 FROM runs WHERE id=? AND state IN ('running','starting'))",
			Now(), runID, runID)
		return err
	})
	return n, err
}

func CloseReservedUnknownOn(ctx context.Context, q CoreConn, botID, runID, turnID, finishedAt string) (int64, error) {
	return execN(ctx, q,
		"UPDATE api_bot_attempts SET state='unknown', estimated_microusd=NULL, finished_at=? WHERE bot_id=? AND run_id=? AND turn_id=? AND state='reserved' AND EXISTS (SELECT 1 FROM bots b JOIN runs r ON r.bot_id=b.id JOIN turns t ON t.run_id=r.id JOIN conversations c ON c.id=t.conversation_id WHERE b.id=? AND b.kind IN "+kinds.APISQLList+" AND b.deleted_at IS NULL AND r.id=? AND r.state='running' AND t.id=? AND t.run_id=r.id AND t.status='in_flight' AND c.bot_id=b.id)",
		finishedAt, botID, runID, turnID, botID, runID, turnID)
}

func AbandonRunReservedOn(ctx context.Context, q CoreConn, bot, run, at string) (int64, error) {
	return execN(ctx, q,
		"UPDATE api_bot_attempts SET state='unknown', estimated_microusd=NULL, finished_at=? WHERE bot_id=? AND run_id=? AND state='reserved'",
		at, bot, run)
}

func pruneIn(ctx context.Context, q CoreConn, at string) (int64, error) {
	if _, err := execN(ctx, q,
		"UPDATE api_bot_attempts SET state='unknown',estimated_microusd=NULL,finished_at=? WHERE state='reserved' AND (session_id IS NULL OR session_id IN(SELECT s.id FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id WHERE s.expires_at<=? OR b.deleted_at IS NOT NULL))",
		at, at); err != nil {
		return 0, err
	}
	if _, err := execN(ctx, q,
		"DELETE FROM api_bot_rejected_responses WHERE bot_id IN (SELECT id FROM bots WHERE deleted_at IS NOT NULL)"); err != nil {
		return 0, err
	}
	return execN(ctx, q,
		"DELETE FROM api_bot_sessions WHERE expires_at<=? OR bot_id IN(SELECT id FROM bots WHERE deleted_at IS NOT NULL)", at)
}

func APIBotPrune(ctx context.Context, s *CoreStore) (int64, error) {
	var n int64
	err := s.Write(ctx, func(q CoreConn) error {
		var err error
		n, err = pruneIn(ctx, q, Now())
		return err
	})
	return n, err
}

type StartupPrune struct {
	Blocked bool
	Pruned  int64
}

func APIBotPruneUnlessUnresolved(ctx context.Context, s *CoreStore) (StartupPrune, error) {
	var out StartupPrune
	err := s.Write(ctx, func(q CoreConn) error {
		at := Now()
		blocked, err := scanExists(ctx, q,
			"SELECT EXISTS(SELECT 1 FROM api_bot_join_receipts j JOIN api_bot_sessions s ON s.id=j.session_id JOIN bots b ON b.id=s.bot_id WHERE (s.expires_at<=? OR b.deleted_at IS NOT NULL) AND j.state!='applied')",
			at)
		if err != nil {
			return err
		}
		if blocked {
			out = StartupPrune{Blocked: true}
			return nil
		}
		n, err := pruneIn(ctx, q, at)
		out = StartupPrune{Pruned: n}
		return err
	})
	return out, err
}

type SessionCursor struct {
	BotID string
	ID    string
}

type SessionRow struct {
	BotID       string
	ID          string
	OwnerRunID  *string
	OwnerTurnID *string
	Generation  int64
	Revision    int64
	ExpiresAt   string
	RetiredAt   *string
	DeletedAt   *string
}

func APIBotRetentionCandidates(ctx context.Context, s *CoreStore, after *SessionCursor, at string) ([]SessionRow, error) {
	var afterBot, afterID any
	if after != nil {
		afterBot, afterID = after.BotID, after.ID
	}
	var out []SessionRow
	err := s.Read(func(q CoreConn) error {
		return scanEach(ctx, q,
			"SELECT s.bot_id,s.id,s.owner_run_id,s.owner_turn_id,s.generation,s.revision,s.expires_at,s.retired_at,b.deleted_at FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id WHERE b.kind IN "+kinds.APISQLList+" AND (s.expires_at<=? OR b.deleted_at IS NOT NULL) AND (? IS NULL OR (s.bot_id,s.id)>(?,?)) ORDER BY s.bot_id,s.id LIMIT 64",
			[]any{at, afterBot, afterBot, afterID}, func(r *sql.Rows) error {
				var row SessionRow
				if err := r.Scan(StrictDests(&row.BotID, &row.ID, &row.OwnerRunID, &row.OwnerTurnID, &row.Generation, &row.Revision, &row.ExpiresAt, &row.RetiredAt, &row.DeletedAt)...); err != nil {
					return err
				}
				out = append(out, row)
				return nil
			})
	})
	return out, err
}

func RetentionDeleteOn(ctx context.Context, q CoreConn, c SessionRow, at string) (bool, error) {
	valid, err := scanExists(ctx, q,
		"SELECT EXISTS(SELECT 1 FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id WHERE s.id=? AND s.bot_id=? AND b.kind IN "+kinds.APISQLList+" AND s.owner_run_id IS ? AND s.owner_turn_id IS ? AND s.generation=? AND s.revision=? AND s.expires_at=? AND s.retired_at IS ? AND b.deleted_at IS ? AND (s.expires_at<=? OR b.deleted_at IS NOT NULL) AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.bot_id=s.bot_id AND r.state IN ('starting','running','stopping')))",
		c.ID, c.BotID, c.OwnerRunID, c.OwnerTurnID, c.Generation, c.Revision, c.ExpiresAt, c.RetiredAt, c.DeletedAt, at)
	if err != nil || !valid {
		return false, err
	}
	if _, err := execN(ctx, q,
		"UPDATE api_bot_attempts SET state='unknown',estimated_microusd=NULL,finished_at=? WHERE session_id=? AND state='reserved'",
		at, c.ID); err != nil {
		return false, err
	}
	n, err := execN(ctx, q,
		"DELETE FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id IS ? AND owner_turn_id IS ? AND generation=? AND revision=? AND expires_at=? AND retired_at IS ?",
		c.ID, c.BotID, c.OwnerRunID, c.OwnerTurnID, c.Generation, c.Revision, c.ExpiresAt, c.RetiredAt)
	return n == 1, err
}

func ExplicitRetireDeleteOn(ctx context.Context, q CoreConn, c SessionRow, at string) (bool, error) {
	valid, err := scanExists(ctx, q,
		"SELECT EXISTS(SELECT 1 FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id WHERE s.id=? AND s.bot_id=? AND b.kind IN "+kinds.APISQLList+" AND b.deleted_at IS NULL AND s.owner_run_id IS ? AND s.owner_turn_id IS ? AND s.generation=? AND s.revision=? AND s.expires_at=? AND s.retired_at IS NULL AND ? IS NULL AND NOT EXISTS(SELECT 1 FROM runs r WHERE r.bot_id=s.bot_id AND r.state IN ('starting','running','stopping')))",
		c.ID, c.BotID, c.OwnerRunID, c.OwnerTurnID, c.Generation, c.Revision, c.ExpiresAt, c.RetiredAt)
	if err != nil || !valid {
		return false, err
	}
	if _, err := execN(ctx, q,
		"UPDATE api_bot_attempts SET state='unknown',estimated_microusd=NULL,finished_at=? WHERE session_id=? AND state='reserved'",
		at, c.ID); err != nil {
		return false, err
	}
	n, err := execN(ctx, q,
		"DELETE FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id IS ? AND owner_turn_id IS ? AND generation=? AND revision=? AND expires_at=? AND retired_at IS NULL",
		c.ID, c.BotID, c.OwnerRunID, c.OwnerTurnID, c.Generation, c.Revision, c.ExpiresAt)
	return n == 1, err
}

func APIBotRebind(ctx context.Context, s *CoreStore, old Fence, newRun, newTurn string, newGeneration int64) (int64, error) {
	if !(newGeneration >= old.Generation && (newRun == old.Run || newGeneration > old.Generation)) {
		return 0, errors.New("generation must advance for a new run")
	}
	var revision int64
	err := s.Write(ctx, func(q CoreConn) error {
		at := Now()
		next := Fence{Session: old.Session, Bot: old.Bot, Run: newRun, Turn: newTurn, Generation: newGeneration, Revision: old.Revision}
		if err := checkAPIBotOwner(ctx, q, next); err != nil {
			return err
		}
		var row apiSessionRow
		ok, err := scanOne(ctx, q,
			"SELECT owner_run_id,owner_turn_id,generation,revision,checkpoint_json FROM api_bot_sessions WHERE id=? AND bot_id=? AND retired_at IS NULL AND expires_at>?",
			[]any{old.Session, old.Bot, at},
			StrictDests(&row.OwnerRunID, &row.OwnerTurnID, &row.Generation, &row.Revision, &row.CheckpointJSON)...)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("session unavailable")
		}
		if !(row.Generation == old.Generation && row.Revision == old.Revision &&
			ptrIs(row.OwnerRunID, old.Run) && ptrIs(row.OwnerTurnID, old.Turn)) {
			return errors.New("stale handover fence")
		}
		cp, err := checkpointFromStored(row.CheckpointJSON)
		if err != nil {
			return err
		}
		ownerFailed, err := scanExists(ctx, q,
			"SELECT EXISTS(SELECT 1 FROM turns t JOIN api_bot_join_receipts j ON j.turn_id=t.id AND j.session_id=? AND j.bot_id=? AND j.run_id=t.run_id AND j.state='applied' AND j.outcome='failed' WHERE t.id=? AND t.run_id=? AND t.status='failed')",
			old.Session, old.Bot, old.Turn, old.Run)
		if err != nil {
			return err
		}
		if !cp.settledAfterFailedOwner(ownerFailed) {
			return errors.New("unresolved session cannot be handed over")
		}
		if cp.pending() {
			value := cp.Value()
			value["api_pending"] = false
			if cp, err = NewCheckpoint(value); err != nil {
				return err
			}
		}
		if old.Revision == math.MaxInt64 {
			return errors.New("revision overflow")
		}
		revision = old.Revision + 1
		_, err = execN(ctx, q,
			"UPDATE api_bot_sessions SET owner_run_id=?,owner_turn_id=?,generation=?,revision=?,checkpoint_json=? WHERE id=?",
			newRun, newTurn, newGeneration, revision, cp.raw, old.Session)
		return err
	})
	return revision, err
}

func APIBotRetire(ctx context.Context, s *CoreStore, f Fence) error {
	if f.Revision == math.MaxInt64 {
		return errors.New("revision overflow")
	}
	return s.Write(ctx, func(q CoreConn) error {
		at := Now()
		changed, err := execN(ctx, q,
			"UPDATE api_bot_sessions SET retired_at=?,checkpoint_json='{}',revision=? WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND revision=? AND retired_at IS NULL",
			at, f.Revision+1, f.Session, f.Bot, f.Run, f.Turn, f.Generation, f.Revision)
		if err != nil {
			return err
		}
		if changed != 1 {
			return errors.New("stale retirement fence")
		}
		_, err = execN(ctx, q,
			"UPDATE api_bot_attempts SET state='unknown',estimated_microusd=NULL,finished_at=? WHERE session_id=? AND state='reserved'",
			at, f.Session)
		return err
	})
}

func SanitizeContentBlocks(blocks []any) []any {
	out := make([]any, 0, len(blocks))
	for _, b := range blocks {
		obj := map[string]any{}
		if m, ok := b.(map[string]any); ok {
			if t, ok := m["type"].(string); ok {
				obj["type"] = t
			}
			if n, ok := m["name"].(string); ok {
				obj["name"] = n
			}
		}
		out = append(out, obj)
	}
	return out
}

type RejectedResponseRecord struct {
	BotID         string
	TurnID        string
	AttemptID     string
	CreatedAt     string
	Reason        string
	ResponseModel string
	StopReason    string
	Usage         any
	ContentBlocks []any
}

type RejectedResponseRow struct {
	ID                int64  `json:"id"`
	BotID             string `json:"bot_id"`
	TurnID            string `json:"turn_id"`
	AttemptID         string `json:"attempt_id"`
	CreatedAt         string `json:"created_at"`
	Reason            string `json:"reason"`
	ResponseModel     string `json:"response_model"`
	StopReason        string `json:"stop_reason"`
	UsageJSON         string `json:"usage_json"`
	ContentBlocksJSON string `json:"content_blocks_json"`
}

func APIBotRecordRejectedResponse(ctx context.Context, s *CoreStore, rec RejectedResponseRecord) (int64, error) {
	blocks, err := encodeCanonical(SanitizeContentBlocks(rec.ContentBlocks))
	if err != nil {
		return 0, err
	}
	usage, err := encodeCanonical(rec.Usage)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.Write(ctx, func(q CoreConn) error {
		found, err := scanOne(ctx, q,
			`INSERT INTO api_bot_rejected_responses
	            (bot_id, turn_id, attempt_id, created_at, reason, response_model, stop_reason, usage_json, content_blocks_json)
	           VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	           RETURNING id`,
			[]any{rec.BotID, rec.TurnID, rec.AttemptID, rec.CreatedAt, rec.Reason, rec.ResponseModel, rec.StopReason, usage, blocks},
			StrictDests(&id)...)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("rejected response insert returned no id")
		}
		_, err = execN(ctx, q,
			`DELETE FROM api_bot_rejected_responses
	           WHERE bot_id = ? AND id NOT IN (
	               SELECT id FROM api_bot_rejected_responses
	               WHERE bot_id = ?
	               ORDER BY id DESC
	               LIMIT ?
	           )`,
			rec.BotID, rec.BotID, MaxRejectedResponsesPerBot)
		return err
	})
	return id, err
}

func APIBotListRejectedResponses(ctx context.Context, s *CoreStore, botID *string, limit int64) ([]RejectedResponseRow, error) {
	query := "SELECT id, bot_id, turn_id, attempt_id, created_at, reason, response_model, stop_reason, usage_json, content_blocks_json FROM api_bot_rejected_responses"
	var args []any
	if botID != nil {
		query += " WHERE bot_id = ?"
		args = append(args, *botID)
	}
	query += " ORDER BY id ASC LIMIT ?"
	args = append(args, limit)
	var out []RejectedResponseRow
	err := s.Read(func(q CoreConn) error {
		return scanEach(ctx, q, query, args, func(r *sql.Rows) error {
			var row RejectedResponseRow
			if err := r.Scan(StrictDests(&row.ID, &row.BotID, &row.TurnID, &row.AttemptID, &row.CreatedAt, &row.Reason,
				&row.ResponseModel, &row.StopReason, &row.UsageJSON, &row.ContentBlocksJSON)...); err != nil {
				return err
			}
			out = append(out, row)
			return nil
		})
	})
	return out, err
}

type StuckAPIBot struct {
	BotID  string
	Name   string
	Reason string
}

func StuckClaudeAPIBotsInDB(ctx context.Context, s *CoreStore, reservedCutoff, staleUnknownCutoff string) ([]StuckAPIBot, error) {
	var bots []StuckAPIBot
	err := s.Read(func(q CoreConn) error {
		return scanEach(ctx, q,
			"SELECT id, name FROM bots WHERE kind IN "+kinds.APISQLList+" AND deleted_at IS NULL", nil,
			func(r *sql.Rows) error {
				var b StuckAPIBot
				if err := r.Scan(StrictDests(&b.BotID, &b.Name)...); err != nil {
					return err
				}
				bots = append(bots, b)
				return nil
			})
	})
	if err != nil {
		return nil, err
	}
	var stuck []StuckAPIBot
	for _, b := range bots {
		var reason string
		if err := s.Read(func(q CoreConn) error {
			reason = stuckReason(ctx, q, b.BotID, reservedCutoff, staleUnknownCutoff)
			return nil
		}); err != nil {
			return nil, err
		}
		if reason != "" {
			stuck = append(stuck, StuckAPIBot{BotID: b.BotID, Name: b.Name, Reason: reason})
		}
	}
	return stuck, nil
}

func stuckReason(ctx context.Context, q CoreConn, botID, reservedCutoff, staleUnknownCutoff string) string {
	hasStalled, err := scanExists(ctx, q,
		"SELECT EXISTS(SELECT 1 FROM api_bot_attempts WHERE bot_id=? AND state='reserved' AND created_at < ?)",
		botID, reservedCutoff)
	if err != nil {
		slog.Warn("API bot 卡住偵測：查詢失敗，視為未卡住", "bot_id", botID, "check", "reserved_attempt", "error", err)
		hasStalled = false
	}
	if hasStalled {
		return "reserved_attempt_timeout"
	}

	var raw string
	var ownerTurn *string
	found, err := scanOne(ctx, q,
		"SELECT checkpoint_json, owner_turn_id FROM api_bot_sessions WHERE bot_id=? AND retired_at IS NULL ORDER BY updated_at DESC LIMIT 1",
		[]any{botID}, StrictDests(&raw, &ownerTurn)...)
	if err != nil {
		slog.Warn("API bot 卡住偵測：查詢失敗，視為未卡住", "bot_id", botID, "check", "session", "error", err)
		return ""
	}
	if !found {
		return ""
	}
	v, err := decodeJSON(raw)
	if err != nil {
		return ""
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	apiPending, _ := obj["api_pending"].(bool)
	toolPending := obj["tool_pending"] != nil
	if !(apiPending || toolPending) {
		return ""
	}

	ownerEnded := true
	if ownerTurn != nil {
		var status *string
		if _, err := scanOne(ctx, q, "SELECT status FROM turns WHERE id=?", []any{*ownerTurn}, StrictDests(&status)...); err != nil {
			slog.Warn("API bot 卡住偵測：查詢失敗，回合狀態視為不明", "bot_id", botID, "check", "owner_status", "error", err)
			status = nil
		}
		ownerEnded = status == nil || (*status != "queued" && *status != "in_flight")
	}
	if ownerEnded {
		return "checkpoint_pending_after_owner_exit"
	}

	hasStale, err := scanExists(ctx, q,
		"SELECT EXISTS(SELECT 1 FROM api_bot_attempts WHERE bot_id=? AND state='unknown' AND COALESCE(finished_at, created_at) < ?)",
		botID, staleUnknownCutoff)
	if err != nil {
		slog.Warn("API bot 卡住偵測：查詢失敗，視為未卡住", "bot_id", botID, "check", "unknown_attempt", "error", err)
		return ""
	}
	if hasStale {
		return "unknown_attempt_stuck"
	}
	return ""
}

func normalizeJSON(v any) (any, string, error) {
	raw, err := encodeCanonical(v)
	if err != nil {
		return nil, "", err
	}
	out, err := decodeJSON(raw)
	if err != nil {
		return nil, "", err
	}
	return out, raw, nil
}

func encodeCanonical(v any) (string, error) {
	return serdejson.MarshalSortedString(v)
}

func decodeJSON(raw string) (any, error) {
	return serdejson.DecodeAny(raw)
}

func ptrIs(p *string, want string) bool {
	return p != nil && *p == want
}

func ptrEq(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func int64PtrEq(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func PendingSettledAfterFailedOwner(apiPending, toolPending, ownerFailed bool) bool {
	return pendingSettledAfterFailedOwner(apiPending, toolPending, ownerFailed)
}

func APIBotCheckpointRaw(ctx context.Context, s *CoreStore, f Fence) (string, error) {
	var raw string
	err := s.Read(func(q CoreConn) error {
		ok, err := scanOne(ctx, q,
			"SELECT checkpoint_json FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND revision=? AND retired_at IS NULL",
			[]any{f.Session, f.Bot, f.Run, f.Turn, f.Generation, f.Revision}, StrictDests(&raw)...)
		if err == nil && !ok {
			err = errors.New("session unavailable")
		}
		return err
	})
	return raw, err
}

const apiBotUnstartedOwner = " WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND retired_at IS NULL AND NOT EXISTS(SELECT 1 FROM api_bot_join_receipts j WHERE j.session_id=api_bot_sessions.id AND j.turn_id=api_bot_sessions.owner_turn_id) AND NOT EXISTS(SELECT 1 FROM api_bot_attempts a WHERE a.session_id=api_bot_sessions.id AND a.turn_id=api_bot_sessions.owner_turn_id)"

func APIBotRevertOwnerOn(ctx context.Context, q CoreConn, cur Fence, prev *Fence, prevCheckpoint string) (reverted, already bool, err error) {
	var n int64
	if prev == nil {
		n, err = execN(ctx, q, "DELETE FROM api_bot_sessions"+apiBotUnstartedOwner, cur.Session, cur.Bot, cur.Run, cur.Turn, cur.Generation)
	} else {
		n, err = execN(ctx, q, "UPDATE api_bot_sessions SET owner_run_id=?,owner_turn_id=?,generation=?,revision=?,checkpoint_json=?"+apiBotUnstartedOwner,
			prev.Run, prev.Turn, prev.Generation, prev.Revision, prevCheckpoint, cur.Session, cur.Bot, cur.Run, cur.Turn, cur.Generation)
	}
	if err != nil || n == 1 {
		return n == 1, false, err
	}
	if prev == nil {
		already, err = scanExists(ctx, q, "SELECT NOT EXISTS(SELECT 1 FROM api_bot_sessions WHERE id=?)", cur.Session)
	} else {
		already, err = scanExists(ctx, q, "SELECT EXISTS(SELECT 1 FROM api_bot_sessions WHERE id=? AND bot_id=? AND owner_run_id=? AND owner_turn_id=? AND generation=? AND revision=? AND retired_at IS NULL)",
			prev.Session, prev.Bot, prev.Run, prev.Turn, prev.Generation, prev.Revision)
	}
	return false, already, err
}
