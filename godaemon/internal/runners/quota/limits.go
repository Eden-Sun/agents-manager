package quota

import (
	"context"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func BotHosts(ctx context.Context, q db.CoreConn) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT b.id, p.host FROM bots b JOIN projects p ON p.id = b.project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, host string
		if err := rows.Scan(db.StrictDests(&id, &host)...); err != nil {
			return nil, err
		}
		out[id] = host
	}
	return out, rows.Err()
}

func ActiveRunsByBot(ctx context.Context, q db.CoreConn) (map[string]db.Run, error) {
	runs, err := db.AllActiveRuns(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make(map[string]db.Run, len(runs))
	for _, r := range runs {
		if _, ok := out[r.BotID]; !ok {
			out[r.BotID] = r
		}
	}
	return out, nil
}

func ModelOfRun(bot db.Bot, run *db.Run) *string {
	m := bot.Model
	if run != nil && run.RuntimeModel != nil {
		m = run.RuntimeModel
	}
	if m == nil {
		return nil
	}
	return nonBlank(*m)
}

func nonBlank(s string) *string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return &s
}

func PickLimitHit(owed *qm.LimitHit, keys []string, model *string, quotas map[string]qm.Quota, now time.Time, ignores func(key string, hit *qm.LimitHit) bool) *qm.LimitHit {
	if owed != nil {
		return owed
	}
	for _, k := range keys {
		q, ok := quotas[k]
		if !ok || q.LimitHit == nil {
			continue
		}
		if !qm.LimitHitExpired(q.LimitHit, now) && qm.LimitHitBlocksModel(q.LimitHit, model) && (ignores == nil || !ignores(k, q.LimitHit)) {
			return q.LimitHit
		}
	}
	return nil
}

func BaseFromIdentities(kind string, identity *string, identities []qm.IdentityCfg) string {
	if identity == nil {
		return kind
	}
	idn := strings.TrimSpace(*identity)
	if idn == "" {
		return kind
	}
	shares := false
	for _, i := range identities {
		if i.Name == idn {
			if i.Kind != kind {
				shares = true
			} else {
				shares = qm.IdentitySharesDefault(kind, i.Env)
			}
			break
		}
	}
	return qm.QuotaBaseDefaultAware(kind, &idn, shares)
}
