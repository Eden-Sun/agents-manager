package quota

import (
	"context"
	"path/filepath"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func ReadLocalExpiry(ctx context.Context, fsys ports.LocalFS, configDir string) (int64, bool) {
	raw, err := fsys.ReadFile(ctx, filepath.Join(configDir, ".credentials.json"), 0)
	if err != nil || !utf8.Valid(raw) {
		return 0, false
	}
	return ParseRefreshTokenExpiresAt(string(raw))
}
