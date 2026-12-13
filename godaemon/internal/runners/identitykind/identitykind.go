package identitykind

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	sqlBotIdentities = `SELECT b.id, b.name, b.kind, b.identity, b.managed_by FROM bots b JOIN projects p ON p.id = b.project_id
          WHERE p.host = ? AND b.deleted_at IS NULL AND b.identity IS NOT NULL AND b.identity != ''`
	sqlClearIdentity = "UPDATE bots SET identity = NULL WHERE id = ? AND identity = ? AND managed_by != 'user'"
)

type Quotas interface {
	Readings() (map[string]quota.Quota, map[string]bool)
	Forget(key string)
}

type Deps struct {
	Store      *db.CoreStore
	Identities func(ctx context.Context, host string) (list []tools.Identity, detected bool)
	Quotas     func() Quotas
	Emit       func(ctx context.Context, kind string, payload any)
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Identities == nil || d.Quotas == nil || d.Emit == nil {
		return nil, errors.New("identitykind: Store, Identities, Quotas and Emit are required")
	}
	return &Service{d: d}, nil
}

type botIdentity struct{ id, name, kind, identity, managedBy string }

func (s *Service) CleanupHost(ctx context.Context, host string) (cleared, removed int) {
	identities, detected := s.d.Identities(ctx, host)
	if !detected || len(identities) == 0 {
		return 0, 0
	}
	kinds := make(map[string]string, len(identities))
	for _, i := range identities {
		if _, ok := kinds[i.Name]; !ok {
			kinds[i.Name] = i.Kind
		}
	}
	return s.clearBots(ctx, host, kinds), s.dropQuotas(ctx, host, kinds)
}

func (s *Service) clearBots(ctx context.Context, host string, kinds map[string]string) int {
	bots, err := s.botIdentities(ctx, host)
	if err != nil {
		slog.Warn("cannot read the identities bots carry; none cleared", "host", host, "error", err)
		return 0
	}
	cleared := 0
	for _, b := range bots {
		kind, known := kinds[b.identity]
		if !known || kind == b.kind {
			continue
		}
		attrs := []any{"host", host, "bot", b.name, "identity", b.identity, "identity_kind", kind, "bot_kind", b.kind}
		if b.managedBy == "user" {
			slog.Warn("a user bot carries an identity of another kind; fix it in config.toml", attrs...)
			continue
		}
		var n int64
		if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
			res, err := q.ExecContext(ctx, sqlClearIdentity, b.id, b.identity)
			if err != nil {
				return err
			}
			n, err = res.RowsAffected()
			return err
		}); err != nil {
			slog.Warn("cannot clear an identity of another kind from a bot", append(attrs, "error", err)...)
			continue
		}
		if n > 0 {
			cleared++
			slog.Info("cleared an identity of another kind from a bot", attrs...)
			s.d.Emit(ctx, eventbus.KindBotChanged, map[string]any{"bot_id": b.id})
		}
	}
	return cleared
}

func (s *Service) botIdentities(ctx context.Context, host string) ([]botIdentity, error) {
	var out []botIdentity
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlBotIdentities, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b botIdentity
			if err := rows.Scan(db.StrictDests(&b.id, &b.name, &b.kind, &b.identity, &b.managedBy)...); err != nil {
				return err
			}
			out = append(out, b)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) dropQuotas(ctx context.Context, host string, kinds map[string]string) int {
	quotas := s.d.Quotas()
	if quotas == nil {
		return 0
	}
	readings, _ := quotas.Readings()
	removed := 0
	for _, key := range slices.Sorted(maps.Keys(readings)) {
		if !foreignKey(key, host, kinds) {
			continue
		}
		quotas.Forget(key)
		removed++
		slog.Info("removed a quota key for an identity of another kind", "host", host, "key", key)
		s.d.Emit(ctx, eventbus.KindQuotaUpdated, map[string]any{"kind": key, "host": host, "quota": nil})
	}
	return removed
}

func foreignKey(key, host string, kinds map[string]string) bool {
	base := key
	if host == tools.LocalHost {
		if strings.Contains(key, "/") {
			return false
		}
	} else {
		rest, ok := strings.CutPrefix(key, host+"/")
		if !ok {
			return false
		}
		base = rest
	}
	kind, name, ok := strings.Cut(base, ":")
	if !ok {
		return false
	}
	owner, known := kinds[name]
	return known && owner != kind
}
