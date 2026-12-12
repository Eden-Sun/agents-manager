package cclass

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

func init() {
	routeWrite(http.MethodPost, "/api/order", deps.UserAndBot, postOrder)
}

type setOrder struct {
	_        struct{}             `serde:"SetOrder"`
	Projects *[]string            `json:"projects" serde:"default"`
	Bots     *map[string][]string `json:"bots" serde:"default"`
	Primary  *[]string            `json:"primary" serde:"default"`
}

func reorderBy[T any](items []T, want []string, idOf func(T) (string, bool)) []T {
	rank := make(map[string]int, len(want))
	for i, id := range want {
		rank[id] = i
	}
	n := len(want)
	type keyed struct {
		r, i int
		it   T
	}
	ks := make([]keyed, len(items))
	for i, it := range items {
		r := n + i
		if id, ok := idOf(it); ok {
			if got, named := rank[id]; named {
				r = got
			}
		}
		ks[i] = keyed{r: r, i: i, it: it}
	}
	sort.SliceStable(ks, func(a, b int) bool {
		if ks[a].r != ks[b].r {
			return ks[a].r < ks[b].r
		}
		return ks[a].i < ks[b].i
	})
	out := make([]T, len(ks))
	for i, k := range ks {
		out[i] = k.it
	}
	return out
}

func cfgID(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	id, ok := m["id"].(string)
	return id, ok
}

func postOrder(ctx context.Context, q request) (any, error) {
	var b setOrder
	if err := axumjson.Body(q.Request, &b); err != nil {
		return nil, err
	}
	if b.Projects == nil && b.Bots == nil && b.Primary == nil {
		return nil, bad("order: projects、bots 或 primary 至少要有一個")
	}
	if b.Primary != nil && (b.Projects != nil || b.Bots != nil) {
		return nil, bad("order: primary（只存 DB）不能跟 projects／bots（寫 config.toml）同一個請求送，請分成兩次")
	}
	rt := q.rt
	if rt.Store == nil {
		return nil, notWired("db")
	}
	if b.Primary != nil {
		if err := validatePrimary(ctx, rt.Store, *b.Primary); err != nil {
			return nil, err
		}
	}
	if b.Projects != nil || b.Bots != nil {
		if rt.Projection == nil {
			return nil, notWired("config_projection")
		}
		err := rt.Projection.UpdateAndProject(ctx, func(cfg map[string]any) error {
			projects, _ := cfg["projects"].([]any)
			if b.Projects != nil {
				projects = reorderBy(projects, *b.Projects, cfgID)
				cfg["projects"] = projects
			}
			if b.Bots != nil {
				for _, p := range projects {
					pm, ok := p.(map[string]any)
					if !ok {
						continue
					}
					id, ok := pm["id"].(string)
					if !ok {
						continue
					}
					want, ok := (*b.Bots)[id]
					if !ok {
						continue
					}
					bots, _ := pm["bots"].([]any)
					pm["bots"] = reorderBy(bots, want, cfgID)
				}
			}
			return nil
		})
		if err != nil {
			return nil, cfgErr(err)
		}
	}
	if b.Primary != nil {
		if err := writePrimary(ctx, rt.Store, *b.Primary); err != nil {
			return nil, err
		}
	}
	rt.emit("project_changed", map[string]any{"reason": "order"})
	return map[string]any{"ok": true}, nil
}

func validatePrimary(ctx context.Context, s *db.CoreStore, ids []string) error {
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return bad(fmt.Sprintf("order: primary 裡 `%s` 重複", id))
		}
		seen[id] = true
	}
	for _, id := range ids {
		var live bool
		err := s.Read(func(c db.CoreConn) error {
			rows, err := c.QueryContext(ctx, "SELECT 1 FROM bots WHERE id = ? AND deleted_at IS NULL", id)
			if err != nil {
				return err
			}
			defer rows.Close()
			live = rows.Next()
			return rows.Err()
		})
		if err != nil {
			return up(err)
		}
		if !live {
			return bad(fmt.Sprintf("order: 未知的 bot `%s`", id))
		}
	}
	return nil
}

var errUnknownPrimary = errors.New("unknown primary bot")

func writePrimary(ctx context.Context, s *db.CoreStore, ids []string) error {
	var missing string
	err := s.Write(ctx, func(c db.CoreConn) error {
		for i, id := range ids {
			res, err := c.ExecContext(ctx, "UPDATE bots SET primary_position = ? WHERE id = ? AND deleted_at IS NULL", int64(i+1), id)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				missing = id
				return errUnknownPrimary
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errUnknownPrimary):
		return bad(fmt.Sprintf("order: 未知的 bot `%s`", missing))
	case err != nil:
		return up(err)
	}
	return nil
}
