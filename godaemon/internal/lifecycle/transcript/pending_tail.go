package transcript

import (
	"context"
	"path"
	"strings"
)

func fileStem(p string) string {
	name := path.Base(strings.TrimRight(normSlash(p), "/"))
	if name == "/" || name == "." || name == ".." || name == "" {
		return ""
	}
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		return name[:dot]
	}
	return name
}

func ClaudePendingTailForSession(ctx context.Context, site Site, roots []string, sid, recordedRaw string, max int64) (string, bool, error) {
	if !ValidSessionID(sid) {
		return "", false, nil
	}
	recorded := strings.TrimSpace(recordedRaw)
	stemOK := false
	if recorded != "" {
		stem := fileStem(recorded)
		stemOK = ValidSessionID(stem) && stem == sid
	}
	if len(roots) == 0 {
		return "", false, nil
	}
	if recorded != "" && stemOK && !WithinProjects(recorded, roots) {
		return "", false, nil
	}
	use := ""
	if recorded != "" && stemOK && WithinProjects(recorded, roots) {
		use = recorded
	}
	_, body, ok, err := claudeRemoteTailMax(ctx, site, roots, sid, use, max)
	return body, ok, err
}

func ClaudePendingTail(ctx context.Context, h Host, site Site, bot BotRow, run RunRow, max int64) (string, bool, error) {
	sid, ok := h.HerdrSession(ctx, run)
	if !ok || !ValidSessionID(sid) {
		return "", false, nil
	}
	roots, err := h.ClaudeRoots(ctx, bot, run)
	if err != nil {
		return "", false, err
	}
	return ClaudePendingTailForSession(ctx, site, roots, sid, derefOptional(run.TranscriptPath), max)
}
