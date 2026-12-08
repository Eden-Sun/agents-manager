package hookrecv

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	statusMarker    = "---AM-STATUS---"
	foldStuckMarker = "AM_FOLD_STUCK"
	idPattern       = "[A-Za-z0-9_-]{1,64}"

	DrainWindow   = time.Second
	DrainRetry    = 2 * time.Second
	ScanEvery     = 30 * time.Second
	drainGateKeep = 600 * time.Second
	MaxSpoolLine  = 8 * 1024 * 1024
)

type Drained struct {
	Lines      []string
	Status     *string
	StuckBytes *int64
}

func ParseDrainOutput(output string) Drained {
	var out Drained
	all := lines(output)
	for i, line := range all {
		l := strings.TrimSpace(line)
		if l == statusMarker {
			out.Status = nonEmpty(strings.TrimSpace(strings.Join(all[i+1:], "\n")))
			break
		}
		if rest, ok := strings.CutPrefix(l, foldStuckMarker); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			if err != nil {
				n = -1
			}
			out.StuckBytes = &n
			continue
		}
		if l != "" {
			out.Lines = append(out.Lines, l)
		}
	}
	return out
}

func spoolLineLogContext(line string) string {
	return fmt.Sprintf("malformed spool record: %d bytes (payload omitted)", len(line))
}

func botsDir(botID, root string) (string, error) {
	if !ports.ValidID(botID) {
		return "", ports.NewPortError(ports.PortInvalidInput, "invalid bot id `"+botID+"` (must match "+idPattern+")")
	}
	return `"$HOME/` + root + `/bots/"` + herdr.ShQuote(botID), nil
}

func ClaimScript(botID, root string) (string, error) {
	dir, err := botsDir(botID, root)
	if err != nil {
		return "", err
	}
	return "umask 077\n" +
		"d=" + dir + "\n" +
		"f=\"$d/hook-spool.jsonl\"\n" +
		"am_fold() { [ -f \"$f.claim\" ] || return 0; " +
		"if [ -s \"$f.replaying\" ] && [ -n \"$(tail -c 1 \"$f.replaying\")\" ]; then printf '\\n' >> \"$f.replaying\"; fi; " +
		"cat \"$f.claim\" >> \"$f.replaying\" && rm -f \"$f.claim\"; }\n" +
		"am_fold\n" +
		"if [ -f \"$f\" ] && [ ! -f \"$f.claim\" ]; then mv \"$f\" \"$f.claim\" && am_fold; fi\n" +
		"if [ -f \"$f.claim\" ]; then printf '" + foldStuckMarker + " %s\\n' \"$(wc -c < \"$f.claim\" | tr -d ' ')\"; fi\n" +
		"if [ -f \"$f.replaying\" ]; then cat \"$f.replaying\"; fi\n" +
		"sd=\"$d/hook-spool.d\"\n" +
		"rd=\"$d/hook-spool.replaying\"\n" +
		"mkdir -p \"$rd\" 2>/dev/null || printf '" + foldStuckMarker + " %s\\n' 0\n" +
		"if [ -d \"$sd\" ]; then\n" +
		"find \"$sd\" -type f -name '.tmp.*' -mtime +0 -exec rm -f {} \\; 2>/dev/null\n" +
		"for g in \"$sd\"/*.json; do\n" +
		"[ -f \"$g\" ] || continue\n" +
		"mv \"$g\" \"$rd/\" || printf '" + foldStuckMarker + " %s\\n' \"$(wc -c < \"$g\" | tr -d ' ')\";\n" +
		"done\n" +
		"fi\n" +
		"if [ -d \"$rd\" ]; then\n" +
		"for g in \"$rd\"/*.json; do\n" +
		"[ -f \"$g\" ] || continue\n" +
		"cat \"$g\"\n" +
		"done\n" +
		"fi\n" +
		"s=\"$d/hook-status.json\"\n" +
		"if [ -f \"$s\" ]; then printf '\\n" + statusMarker + "\\n'; cat \"$s\"; rm -f \"$s\"; fi\n", nil
}

func AckScript(botID, root string) (string, error) {
	dir, err := botsDir(botID, root)
	if err != nil {
		return "", err
	}
	return "d=" + dir + "\n" +
		"rm -f \"$d/hook-spool.jsonl.replaying\"\n" +
		"if [ -d \"$d/hook-spool.replaying\" ]; then\n" +
		"for g in \"$d/hook-spool.replaying\"/*.json; do\n" +
		"[ -f \"$g\" ] || continue\n" +
		"rm -f \"$g\"\n" +
		"done\n" +
		"fi\n", nil
}

func ScanScript(root string) string {
	return "am_pending() {\n" +
		"[ -f \"$1hook-spool.jsonl\" ] && return 0\n" +
		"[ -f \"$1hook-spool.jsonl.replaying\" ] && return 0\n" +
		"[ -f \"$1hook-status.json\" ] && return 0\n" +
		"for g in \"$1hook-spool.d\"/*.json \"$1hook-spool.replaying\"/*.json; do\n" +
		"[ -f \"$g\" ] && return 0\n" +
		"done\n" +
		"return 1\n" +
		"}\n" +
		"for d in \"$HOME/" + root + "/bots\"/*/; do\n" +
		"[ -d \"$d\" ] || continue\n" +
		"b=$(basename \"$d\")\n" +
		"if am_pending \"$d\"; then echo \"$b\"; fi\n" +
		"done\n"
}

func statusBody(botID, raw, now string) (HookBody, bool) {
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		return HookBody{}, false
	}
	payload, ok := v.(map[string]any)
	if !ok {
		return HookBody{}, false
	}
	payload["hook_event_name"] = "StatusLine"
	return HookBody{BotID: botID, Provider: "claude", Payload: payload, ReceivedAt: &now}, true
}

type drainGate struct {
	last  *ports.MonoTime
	again bool
}

func (g *drainGate) admit(now ports.MonoTime) bool {
	if g.last != nil && time.Duration(now-*g.last) < DrainWindow {
		g.again = true
		return false
	}
	g.last, g.again = &now, false
	return true
}

func (g *drainGate) takeAgain() bool {
	again := g.again
	g.again = false
	return again
}

func pruneGates(gates map[string]*drainGate, now ports.MonoTime) {
	for id, g := range gates {
		if !g.again && (g.last == nil || time.Duration(now-*g.last) >= drainGateKeep) {
			delete(gates, id)
		}
	}
}

type spoolLine struct {
	bytes     []byte
	oversized bool
}

func readSpoolLine(r *bufio.Reader) (spoolLine, bool, error) {
	var out spoolLine
	seen := false
	for {
		chunk, err := r.ReadSlice('\n')
		done := bytes.HasSuffix(chunk, []byte{'\n'})
		if done {
			chunk = chunk[:len(chunk)-1]
		}
		seen = seen || done || len(chunk) > 0
		if !out.oversized {
			if len(out.bytes)+len(chunk) > MaxSpoolLine {
				out.oversized, out.bytes = true, nil
			} else {
				out.bytes = append(out.bytes, chunk...)
			}
		}
		switch {
		case done:
			return out, true, nil
		case errors.Is(err, io.EOF):
			return out, seen, nil
		case err != nil && !errors.Is(err, bufio.ErrBufferFull):
			return spoolLine{}, false, err
		}
	}
}
