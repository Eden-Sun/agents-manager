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
	BatchBytes    = 512 << 10
	MaxSpoolLine  = 8 * 1024 * 1024
)

type Drained struct {
	Lines      []string
	More       bool
	Status     *string
	StuckBytes *int64
}

func ParseDrainOutput(output string) Drained {
	var out Drained
	all := lines(output)
	for i, line := range all {
		l := strings.TrimSpace(line)
		if l == "AM_MORE" {
			out.More = true
			continue
		}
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

func SpoolLineLogContext(line string) string {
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
	return "umask 077\nd=" + dir + "\n" + `
export LC_ALL=C
f="$d/hook-spool.jsonl"
rd="$d/hook-spool.replaying"
sd="$d/hook-spool.d"
mkdir -p "$rd" || exit 1
if [ ! -f "$f.replaying" ]; then rm -f "$f.offset" || exit 1; fi
am_fold() {
  [ -f "$f.claim" ] || return 0
  if [ ! -e "$f.replaying" ]; then chmod 600 "$f.claim" && mv "$f.claim" "$f.replaying"; return; fi
  if [ -s "$f.replaying" ] && [ -n "$(tail -c 1 "$f.replaying")" ]; then printf '\n' >> "$f.replaying" || return 1; fi
  cat "$f.claim" >> "$f.replaying" && rm -f "$f.claim"
}
am_fold
if [ -f "$f" ] && [ ! -f "$f.claim" ]; then mv "$f" "$f.claim" && am_fold; fi
if [ -d "$sd" ]; then find "$sd" -type f -name '.tmp.*' -mtime +0 -exec rm -f {} \; 2>/dev/null; fi
limit=` + strconv.Itoa(BatchBytes) + `
more=0
used=0
rm -f "$f.next" || exit 1
if [ -f "$f.replaying" ]; then
  offset=0
  if [ -f "$f.offset" ]; then read -r offset < "$f.offset" || exit 1; fi
  case "$offset" in ''|*[!0-9]*) exit 1;; esac
  size=$(wc -c < "$f.replaying") || exit 1
  tail -c "+$((offset+1))" "$f.replaying" | awk -v max="$limit" '
    NR > 1 && (n+length($0)+1 > max || NR > 128) {exit}
    {print; n+=length($0)+1}
  ' > "$f.batch" || exit 1
  used=$(wc -c < "$f.batch") || exit 1
  next=$((offset+used))
  if [ "$next" -lt "$size" ]; then
    [ "$used" -gt 0 ] || exit 1
    more=1
  fi
  printf '%s\n' "$next" > "$f.next" || exit 1
else
  : > "$f.batch" || exit 1
fi
count=0
invalid=
: > "$f.files" || exit 1
for g in "$rd"/*.json "$sd"/*.json; do
  [ -f "$g" ] || continue
  if [ "$more" = 1 ] || [ "$count" -ge 32 ]; then more=1; break; fi
  name=${g##*/}
  case "$name" in
    *[!a-zA-Z0-9_.-]*)
      if [ -z "$invalid" ]; then invalid=$(wc -c < "$g") || invalid=-1; fi
      continue;;
  esac
  bytes=$(wc -c < "$g") || exit 1
  if [ "$used" -gt 0 ] && [ $((used+bytes+1)) -gt "$limit" ]; then more=1; break; fi
  dest="$rd/$name"
  if [ "$g" != "$dest" ]; then
    if [ -f "$dest" ]; then more=1; break; fi
    mv "$g" "$dest" || exit 1
  fi
  cat "$dest" >> "$f.batch" && printf '\n' >> "$f.batch" || exit 1
  printf '%s\n' "$name" >> "$f.files" || exit 1
  used=$((used+bytes+1))
  count=$((count+1))
done
if [ -n "$invalid" ]; then printf 'AM_FOLD_STUCK %s\n' "$invalid" >> "$f.batch" || exit 1; fi
if [ -f "$f.claim" ]; then printf 'AM_FOLD_STUCK %s\n' "$(wc -c < "$f.claim" | tr -d ' ')" >> "$f.batch" || exit 1; fi
if [ "$more" = 1 ]; then printf 'AM_MORE\n' >> "$f.batch" || exit 1; fi
s="$d/hook-status.json"
if [ -f "$s" ] && [ ! -f "$s.replaying" ]; then mv "$s" "$s.replaying" || exit 1; fi
if [ -f "$s.replaying" ]; then
  printf '\n---AM-STATUS---\n' >> "$f.batch" && cat "$s.replaying" >> "$f.batch" || exit 1
fi
total=$(wc -c < "$f.batch") || exit 1
if [ "$total" -gt "$limit" ]; then printf 'AM_BYTES %s\n' "$total"; fi
head -c "$limit" "$f.batch"
`, nil
}

func BatchPartScript(botID, root string, offset int) (string, error) {
	dir, err := botsDir(botID, root)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("d=%s\ntail -c +%d \"$d/hook-spool.jsonl.batch\" | head -c %d\n", dir, offset+1, BatchBytes), nil
}

func AckScript(botID, root string) (string, error) {
	dir, err := botsDir(botID, root)
	if err != nil {
		return "", err
	}
	return "d=" + dir + "\n" + `
f="$d/hook-spool.jsonl"
if [ -f "$f.next" ]; then
  read -r next < "$f.next" || exit 1
  size=$(wc -c < "$f.replaying") || exit 1
  if [ "$next" -ge "$size" ]; then
    rm -f "$d/hook-spool.jsonl.replaying" "$f.next" "$f.offset" || exit 1
  else
    mv "$f.next" "$f.offset" || exit 1
  fi
fi
while IFS= read -r name; do
  case "$name" in */*) exit 1;; *.json) rm -f "$d/hook-spool.replaying/$name" || exit 1;; *) exit 1;; esac
done < "$f.files" || exit 1
rm -f "$f.files" "$f.batch" "$d/hook-status.json.replaying"
`, nil
}

func ScanScript(root string) string {
	return "am_pending() {\n" +
		"[ -f \"$1hook-spool.jsonl.claim\" ] && return 0\n" +
		"[ -f \"$1hook-status.json.replaying\" ] && return 0\n" +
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

func StatusBody(botID, raw, now string) (HookBody, bool) {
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

type DrainGate struct {
	last  *ports.MonoTime
	again bool
}

func (g *DrainGate) Admit(now ports.MonoTime) bool {
	if g.last != nil && time.Duration(now-*g.last) < DrainWindow {
		g.again = true
		return false
	}
	g.last, g.again = &now, false
	return true
}

func (g *DrainGate) TakeAgain() bool {
	again := g.again
	g.again = false
	return again
}

func PruneGates(gates map[string]*DrainGate, now ports.MonoTime) {
	for id, g := range gates {
		if !g.again && (g.last == nil || time.Duration(now-*g.last) >= drainGateKeep) {
			delete(gates, id)
		}
	}
}

type SpoolLine struct {
	Bytes     []byte
	Oversized bool
}

func ReadSpoolLine(r *bufio.Reader) (SpoolLine, bool, error) {
	var out SpoolLine
	seen := false
	for {
		chunk, err := r.ReadSlice('\n')
		done := bytes.HasSuffix(chunk, []byte{'\n'})
		if done {
			chunk = chunk[:len(chunk)-1]
		}
		seen = seen || done || len(chunk) > 0
		if !out.Oversized {
			if len(out.Bytes)+len(chunk) > MaxSpoolLine {
				out.Oversized, out.Bytes = true, nil
			} else {
				out.Bytes = append(out.Bytes, chunk...)
			}
		}
		switch {
		case done:
			return out, true, nil
		case errors.Is(err, io.EOF):
			return out, seen, nil
		case err != nil && !errors.Is(err, bufio.ErrBufferFull):
			return SpoolLine{}, false, err
		}
	}
}
