package agycopy

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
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

func CloneScript(agyDir, src, next string) string {
	d := hosts.SHQuote(agyDir)
	target := strings.TrimRight(agyDir, "/") + "/conversations/" + next + ".db"
	vacuum := hosts.SHQuote("VACUUM INTO " + sqlText(target))
	relabel := hosts.SHQuote("UPDATE trajectory_meta SET cascade_id=" + sqlText(next))
	return "set -e; D=" + d + "; S=" + src + "; N=" + next + "; command -v sqlite3 >/dev/null 2>&1 || { echo " + sqlite3Mark + "; echo " + sqlite3Mark + " >&2; exit 4; }; " +
		`[ -f "$D/conversations/$S.db" ] || { echo "no conversation $S" >&2; exit 3; }; ` +
		`trap 'rm -f "$D/conversations/$N.db"; rm -rf "$D/brain/$N"' EXIT; ` +
		`sqlite3 "$D/conversations/$S.db" ` + vacuum + "; " +
		`sqlite3 "$D/conversations/$N.db" ` + relabel + "; " +
		`if [ -d "$D/brain/$S" ]; then cp -R "$D/brain/$S" "$D/brain/$N"; fi; trap - EXIT; echo ` + cloneOK
}

func RemoveScript(agyDir string, ids []string) string {
	valid := make([]string, 0, len(ids))
	for _, id := range ids {
		if transcript.AgyValidSessionID(id) {
			valid = append(valid, id)
		}
	}
	return fmt.Sprintf("D=%s; for N in %s; do ", hosts.SHQuote(agyDir), strings.Join(valid, " ")) +
		`C="$D/conversations/$N.db"; B="$D/brain/$N"; ` +
		`if [ -L "$C" ] || [ -L "$B" ]; then continue; fi; ` +
		`rm -f "$C" "$C-wal" "$C-shm" && { [ ! -d "$B" ] || rm -rf "$B"; } && echo "` + goneMark + ` $N"; done; :`
}
