package main

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

const coldBackfillLoopName = "codex-cold-backfill"

func (q *quotaRun) codexHomeUses(ctx context.Context) ([]rq.CodexHomeUse, bool, error) {
	if _, known := q.c.hosts.tools.Snapshot(qm.LocalHost); !known {
		return nil, false, nil
	}
	var bots []db.Bot
	runs := map[string]db.Run{}
	err := q.c.store.Read(func(conn db.CoreConn) error {
		live, err := db.LiveBots(ctx, conn)
		if err != nil {
			return err
		}
		for _, b := range live {
			if b.Kind != "codex" {
				continue
			}
			host, err := db.BotHost(ctx, conn, b.ID)
			if err != nil {
				return err
			}
			if host == qm.LocalHost {
				bots = append(bots, b)
			}
		}
		active, err := db.AllActiveRuns(ctx, conn)
		for _, r := range active {
			if _, seen := runs[r.BotID]; !seen {
				runs[r.BotID] = r
			}
		}
		return err
	})
	if err != nil {
		return nil, false, err
	}
	var uses []rq.CodexHomeUse
	add := func(b db.Bot, model string) {
		if home, ok := q.c.lcObs.roots.CodexHome(ctx, b); ok {
			key := qm.QuotaKey(qm.LocalHost, qm.QuotaBaseForHost(q.c.run.peers.quotaIDs, qm.LocalHost, "codex", b.Identity))
			uses = append(uses, rq.CodexHomeUse{Home: home, Key: key, Model: model})
		}
	}
	add(db.Bot{Kind: "codex"}, "")
	for _, id := range q.identities(ctx, qm.LocalHost) {
		if id.Kind == "codex" {
			add(db.Bot{Kind: "codex", Identity: &id.Name}, "")
		}
	}
	for _, b := range bots {
		var run *db.Run
		model := b.Model
		if r, ok := runs[b.ID]; ok {
			run = &r
			if r.RuntimeModel != nil {
				model = r.RuntimeModel
			}
		}
		b.Identity = rq.IdentityForRun(b, run)
		name := ""
		if model != nil {
			name = strings.TrimSpace(*model)
		}
		add(b, name)
	}
	return uses, true, nil
}
