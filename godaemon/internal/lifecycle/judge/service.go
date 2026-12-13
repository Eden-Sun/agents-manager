package judge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	clearWindow       = 24 * time.Hour
	weeklyClearWindow = 24 * 8 * time.Hour
)

type ShadowRow struct {
	ID               string   `db:"id"`
	At               string   `db:"at"`
	BotID            string   `db:"bot_id"`
	RunID            string   `db:"run_id"`
	Kind             string   `db:"kind"`
	MatchedLine      string   `db:"matched_line"`
	ComposerIdle     bool     `db:"composer_idle"`
	RegexVerdict     string   `db:"regex_verdict"`
	JevIsLiveUI      *float64 `db:"jev_is_live_ui"`
	JevSameWork      *float64 `db:"jev_same_work"`
	Model            *string  `db:"model"`
	Ms               *int64   `db:"ms"`
	InputTokens      *int64   `db:"input_tokens"`
	Error            *string  `db:"error"`
	ClearedAt        *string  `db:"cleared_at"`
	AssignmentID     *string  `db:"assignment_id"`
	ClaimsVerified   *float64 `db:"claims_verified"`
	AsksParentAction *float64 `db:"asks_parent_action"`
}

func (ShadowRow) Table() string { return "judge_shadow" }

type Sample struct {
	BotID       string
	RunID       string
	ProjectID   string
	Kind        string
	MatchedLine string
	Screen      string
}

type SkipError struct{ Skip Skip }

func (e *SkipError) Error() string { return e.Skip.String() }

func (s Skip) String() string {
	switch s {
	case SkipNone:
		return "none"
	case SkipDisabled:
		return "Disabled"
	case SkipProjectNotListed:
		return "ProjectNotListed"
	case SkipFuse:
		return "Fuse"
	}
	return "unknown"
}

type Service struct {
	store *db.CoreStore
	llm   ports.JudgeLLM
	clock ports.Clock
	fuse  sync.Mutex

	afterAsked func(pair string)
}

func New(store *db.CoreStore, llm ports.JudgeLLM, clock ports.Clock) *Service {
	return &Service{store: store, llm: llm, clock: clock}
}

func (s *Service) Observe(ctx context.Context, cfg Config, sample Sample) error {
	if !cfg.Enabled {
		return nil
	}
	label, err := s.projectLabel(ctx, sample.ProjectID)
	if err != nil {
		return err
	}
	ls := lines(sample.Screen)
	composerIdle := screen.ComposerIsIdle(ls)
	matched := Mask(sample.MatchedLine)
	body, err := serdejson.MarshalSorted(RequestBody(cfg.Model, sample.Kind, matched, Tail(sample.Screen), composerIdle))
	if err != nil {
		return err
	}
	id, err := s.reserve(ctx, cfg, sample, label, matched, composerIdle, "limit_hit")
	if err != nil {
		return err
	}
	started := s.clock.MonoNow()
	resp, err := s.llm.Evaluate(ctx, ports.JudgeRequest{Kind: sample.Kind, Body: body})
	ms := s.clock.Since(started).Milliseconds()
	if err != nil {
		return s.settle(ctx, id, nil, nil, nil, ms, errString(err))
	}
	a, err := parseNoul(resp.Body, "is_live_ui")
	if err != nil {
		return s.settle(ctx, id, nil, nil, nil, ms, errString(err))
	}
	return s.settle(ctx, id, &a.value, a.model, a.tokens, ms, nil)
}

func errString(err error) *string {
	msg := err.Error()
	return &msg
}

func (s *Service) projectLabel(ctx context.Context, projectID string) (string, error) {
	var label string
	err := s.store.Read(func(q db.CoreConn) error {
		p, err := db.ProjectByID(ctx, q, projectID)
		if err != nil || p == nil {
			return err
		}
		label = p.Label
		return nil
	})
	return label, err
}

func (s *Service) reserve(ctx context.Context, cfg Config, sample Sample, label, matched string, composerIdle bool, verdict string) (string, error) {
	s.fuse.Lock()
	defer s.fuse.Unlock()
	return s.reserveLocked(ctx, cfg, sample, label, matched, composerIdle, verdict)
}

func (s *Service) reserveLocked(ctx context.Context, cfg Config, sample Sample, label, matched string, composerIdle bool, verdict string) (string, error) {
	now := s.clock.Now()
	cutoff := isoAt(now.Add(-time.Hour))
	var id string
	err := s.store.Write(ctx, func(q db.CoreConn) error {
		asked, err := countSince(ctx, q, cutoff)
		if err != nil {
			return err
		}
		if skip := Gate(cfg, sample.ProjectID, label, asked); skip != SkipNone {
			return &SkipError{Skip: skip}
		}
		row := ShadowRow{
			ID:           db.NewULID(),
			At:           isoAt(now),
			BotID:        sample.BotID,
			RunID:        sample.RunID,
			Kind:         sample.Kind,
			MatchedLine:  matched,
			ComposerIdle: composerIdle,
			RegexVerdict: verdict,
			Error:        strPtr("pending"),
		}
		if err := db.Insert(ctx, q, &row); err != nil {
			return err
		}
		id = row.ID
		return nil
	})
	return id, err
}

func (s *Service) settle(ctx context.Context, id string, p *float64, model *string, tokens *int64, ms int64, errMsg *string) error {
	return s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := db.Patch[ShadowRow](ctx, q, id, db.Row{
			"jev_is_live_ui": p,
			"model":          model,
			"ms":             ms,
			"input_tokens":   tokens,
			"error":          errMsg,
		})
		return err
	})
}

func (s *Service) NoteCleared(ctx context.Context, botID string) error {
	now := s.clock.Now()
	widest := isoAt(now.Add(-(weeklyClearWindow)))
	cutoff := isoAt(now.Add(-clearWindow))
	at := isoAt(now)
	return s.store.Write(ctx, func(q db.CoreConn) error {
		type candidate struct{ id, at, matched string }
		var cands []candidate
		rows, err := q.QueryContext(ctx,
			"SELECT id, at, matched_line FROM judge_shadow WHERE bot_id = ? AND cleared_at IS NULL AND regex_verdict = 'limit_hit' AND at >= ?",
			botID, widest)
		if err != nil {
			return err
		}
		for rows.Next() {
			var c candidate
			if err := rows.Scan(db.StrictDests(&c.id, &c.at, &c.matched)...); err != nil {
				rows.Close()
				return err
			}
			cands = append(cands, c)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var errs []error
		for _, c := range cands {
			if c.at < cutoff && !weeklyLimitLine(c.matched) {
				continue
			}
			if _, err := q.ExecContext(ctx, "UPDATE judge_shadow SET cleared_at = ? WHERE id = ? AND cleared_at IS NULL", at, c.id); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	})
}

func countSince(ctx context.Context, q db.CoreConn, cutoff string) (int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT COUNT(*) FROM judge_shadow WHERE at >= ?", cutoff)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&n)...); err != nil {
			return 0, err
		}
	}
	return n, rows.Err()
}

func weeklyLimitLine(matched string) bool {
	low := asciiLower(matched)
	for _, k := range []string{"weekly", "7-day", "7 day", "seven day", "seven-day", "per week"} {
		if strings.Contains(low, k) {
			return true
		}
	}
	return false
}

type answer struct {
	value  float64
	model  *string
	tokens *int64
}

func parseNoul(body []byte, question string) (answer, error) {
	v, err := serdejson.DecodeAny(string(body))
	if err != nil {
		return answer{}, fmt.Errorf("response was not json: %w", err)
	}
	noul, ok := asF64(member(member(member(v, "answers"), question), "noul"))
	if !ok {
		return answer{}, errors.New("no noul in the answer")
	}
	a := answer{value: noul}
	if m, ok := member(v, "model").(string); ok {
		a.model = &m
	}
	if n, ok := asI64(member(member(v, "usage"), "input_tokens")); ok {
		a.tokens = &n
	}
	return a, nil
}

func member(v any, key string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return m[key]
}

func asF64(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(n), 64)
	return f, err == nil
}

func asI64(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	return i, err == nil
}

func isoAt(t time.Time) string {
	return rstime.Time{Instant: t}.ISOMillis()
}

func strPtr(s string) *string { return &s }

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func countWhere(ctx context.Context, store *db.CoreStore, stmt string, args ...any) (int64, error) {
	var n int64
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&n)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return n, err
}
