package miscreads

import (
	"context"
	"errors"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
)

const (
	defaultShadowRows = 200
	maxShadowRows     = 1000

	shadowQuery = `SELECT id, at, bot_id, run_id, kind, matched_line, composer_idle, regex_verdict, jev_is_live_ui, jev_same_work,
		model, ms, input_tokens, error, cleared_at, assignment_id, claims_verified, asks_parent_action
		FROM judge_shadow ORDER BY at DESC LIMIT ?`
)

type Judge struct {
	Config interface {
		Get() (config.Config, error)
	}
	Keys interface {
		ReadKey(ctx context.Context, path string) (string, error)
	}
	Store interface {
		Read(fn func(db.CoreConn) error) error
	}
}

func (j *Judge) config() (config.JudgeCfg, []string, error) {
	cfg, err := j.Config.Get()
	if err != nil {
		return config.JudgeCfg{}, nil, upstream(err)
	}
	projects := cfg.Judge.Projects
	if projects == nil {
		projects = []string{}
	}
	return cfg.Judge, projects, nil
}

func (j *Judge) keyError(ctx context.Context, path string) any {
	_, err := j.Keys.ReadKey(ctx, path)
	if err == nil {
		return nil
	}
	if cause := errors.Unwrap(err); cause != nil {
		return "key file unreadable: " + rustio.Format(cause)
	}
	return err.Error()
}

func judgeSettings(rt *Runtime, r *http.Request) (any, error) {
	cfg, projects, err := rt.Judge.config()
	if err != nil {
		return nil, err
	}
	keyError := rt.Judge.keyError(r.Context(), cfg.KeyFile)
	return map[string]any{
		"enabled": cfg.Enabled, "projects": projects, "model": cfg.Model, "key_present": keyError == nil, "key_error": keyError,
	}, nil
}

type shadowRow struct {
	ID               string   `json:"id"`
	At               string   `json:"at"`
	BotID            string   `json:"bot_id"`
	RunID            string   `json:"run_id"`
	Kind             string   `json:"kind"`
	MatchedLine      string   `json:"matched_line"`
	ComposerIdle     bool     `json:"composer_idle"`
	RegexVerdict     string   `json:"regex_verdict"`
	JevIsLiveUI      *float64 `json:"jev_is_live_ui"`
	JevSameWork      *float64 `json:"jev_same_work"`
	Model            *string  `json:"model"`
	Ms               *int64   `json:"ms"`
	InputTokens      *int64   `json:"input_tokens"`
	Error            *string  `json:"error"`
	ClearedAt        *string  `json:"cleared_at"`
	AssignmentID     *string  `json:"assignment_id"`
	ClaimsVerified   *float64 `json:"claims_verified"`
	AsksParentAction *float64 `json:"asks_parent_action"`
}

func (j *Judge) rows(ctx context.Context, limit int64) ([]shadowRow, error) {
	out := []shadowRow{}
	err := j.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, shadowQuery, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s shadowRow
			if err := rows.Scan(db.StrictDests(&s.ID, &s.At, &s.BotID, &s.RunID, &s.Kind, &s.MatchedLine, &s.ComposerIdle, &s.RegexVerdict, &s.JevIsLiveUI, &s.JevSameWork,
				&s.Model, &s.Ms, &s.InputTokens, &s.Error, &s.ClearedAt, &s.AssignmentID, &s.ClaimsVerified, &s.AsksParentAction)...); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

func judgeShadow(rt *Runtime, r *http.Request) (any, error) {
	if _, ok := plainQuery(r); !ok {
		return nil, errToRust
	}
	var given *int64
	if err := axumjson.Query(r, axumjson.OptionI64("limit", &given)); err != nil {
		return nil, err
	}
	limit := int64(defaultShadowRows)
	if given != nil {
		limit = min(max(*given, 1), maxShadowRows)
	}
	cfg, projects, err := rt.Judge.config()
	if err != nil {
		return nil, err
	}
	rows, err := rt.Judge.rows(r.Context(), limit)
	if err != nil {
		return nil, upstream(err)
	}
	return map[string]any{
		"enabled": cfg.Enabled, "projects": projects, "model": cfg.Model, "rows": rows,
		"suggested_by": judge.SuggestedBy, "source_label": judge.SourceLabel, "suggestion_only": true,
	}, nil
}
