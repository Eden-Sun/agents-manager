package aiapi

import (
	"context"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func KickDetected(_ context.Context, event map[string]any) {
	rt := current.Load()
	if rt == nil || event["notify"] != "update" {
		return
	}
	kind, ok := event["kind"].(string)
	to, known := event["target_version"].(string)
	if !known {
		to, known = event["latest_version"].(string)
	}
	if !ok || !known {
		return
	}
	var installed []string
	hosts, _ := event["hosts"].([]any)
	for _, h := range hosts {
		host, _ := h.(map[string]any)
		if v, ok := host["installed_version"].(string); ok {
			installed = append(installed, v)
		}
	}
	var from *string
	if len(installed) > 0 {
		oldest := slices.MinFunc(installed, func(a, b string) int {
			x, _ := triageledger.ParseVersion(a)
			y, _ := triageledger.ParseVersion(b)
			return slices.Compare(x, y)
		})
		from = &oldest
	}
	rt.Changelog.Spawn(func(ctx context.Context) {
		_, _ = rt.review(ctx, reviewBody{Auto: true, Kind: &kind, From: from, To: &to})
	})
	rt.Changelog.Spawn(func(ctx context.Context) { rt.Changelog.AutoKick(ctx, kind, text(from), to) })
}
