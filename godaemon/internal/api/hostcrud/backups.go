package hostcrud

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
)

func BackupListVia(run func(ctx context.Context, host, script string) (string, error)) func(ctx context.Context, host string) (map[string]any, error) {
	return func(ctx context.Context, host string) (map[string]any, error) {
		out, err := run(ctx, host, baseline.RenderBackupListSh())
		if err != nil {
			if err == ErrHostNotFound || err == ErrHostSuperseded {
				return nil, err
			}
			return nil, ErrBackupList
		}
		list, ok := baseline.ParseBackupList(out)
		if !ok {
			return nil, ErrBackupList
		}
		return map[string]any{"backups": list.Backups, "skipped": list.Skipped}, nil
	}
}
