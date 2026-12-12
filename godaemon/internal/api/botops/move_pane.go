package botops

import "context"

func movePaneToTab(ctx context.Context, rt *Runtime, q request) (map[string]any, error) {
	if err := rt.Panes.MovePaneToOwnTab(ctx, q.id); err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}
