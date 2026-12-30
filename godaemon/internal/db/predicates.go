package db

import (
	"fmt"
	"strings"
)

const (
	KeepWarmCridPrefix          = "keep-warm:"
	LegacyKeepWarmCridPrefix    = "keepalive:"
	WarmCompactNotePrefix       = "主力熱壓："
	LegacyWarmCompactNotePrefix = "主力 cache 到點壓縮："
	IdleCompactNotePrefix       = "Codex 閒置壓縮："
	CodexCompactNotePrefix      = "Codex 已壓縮"
	TurnReplyOrderSQL           = "ORDER BY m.source='system', m.created_at DESC, m.rowid DESC LIMIT 1"
)

const MixedTurnInputSQL = "SELECT COUNT(*)>1 FROM messages m JOIN conversations c ON c.id=m.conversation_id JOIN bots b ON b.id=c.bot_id WHERE m.turn_id=? AND m.role='user' AND NOT (b.kind='agy' AND COALESCE(m.sent_via,'')='supplement')"

var CompactNotePrefixes = [4]string{"Claude 閒置壓縮", "Claude 自動壓縮（context 快滿）", "手動 /compact", "Claude 壓縮了對話"}

func IsKeepWarmCrid(crid string) bool {
	return strings.HasPrefix(crid, KeepWarmCridPrefix) || strings.HasPrefix(crid, LegacyKeepWarmCridPrefix)
}

const scheduledNoteLike = `'{"type":"scheduled"%'`

func UserSideSQL(alias string) string {
	return fmt.Sprintf("(%srole = 'user' OR (%srole = 'system' AND %scontent LIKE %s))", alias, alias, alias, scheduledNoteLike)
}

func UserTextSQL(alias string) string {
	return fmt.Sprintf("CASE WHEN %srole = 'system' THEN json_extract(%scontent, '$.text') ELSE %scontent END", alias, alias, alias)
}

func KeepWarmCridSQL(col string) string {
	return fmt.Sprintf("(%s LIKE '%s%%' OR %s LIKE '%s%%')", col, KeepWarmCridPrefix, col, LegacyKeepWarmCridPrefix)
}

func AnyCompactNoteSQL(col string) string {
	parts := make([]string, 0, len(CompactNotePrefixes))
	for _, p := range CompactNotePrefixes {
		parts = append(parts, fmt.Sprintf("%s LIKE '%s%%'", col, p))
	}
	return fmt.Sprintf("(%s OR %s)", WarmCompactNoteSQL(col), strings.Join(parts, " OR "))
}

func CompactNoteSQL(col string) string {
	return fmt.Sprintf("(%s OR %s LIKE '%s%%')", AnyCompactNoteSQL(col), col, CodexCompactNotePrefix)
}

func WarmCompactNoteSQL(col string) string {
	return fmt.Sprintf("(%s LIKE '%s%%' OR %s LIKE '%s%%' OR %s LIKE '%s%%')", col, WarmCompactNotePrefix, col, LegacyWarmCompactNotePrefix, col, IdleCompactNotePrefix)
}

func ManualOrWarmCompactNoteSQL(col string) string {
	return fmt.Sprintf("(%s OR %s LIKE '%s%%')", WarmCompactNoteSQL(col), col, CompactNotePrefixes[2])
}

func SystemCompactNoteSQL(col string) string {
	prefixes := []string{CompactNotePrefixes[0], CompactNotePrefixes[1], CompactNotePrefixes[3]}
	parts := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		parts = append(parts, fmt.Sprintf("%s LIKE '%s%%'", col, p))
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

func TurnReplyContentSQL(turnRef string) string {
	return fmt.Sprintf("(SELECT m.content FROM messages m WHERE m.turn_id=%s AND m.role='assistant' %s)", turnRef, TurnReplyOrderSQL)
}
