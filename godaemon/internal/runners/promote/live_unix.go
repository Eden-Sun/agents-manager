//go:build unix

package promote

import "context"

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
