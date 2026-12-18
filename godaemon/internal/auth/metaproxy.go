package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

func MetaProxyCaller(ctx context.Context, pool *sql.DB, vals []string) (string, *Rejection) {
	if len(vals) != 1 {
		return "", unauthorized()
	}
	id, token, ok := strings.Cut(strings.TrimSpace(vals[0]), ":")
	if !ok || id == "" || token == "" {
		return "", unauthorized()
	}
	if pool == nil {
		return "", unavailable()
	}
	var kind, hook string
	err := pool.QueryRowContext(ctx, "SELECT kind, hook_token FROM bots WHERE id = ? AND deleted_at IS NULL", id).Scan(db.StrictDests(&kind, &hook)...)
	if errors.Is(err, sql.ErrNoRows) {
		return "", unauthorized()
	}
	if err != nil {
		return "", unavailable()
	}
	if !constantEqual(token, hook) {
		return "", unauthorized()
	}
	if kind != kinds.MuseClaude {
		return "", forbiddenJSON(map[string]string{"error": "forbidden", "reason": "meta_proxy_muse_claude_only"})
	}
	return id, nil
}
