package childruntime

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const sqlFollow = `UPDATE bots SET model = COALESCE(?, model),
                effort = CASE WHEN ? = 1 THEN NULL ELSE COALESCE(?, effort) END,
                fast = COALESCE(?, fast)
          WHERE id = ? AND managed_by = 'child'
            AND (COALESCE(?, model) IS NOT model
                 OR (CASE WHEN ? = 1 THEN NULL ELSE COALESCE(?, effort) END) IS NOT effort
                 OR COALESCE(?, fast) IS NOT fast)`

type EffortKind int

const (
	EffortKeep EffortKind = iota
	EffortSet
	EffortClear
)

type EffortFollow struct {
	Kind  EffortKind
	Value string
}

func Keep() EffortFollow        { return EffortFollow{Kind: EffortKeep} }
func Set(v string) EffortFollow { return EffortFollow{Kind: EffortSet, Value: v} }
func Clear() EffortFollow       { return EffortFollow{Kind: EffortClear} }
func FromOpt(v *string) EffortFollow {
	if v == nil {
		return Keep()
	}
	return Set(*v)
}

type Emitter func(ctx context.Context, event string, data map[string]any)

func Follow(ctx context.Context, store *db.CoreStore, emit Emitter, botID string, model, effort *string) error {
	return FollowWithFast(ctx, store, emit, botID, model, FromOpt(effort), nil)
}

func FollowWith(ctx context.Context, store *db.CoreStore, emit Emitter, botID string, model *string, effort EffortFollow) error {
	return FollowWithFast(ctx, store, emit, botID, model, effort, nil)
}

func FollowWithFast(ctx context.Context, store *db.CoreStore, emit Emitter, botID string, model *string, effort EffortFollow, fast *bool) error {
	var fastArg any
	if fast != nil {
		v := int64(0)
		if *fast {
			v = 1
		}
		fastArg = v
	}
	var value any
	clear := int64(0)
	switch effort.Kind {
	case EffortKeep:
	case EffortSet:
		value = effort.Value
	case EffortClear:
		clear = 1
	}
	if model == nil && effort.Kind == EffortKeep && fast == nil {
		return nil
	}
	var modelArg any
	if model != nil {
		modelArg = *model
	}
	var n int64
	err := store.Write(ctx, func(q db.CoreConn) error {
		r, err := q.ExecContext(ctx, sqlFollow, modelArg, clear, value, fastArg, botID, modelArg, clear, value, fastArg)
		if err != nil {
			return err
		}
		n, err = r.RowsAffected()
		return err
	})
	if err != nil {
		return err
	}
	if n > 0 {
		slog.Info("child settings follow a switch made in its TUI", "bot", botID, "model", model, "effort", effort)
		emit(ctx, "bot_changed", map[string]any{"bot_id": botID})
	}
	return nil
}
