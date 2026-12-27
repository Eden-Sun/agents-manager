package transcript

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type AgyTurn struct {
	StepIndex uint64
	Prompt    string
	Reply     *string
	Closed    bool
}

func AgyValidSessionID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func AgyAnnotationsArchived(pbtxt string) bool {
	for _, line := range strings.Split(pbtxt, "\n") {
		t := strings.TrimSpace(line)
		if t == "archived: true" || t == "archived:true" {
			return true
		}
	}
	return false
}

func AgyConversationFromLink(link string) (string, bool) {
	const marker = "/antigravity-cli/conversations/"
	i := strings.LastIndex(link, marker)
	if i < 0 {
		return "", false
	}
	name := link[i+len(marker):]
	for _, suf := range []string{".db", ".db-wal", ".db-shm"} {
		if id, ok := strings.CutSuffix(name, suf); ok {
			return id, AgyValidSessionID(id)
		}
	}
	return "", false
}

func AgyTranscriptPath(home, conversationID string) string {
	return path.Join(home, ".gemini", "antigravity-cli", "brain", conversationID, ".system_generated", "logs", "transcript_full.jsonl")
}

func AgyPathOf(home, recorded, conversationID string, local bool) string {
	if local && recorded != "" && strings.HasSuffix(recorded, "/transcript_full.jsonl") && slices.Contains(strings.Split(recorded, "/"), conversationID) {
		return recorded
	}
	return AgyTranscriptPath(home, conversationID)
}

func AgyPickConversation(open []string, known *string, taken map[string]bool, mtime func(string) (time.Time, bool)) (string, bool) {
	if known != nil && slices.Contains(open, *known) {
		return *known, true
	}
	best, bestAt, found := "", time.Time{}, false
	for _, c := range open {
		if taken[c] {
			continue
		}
		at, ok := mtime(c)
		if !ok {
			continue
		}
		if !found || at.After(bestAt) || (at.Equal(bestAt) && c > best) {
			best, bestAt, found = c, at, true
		}
	}
	return best, found
}

func ParseLsofConversations(out string) []string {
	var ids []string
	for _, l := range lines(out) {
		if !strings.HasPrefix(l, "n") {
			continue
		}
		id, ok := AgyConversationFromLink(l[1:])
		if ok && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func ParseMtimes(out string) map[string]time.Time {
	m := map[string]time.Time{}
	for _, l := range lines(out) {
		id, secs, ok := strings.Cut(strings.TrimSpace(l), " ")
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSpace(secs), 10, 64)
		if err != nil {
			continue
		}
		m[id] = time.Unix(int64(n), 0)
	}
	return m
}

const agyLsofTimeout = 10 * time.Second

func agyLsofOpenConversations(ctx context.Context, site Site, pids []int32) ([]string, error) {
	if len(pids) == 0 {
		return nil, nil
	}
	parts := make([]string, 0, len(pids))
	for _, p := range pids {
		if p > 0 {
			parts = append(parts, strconv.FormatInt(int64(p), 10))
		}
	}
	if len(parts) == 0 {
		return nil, nil
	}
	bctx, cancel := context.WithTimeout(ctx, agyLsofTimeout)
	defer cancel()
	pidArg := strings.Join(parts, ",")
	if site.Exec != nil {
		out, err := site.Shell(bctx, "lsof -nP -Fn -p "+pidArg+" 2>/dev/null; :")
		if err != nil {
			return nil, err
		}
		return ParseLsofConversations(out), nil
	}
	lsofBin := "lsof"
	if _, err := exec.LookPath(lsofBin); err != nil {
		lsofBin = "/usr/sbin/lsof"
	}
	cmd := exec.CommandContext(bctx, lsofBin, "-nP", "-Fn", "-p", pidArg)
	out, err := cmd.Output()
	if bctx.Err() != nil {
		return nil, bctx.Err()
	}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return nil, err
		}
	}
	return ParseLsofConversations(string(out)), nil
}

func AgyOpenConversations(ctx context.Context, site Site, pids []int32) ([]string, error) {
	if site.IsLocal() && runtime.GOOS == "linux" {
		var out []string
		for _, pid := range pids {
			fdDir := fmt.Sprintf("/proc/%d/fd", pid)
			entries, err := site.Files.ReadDir(ctx, fdDir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				target, err := site.Files.Readlink(ctx, path.Join(fdDir, e.Name()))
				if err != nil {
					continue
				}
				if id, ok := AgyConversationFromLink(target); ok && !slices.Contains(out, id) {
					out = append(out, id)
				}
			}
		}
		return out, nil
	}
	return agyLsofOpenConversations(ctx, site, pids)
}

func AgyMtimes(ctx context.Context, site Site, home, recorded string, ids []string) map[string]time.Time {
	out := map[string]time.Time{}
	if site.IsLocal() {
		for _, id := range ids {
			info, err := site.Files.Stat(ctx, AgyPathOf(home, recorded, id, true))
			if err == nil {
				out[id] = info.ModTime()
			}
		}
		return out
	}
	var script strings.Builder
	for _, id := range ids {
		if !AgyValidSessionID(id) {
			continue
		}
		f := hosts.SHQuote(AgyPathOf(home, "", id, false))
		fmt.Fprintf(&script, "if [ -f %s ] && [ ! -L %s ]; then printf '%%s %%s\\n' '%s' \"$(date -r %s +%%s)\"; fi; ", f, f, id, f)
	}
	if script.Len() == 0 {
		return out
	}
	res, err := site.Shell(ctx, script.String()+":")
	if err != nil {
		return out
	}
	return ParseMtimes(res)
}

func ParseAgyTurns(jsonl string) []AgyTurn {
	type cur struct {
		turn        AgyTurn
		replyIsLast bool
	}
	var done []AgyTurn
	var c *cur
	finish := func(c *cur, byNext bool) {
		t := c.turn
		t.Closed = byNext || (t.Reply != nil && c.replyIsLast)
		done = append(done, t)
	}
	for _, line := range lines(jsonl) {
		v, err := serdejson.DecodeAny(line)
		if err != nil {
			continue
		}
		if prompt, ok := agy.UserText(line); ok {
			if c != nil {
				finish(c, true)
				c = nil
			}
			m, _ := v.(map[string]any)
			idx, ok := asU64(m["step_index"])
			if !ok {
				idx = uint64(len(done))
			}
			c = &cur{turn: AgyTurn{StepIndex: idx, Prompt: prompt}}
			continue
		}
		if c == nil {
			continue
		}
		m, _ := v.(map[string]any)
		status, isStr := m["status"].(string)
		finished := !isStr || strings.EqualFold(status, "DONE")
		if text, ok := agy.AssistantText(line); ok && finished {
			c.turn.Reply = &text
			c.replyIsLast = true
		} else {
			c.replyIsLast = false
		}
	}
	if c != nil {
		finish(c, false)
	}
	return done
}
