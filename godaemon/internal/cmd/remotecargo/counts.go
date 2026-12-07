package remotecargo

import (
	"strconv"
	"strings"
)

const countScriptTemplate = `root=@ROOT@
a=0; w=0
for f in "$root"/.slots/*; do
  [ -f "$f" ] || continue
  flock -n "$f" true 2>/dev/null || a=$((a + 1))
done
for f in "$root"/.queue/*; do
  [ -f "$f" ] || continue
  case "$f" in *.tmp.*) continue ;; esac
  flock -n "$f" true 2>/dev/null || w=$((w + 1))
done
printf 'SLOTS\t%s\t%s\n' "$a" "$w"
`

func countScript(root string) string {
	return strings.ReplaceAll(countScriptTemplate, "@ROOT@", shQuote(root))
}

func parseCounts(stdout string) (uint64, uint64, bool) {
	for _, l := range strings.Split(stdout, "\n") {
		rest, ok := strings.CutPrefix(l, "SLOTS\t")
		if !ok {
			continue
		}
		a, w, ok := strings.Cut(rest, "\t")
		if !ok {
			return 0, 0, false
		}
		running, e1 := strconv.ParseUint(strings.TrimSpace(a), 10, 64)
		waiting, e2 := strconv.ParseUint(strings.TrimSpace(w), 10, 64)
		return running, waiting, e1 == nil && e2 == nil
	}
	return 0, 0, false
}
