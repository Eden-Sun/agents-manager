package codexupdate

import (
	"strconv"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const runningBanner = "openai codex (v"

func versionString(s string) (string, bool) {
	parts, ok := rstime.ParseVersion(s)
	if !ok {
		return "", false
	}
	out := make([]string, len(parts))
	for i, n := range parts {
		out[i] = strconv.FormatUint(n, 10)
	}
	return strings.Join(out, "."), true
}

func ParseRunningVersion(screen string) (string, bool) {
	for _, l := range strings.Split(screen, "\n") {
		at := strings.Index(strings.ToLower(l), runningBanner)
		if at < 0 {
			continue
		}
		rest := l[at+len(runningBanner):]
		end := 0
		for end < len(rest) && (('0' <= rest[end] && rest[end] <= '9') || rest[end] == '.') {
			end++
		}
		if v, ok := versionString(rest[:end]); ok {
			return v, true
		}
	}
	return "", false
}

var runningVersions = struct {
	sync.Mutex
	byRun map[string]string
}{byRun: map[string]string{}}

func RememberRunning(runID, screen string) (string, bool) {
	runningVersions.Lock()
	defer runningVersions.Unlock()
	if v, ok := ParseRunningVersion(screen); ok {
		runningVersions.byRun[runID] = v
		return v, true
	}
	v, ok := runningVersions.byRun[runID]
	return v, ok
}

func RetainRuns(active []string) {
	keep := make(map[string]bool, len(active))
	for _, id := range active {
		keep[id] = true
	}
	runningVersions.Lock()
	defer runningVersions.Unlock()
	for id := range runningVersions.byRun {
		if !keep[id] {
			delete(runningVersions.byRun, id)
		}
	}
}

func RunningVersionOf(runID string) (string, bool) {
	runningVersions.Lock()
	defer runningVersions.Unlock()
	v, ok := runningVersions.byRun[runID]
	return v, ok
}

func RememberCLIVersion(runID, version string) {
	runningVersions.Lock()
	defer runningVersions.Unlock()
	runningVersions.byRun[runID] = version
}

func RunningVersionOr(runID string, stored *string) (string, bool) {
	if v, ok := RunningVersionOf(runID); ok {
		return v, true
	}
	if stored == nil {
		return "", false
	}
	return versionString(*stored)
}
