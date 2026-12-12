package agycopy

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
)

const (
	SQLite3Missing = "agy_sqlite3_missing"
	cloneOK        = "AGY_CLONE_OK"
	sqlite3Mark    = "AGY_SQLITE3_MISSING"
	goneMark       = "AGY_GONE"
)

func NewConversationID() string {
	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	for i := range 6 {
		b[i] = byte(ms >> (40 - 8*i))
	}
	_, _ = rand.Read(b[6:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

//go:embed copy_files.py
var copyFilesPython string

func copyFilesScript() string {
	return `agy_copy_files() {
    command -v python3 >/dev/null 2>&1 || { echo "agy copy file operation refused: python3 unavailable" >&2; return 1; }
    python3 - "$@" <<'AGM_AGY_COPY_PY'
` + copyFilesPython + `AGM_AGY_COPY_PY
}
`
}

func CloneScript(agyDir, src, next string) string {
	d := hosts.SHQuote(agyDir)
	target := strings.TrimRight(agyDir, "/") + "/conversations/" + next + ".db"
	vacuum := hosts.SHQuote("VACUUM INTO " + sqlText(target))
	relabel := hosts.SHQuote("UPDATE trajectory_meta SET cascade_id=" + sqlText(next))
	return copyFilesScript() + "set -e; D=" + d + "; S=" + hosts.SHQuote(src) + "; N=" + hosts.SHQuote(next) +
		"; command -v sqlite3 >/dev/null 2>&1 || { echo " + sqlite3Mark + "; echo " + sqlite3Mark + " >&2; exit 4; }; " +
		`[ -f "$D/conversations/$S.db" ] || { echo "no conversation $S" >&2; exit 3; }; ` +
		`DB_OWNER=; BRAIN_OWNER=; trap 'RC=$?; if [ -n "$DB_OWNER$BRAIN_OWNER" ]; then agy_copy_files rollback "$D" "$N" "$DB_OWNER" "$BRAIN_OWNER" || :; fi; exit "$RC"' EXIT; ` +
		`DB_OWNER=$(agy_copy_files reserve-db "$D" "$N"); ` +
		`sqlite3 "$D/conversations/$S.db" ` + vacuum + "; " +
		`sqlite3 "$D/conversations/$N.db" ` + relabel + "; " +
		`if [ -d "$D/brain/$S" ]; then BRAIN_OWNER=$(agy_copy_files reserve-brain "$D" "$N"); cp -R "$D/brain/$S/." "$D/brain/$N"; fi; trap - EXIT; echo ` + cloneOK
}

func RemoveScript(agyDir string, ids []string) string {
	valid := make([]string, 0, len(ids))
	for _, id := range ids {
		if transcript.AgyValidSessionID(id) {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return ":"
	}
	return copyFilesScript() + "agy_copy_files remove " + hosts.SHQuote(agyDir) + " " + strings.Join(valid, " ")
}
