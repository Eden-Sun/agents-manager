//go:build unix

package promote

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

func LocateLive(ctx context.Context, pids []int64, home string, envOf func(ctx context.Context, pid int64) (map[string]string, bool)) (Located, error) {
	var found []Located
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		env, ok := envOf(ctx, pid)
		if !ok {
			continue
		}
		dir, ok := ConfigDirOf(env, home)
		if !ok {
			continue
		}
		if l, ok := LocateFromConfigDir(dir, pid); ok {
			found = AddUnique(found, l)
		}
	}
	return PickLive(found)
}

func counterpartOf(path, source string) string {
	if source == "" {
		return ""
	}
	if strings.HasSuffix(path, ".jsonl") {
		return source
	}
	return filepath.Join(filepath.Dir(source), strings.TrimSuffix(filepath.Base(source), ".jsonl"))
}

func RemoveCreated(paths []string, source string, allow func(path string) error) {
	for _, path := range paths {
		if err := allow(path); err != nil {
			slog.Warn("promote recovery may not remove a staged copy", "path", path, "error", err)
			continue
		}
		if !stillPrefixOfSource(path, counterpartOf(path, source)) {
			preserveCreated(path)
			continue
		}
		if st, err := os.Stat(path); err == nil && st.IsDir() {
			_ = os.RemoveAll(path)
		} else {
			_ = os.Remove(path)
		}
	}
}
