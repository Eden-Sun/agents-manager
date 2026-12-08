package classify

import (
	"strings"
	"testing"
)

const compactTail = `{"type":"assistant","message":{"content":[]}}
{"type":"system","subtype":"compact_boundary","content":"Conversation compacted","compactMetadata":{"trigger":"auto","preTokens":286047,"postTokens":11362,"durationMs":37577}}
{"type":"user","isCompactSummary":true,"message":{"content":"summary"}}
{"type":"system","subtype":"informational","content":"Compacted while idle, before the prompt cache expired"}
`

func i64p(v int64) *int64 { return &v }

func decodeFixture(t *testing.T, raw string) any {
	t.Helper()
	v, ok := parseValue(raw)
	if !ok {
		t.Fatalf("fixture does not parse: %s", raw)
	}
	return v
}

func TestTheLastBoundaryAndItsIdleNoticeAreReadFromTheTranscript(t *testing.T) {
	info := FromTranscriptTail(compactTail)
	want := &CompactInfo{Trigger: "auto", Idle: true, PreTokens: i64p(286047), PostTokens: i64p(11362)}
	if info == nil || info.Trigger != want.Trigger || info.Idle != want.Idle || *info.PreTokens != *want.PreTokens || *info.PostTokens != *want.PostTokens {
		t.Fatalf("info = %+v, want %+v", info, want)
	}
	if got := NoteText(info); got != "Claude 閒置壓縮：286K tokens → 摘要 11K tokens" {
		t.Errorf("note = %q", got)
	}
	notIdle := strings.Join(strings.Split(compactTail, "\n")[:3], "\n")
	if got := NoteText(FromTranscriptTail(notIdle)); got != "Claude 自動壓縮（context 快滿）：286K tokens → 摘要 11K tokens" {
		t.Errorf("not-idle note = %q", got)
	}
	if FromTranscriptTail(`{"type":"user"}`) != nil {
		t.Error("tail without a boundary produced info")
	}
}

func TestAnIdleNoticeBeforeTheLastBoundaryDoesNotCount(t *testing.T) {
	text := compactTail + "\n" + `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"manual","preTokens":900}}`
	if got := NoteText(FromTranscriptTail(text)); got != "手動 /compact：900 tokens → 摘要" {
		t.Errorf("note = %q", got)
	}
}

func TestTheCarriedFormFromARemoteHostReadsTheSame(t *testing.T) {
	carried := Carried(decodeFixture(t, `{"agm_compact": {"trigger": "auto", "idle": true, "pre_tokens": 286047}}`))
	if got := NoteText(carried); got != "Claude 閒置壓縮：286K tokens → 摘要" {
		t.Errorf("carried note = %q", got)
	}
	if Carried(decodeFixture(t, `{}`)) != nil {
		t.Error("empty payload carried info")
	}
	if got := NoteText(nil); got != "Claude 壓縮了對話。" {
		t.Errorf("nil note = %q", got)
	}
}

func TestSyntheticCodexRolloutRequiresACurrentCompactionWithoutALaterAssistant(t *testing.T) {
	compact := `{"timestamp":"2026-10-20T11:57:14.121Z","type":"compacted","payload":{"replacement_history":[{"role":"assistant"}]}}`
	if !CodexWaitingForReply(compact, "2026-10-20T11:56:00Z") {
		t.Error("current compaction not waiting")
	}
	if CodexWaitingForReply(compact, "2026-10-20T11:58:00Z") {
		t.Error("compaction before delivery counted")
	}
	if CodexWaitingForReply(compact, "invalid") {
		t.Error("invalid delivery time counted")
	}
	for _, reply := range []string{
		`{"timestamp":"2026-10-20T11:57:15Z","type":"response_item","payload":{"type":"message","role":"assistant"}}`,
		`{"timestamp":"2026-10-20T11:57:15Z","type":"event_msg","payload":{"type":"agent_message"}}`,
	} {
		if CodexWaitingForReply(compact+"\n"+reply, "2026-10-20T11:56:00Z") {
			t.Errorf("later reply did not clear waiting: %s", reply)
		}
	}
	if CodexWaitingForReply("", "2026-10-20T11:56:00Z") {
		t.Error("empty log waiting")
	}
}

func TestOnlyAScreenOfCompactionNoticesIsNotAReply(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{"Compacted while idle, before the prompt cache expired", true},
		{"✻ Conversation compacted · ctrl+o for history\n\nCompacted while idle, before the prompt cache expired", true},
		{"我把對話 compacted 了，接著修 #12\n修好了", false},
		{"", false},
		{"Compacted\nReferenced file scripts/net-pin.sh\nRead scripts/rollback.sh (145 lines)\nReferenced file scripts/package-ota.sh", true},
		{"Referenced file a.sh", false},
		{"Compacted\n修好了，接著跑測試", false},
	} {
		if got := IsScreenNotice(c.in); got != c.want {
			t.Errorf("IsScreenNotice(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}
