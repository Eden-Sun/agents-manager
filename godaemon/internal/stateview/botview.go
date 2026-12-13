package stateview

import (
	"context"
	"sort"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const visibleBotsSQL = `WITH RECURSIVE owned(id) AS (
             SELECT id FROM bots WHERE id = ?
             UNION
             SELECT child.id FROM bots child JOIN owned parent ON child.parent_bot_id = parent.id
         )
         SELECT id FROM owned`

var botHiddenTop = []string{"restart_batch", "cli_updates", "herdr_updates", "deploy_wait", "default_connected", "herdr_session", "hosts", "identities"}
var botHiddenFields = []string{"persona", "args", "identity", "env", "herdr_session", "unread", "read_mark", "create_request_id"}

func upstream(msg string) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: msg}
}

func (b Builder) ViewForBot(ctx context.Context, caller string) (map[string]any, error) {
	visible := map[string]bool{}
	if err := b.Store.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, visibleBotsSQL, caller)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var id string
			if err := r.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			visible[id] = true
		}
		return r.Err()
	}); err != nil {
		return nil, upstream(err.Error())
	}
	state, err := b.StateJSON(ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range botHiddenTop {
		delete(state, k)
	}
	projects, ok := state["projects"].([]any)
	if !ok {
		return nil, upstream("state snapshot has no projects")
	}
	scoped := []any{}
	for _, pv := range projects {
		project, ok := pv.(map[string]any)
		if !ok {
			continue
		}
		bots, ok := project["bots"].([]any)
		if !ok {
			continue
		}
		kept := []any{}
		for _, bv := range bots {
			bot, isObj := bv.(map[string]any)
			id, _ := bot["id"].(string)
			if !isObj || !visible[id] {
				continue
			}
			if parent, _ := bot["parent_bot_id"].(string); !visible[parent] {
				delete(bot, "parent_bot_id")
			}
			for _, k := range botHiddenFields {
				delete(bot, k)
			}
			kept = append(kept, bot)
		}
		if len(kept) == 0 {
			continue
		}
		project["bots"] = kept
		scoped = append(scoped, project)
	}
	state["projects"] = scoped
	return state, nil
}

type BaselineConfig struct {
	Hosts []string
	Sync  map[string]string
}

func (c BaselineConfig) known(name string) bool {
	if name == localHost {
		return true
	}
	for _, h := range c.Hosts {
		if h == name {
			return true
		}
	}
	return false
}

func (c BaselineConfig) Mode(host string) string {
	if !c.known(host) {
		return "off"
	}
	switch c.Sync[host] {
	case "auto":
		return "auto"
	case "ask":
		return "ask"
	}
	return "off"
}

func (c BaselineConfig) OrphanSyncKeys() []string {
	out := []string{}
	for k := range c.Sync {
		if !c.known(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

type BaselineSource interface {
	Baseline(ctx context.Context) (BaselineConfig, error)
}

type Views struct {
	Builder
	Baseline BaselineSource
}

func (v Views) HostBaseline(ctx context.Context) (core.HostBaselineView, error) {
	cfg, err := v.Baseline.Baseline(ctx)
	if err != nil {
		return core.HostBaselineView{}, err
	}
	sync := map[string]string{localHost: cfg.Mode(localHost)}
	for _, h := range cfg.Hosts {
		sync[h] = cfg.Mode(h)
	}
	return core.HostBaselineView{OrphanSyncKeys: cfg.OrphanSyncKeys(), Sync: sync}, nil
}

var _ core.Views = Views{}
