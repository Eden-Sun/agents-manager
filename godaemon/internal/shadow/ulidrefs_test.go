package shadow_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const refsInit = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p', '/p', 'p', '2026-12-10T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b', 'p', 'b', 'claude', 'h', '2026-12-10T00:00:00.000Z');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c', 'b', '2026-12-10T00:00:00.000Z');
`

func refsSeed(turns [2]string, replies [2]string, at [2]string) string {
	s := refsInit
	for i := range turns {
		s += fmt.Sprintf(`INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('%s', 'c', 'external', 'completed', 'ok', '%s');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES ('%s', 'c', '%s', 'assistant', '%s', 'hook', '%s');
`, turns[i], at[i], turns[i][:5]+"M"+turns[i][6:], turns[i], replies[i], at[i])
	}
	return s
}

func diffRefs(t *testing.T, exp, act string, remap bool, slack int64) shadow.DBDiffReport {
	t.Helper()
	_, initDB := testdb.Fresh(t, refsInit)
	_, expDB := testdb.Fresh(t, exp)
	_, actDB := testdb.Fresh(t, act)
	rep, err := shadow.DiffDB(context.Background(), initDB, expDB, actDB, shadow.DiffOptions{
		NormalizeNewULIDs: true, RemapULIDRefs: remap, TimestampSlackMS: slack,
		WriteTimestampWhitelist: []string{"turns.created_at", "messages.created_at"},
		NormalizedULIDs:         map[string]int{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestRemapULIDRefsPairsRowsAcrossTables(t *testing.T) {
	at := [2]string{"2026-12-10T00:00:01.000Z", "2026-12-10T00:00:02.000Z"}
	exp := refsSeed([2]string{"01M9FT0000000000000000000A", "01M9FT0000000000000000000B"}, [2]string{"first", "second"}, at)
	act := refsSeed([2]string{"01M9FT000000000000000000ZB", "01M9FT000000000000000000ZA"}, [2]string{"second", "first"}, [2]string{at[1], at[0]})
	if rep := diffRefs(t, exp, act, true, 0); rep.RowsDiff != 0 || rep.RowsMatched != 4 {
		t.Fatalf("paired rows should all match, got %+v", rep.Diffs)
	}
	if rep := diffRefs(t, exp, act, false, 0); rep.RowsDiff == 0 {
		t.Fatal("without reference pairing the swapped ULID order must show a diff")
	}
	wrong := refsSeed([2]string{"01M9FT000000000000000000ZB", "01M9FT000000000000000000ZA"}, [2]string{"second", "changed"}, [2]string{at[1], at[0]})
	if rep := diffRefs(t, exp, wrong, true, 0); rep.RowsDiff != 1 || rep.Diffs[0].Column != "content" {
		t.Fatalf("a changed reply must still be reported once, got %+v", rep.Diffs)
	}
}

func TestTimestampSlackOnlyCoversWhitelistedColumnsWithinBound(t *testing.T) {
	ids := [2]string{"01M9FT0000000000000000000A", "01M9FT0000000000000000000B"}
	replies := [2]string{"first", "second"}
	exp := refsSeed(ids, replies, [2]string{"2026-12-10T00:00:01.000Z", "2026-12-10T00:00:05.000Z"})
	near := refsSeed(ids, replies, [2]string{"2026-12-10T00:00:01.400Z", "2026-12-10T00:00:05.000Z"})
	far := refsSeed(ids, replies, [2]string{"2026-12-10T00:00:01.900Z", "2026-12-10T00:00:05.000Z"})
	if rep := diffRefs(t, exp, near, true, 500); rep.RowsDiff != 0 {
		t.Fatalf("400ms apart is inside a 500ms slack, got %+v", rep.Diffs)
	}
	if rep := diffRefs(t, exp, far, true, 500); rep.RowsDiff != 2 {
		t.Fatalf("900ms apart must differ on both rows, got %+v", rep.Diffs)
	}
	if rep := diffRefs(t, exp, near, true, 0); rep.RowsDiff != 2 {
		t.Fatalf("without slack the timestamps must differ, got %+v", rep.Diffs)
	}
}

func TestIDMapPairsWinOverContentPairing(t *testing.T) {
	at := [2]string{"2026-12-10T00:00:01.000Z", "2026-12-10T00:00:02.000Z"}
	exp := refsSeed([2]string{"01M9FT0000000000000000000A", "01M9FT0000000000000000000B"}, [2]string{"first", "second"}, at)
	act := refsSeed([2]string{"01M9FT000000000000000000ZB", "01M9FT000000000000000000ZA"}, [2]string{"second", "first"}, [2]string{at[1], at[0]})
	run := func(ids map[string]string) shadow.DBDiffReport {
		_, initDB := testdb.Fresh(t, refsInit)
		_, expDB := testdb.Fresh(t, exp)
		_, actDB := testdb.Fresh(t, act)
		rep, err := shadow.DiffDB(context.Background(), initDB, expDB, actDB, shadow.DiffOptions{
			NormalizeNewULIDs: true, RemapULIDRefs: true, ActualIDs: ids,
			WriteTimestampWhitelist: []string{"turns.created_at", "messages.created_at"},
			NormalizedULIDs:         map[string]int{},
		})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	right := map[string]string{"01M9FT000000000000000000ZA": "01M9FT0000000000000000000A", "01M9FM000000000000000000ZA": "01M9FM0000000000000000000A"}
	if rep := run(right); rep.RowsDiff != 0 {
		t.Fatalf("an IDMap pair plus content pairing for the rest should match, got %+v", rep.Diffs)
	}
	wrong := map[string]string{"01M9FT000000000000000000ZB": "01M9FT0000000000000000000A"}
	if rep := run(wrong); rep.RowsDiff == 0 {
		t.Fatal("a pair taken from HTTP responses must not be silently re-paired by content")
	}
}
