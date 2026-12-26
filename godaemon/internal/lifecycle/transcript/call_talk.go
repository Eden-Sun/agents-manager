package transcript

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const (
	callTalkMark  = "---AM-CALL-TALK---"
	callTalkRow   = `"subtype":"voice_call_talk"`
	callTalkFirst = transcriptread.MaxSinceBytes
	callTalkAgain = 256 * 1024
)

type CallTalk struct {
	Path   string
	Offset int64
	Rows   []string
	Clock  time.Time
}

func ClaudeCallTalk(ctx context.Context, site Site, roots []string, sid, recorded, path string, offset int64) (CallTalk, error) {
	if !ValidSessionID(sid) {
		return CallTalk{}, nil
	}
	if path == "" {
		var err error
		if path, err = claudeLogPath(ctx, site, roots, sid, recorded); err != nil || path == "" {
			return CallTalk{}, err
		}
		offset = 0
	}
	if site.IsLocal() {
		return localCallTalk(ctx, site, path, offset)
	}
	return remoteCallTalk(ctx, site, path, offset)
}

func claudeLogPath(ctx context.Context, site Site, roots []string, sid, recorded string) (string, error) {
	roots, recorded = normalizeRoots(roots), strings.TrimSpace(recorded)
	if transcriptread.Preserved(recorded) {
		return "", nil
	}
	if !site.IsLocal() {
		p, _, _, err := claudeRemoteTailMax(ctx, site, roots, sid, recorded, 1)
		return p, err
	}
	if recorded == "" {
		p, _, _, err := ClaudeTail(ctx, site, roots, sid, "")
		return p, err
	}
	for _, root := range localClaudeRoots(ctx, site.Files, roots) {
		if p, ok := recordedUnder(root, sid, recorded); ok && transcriptread.PathWithinRoots(ctx, site.Files, p, []string{projectsDir(root)}) {
			return p, nil
		}
	}
	return "", nil
}

func callTalkFrom(offset, size int64) int64 {
	if offset > size {
		offset = 0
	}
	return max(offset-callTalkAgain, size-callTalkFirst, 0)
}

func callTalkRows(body string) []string {
	var out []string
	for l := range strings.SplitSeq(body, "\n") {
		if strings.Contains(l, callTalkRow) {
			out = append(out, l)
		}
	}
	return out
}

func localCallTalk(ctx context.Context, site Site, path string, offset int64) (CallTalk, error) {
	h, err := site.Files.OpenRegular(ctx, path)
	if err != nil {
		return CallTalk{}, err
	}
	defer h.Close()
	st, err := h.Stat(ctx)
	if err != nil {
		return CallTalk{}, err
	}
	out := CallTalk{Path: path, Offset: st.Len}
	if offset == st.Len {
		return out, nil
	}
	from := callTalkFrom(offset, st.Len)
	body, err := h.ReadAt(ctx, from, int(st.Len-from))
	if err != nil {
		return CallTalk{}, err
	}
	out.Rows = callTalkRows(string(body))
	return out, nil
}

func remoteCallTalk(ctx context.Context, site Site, path string, offset int64) (CallTalk, error) {
	f := hosts.SHQuote(path)
	out, err := site.Shell(ctx, fmt.Sprintf(`f=%s; o=%d
if [ -f "$f" ] && [ ! -L "$f" ] && [ -n "$(find "$f" -maxdepth 0 -type f -links 1 2>/dev/null)" ]; then
s=$(($(wc -c < "$f")))
printf '%%s %%s %%s\n' %s "$s" "$(date +%%s)"
if [ "$o" -ne "$s" ]; then
[ "$o" -gt "$s" ] && o=0
o=$((o - %d)); [ "$o" -lt $((s - %d)) ] && o=$((s - %d)); [ "$o" -lt 0 ] && o=0
tail -c +$((o + 1)) "$f" | head -c $((s - o)) | LC_ALL=C grep -aF %s
fi
fi 2>/dev/null; :`, f, offset, callTalkMark, callTalkAgain, callTalkFirst, callTalkFirst, hosts.SHQuote(callTalkRow)))
	if err != nil {
		return CallTalk{}, err
	}
	_, rest, found := strings.Cut(out, callTalkMark+" ")
	if !found {
		return CallTalk{}, fmt.Errorf("the transcript on %s is not readable", site.Host)
	}
	head, body, _ := strings.Cut(rest, "\n")
	size, clock, _ := strings.Cut(head, " ")
	n, err := strconv.ParseInt(size, 10, 64)
	if err != nil {
		return CallTalk{}, fmt.Errorf("the transcript size on %s is not a number", site.Host)
	}
	got := CallTalk{Path: path, Offset: n, Rows: callTalkRows(body)}
	if secs, err := strconv.ParseInt(clock, 10, 64); err == nil {
		got.Clock = time.Unix(secs, 0)
	}
	return got, nil
}
