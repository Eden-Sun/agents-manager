//go:build !windows

package setup

import "strings"

func setLocalPanePath(env map[string]string, daemonPath, shimDir *string) {
	if shimDir != nil && daemonPath != nil {
		env["PATH"] = prependOwnShimDir(*daemonPath, *shimDir)
	}
}

func isBotShimDir(entry string) bool {
	parts := strings.Split(strings.TrimRight(entry, "/"), "/")
	n := len(parts)
	return n >= 3 && parts[n-1] == "bin" && parts[n-2] != "" && parts[n-3] == "bots"
}

func prependOwnShimDir(path, own string) string {
	trimmed := strings.TrimRight(own, "/")
	var kept []string
	for _, e := range strings.Split(path, ":") {
		if e != "" && !isBotShimDir(e) && strings.TrimRight(e, "/") != trimmed {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		return own
	}
	return own + ":" + strings.Join(kept, ":")
}
