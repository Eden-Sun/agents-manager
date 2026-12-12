package idlesleep

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const referenceValidSleepMarkersSQL = `SELECT s.bot_id, s.slept_at, s.idle_minutes, s.native_session_id
         FROM bot_sleeps s WHERE (?1 IS NULL OR s.bot_id = ?1)
         AND NOT EXISTS (
             SELECT 1 FROM runs r WHERE r.bot_id = s.bot_id
             AND julianday(r.started_at) > julianday(s.slept_at)
             AND (r.state IN ('running', 'stopping', 'stopped') OR
                  (r.state = 'exited' AND EXISTS (
                      SELECT 1 FROM turns t WHERE t.run_id = r.id AND
                      (t.delivered_at IS NOT NULL OR t.delivery IN ('ok', 'unverified')))))
         )`

func TestTheReferenceSleepMarkerSQLStillMatchesTheRustSource(t *testing.T) {
	if !strings.Contains(rustSource(t), collapseSpace(referenceValidSleepMarkersSQL)) {
		t.Fatal("valid_sleep_markers drifted from idle_sleep.rs")
	}
}

func markerRows(t *testing.T, s *db.CoreStore, query string, bot *string) []string {
	t.Helper()
	var out []string
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, at, sid sql.NullString
			var mins int64
			if err := rows.Scan(&id, &at, &mins, &sid); err != nil {
				return err
			}
			out = append(out, fmt.Sprintf("%s|%s|%d|%s", id.String, at.String, mins, sid.String))
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func markerIDs(rows []string) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, strings.Split(r, "|")[0])
	}
	return out
}

func seedMarker(t *testing.T, s *db.CoreStore, bot, sleptAt string) {
	t.Helper()
	seedBot(t, s, bot, bot)
	execSQL(t, s, "INSERT INTO bot_sleeps (bot_id, native_session_id, idle_minutes, reason, slept_at) VALUES (?, 'sid-1', 90, 'idle', ?)", bot, sleptAt)
}

func seedRunRow(t *testing.T, s *db.CoreStore, id, bot, started, state string) {
	t.Helper()
	execSQL(t, s, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?, ?, ?, 'unknown', ?)", id, bot, state, started)
}

func seedTurnRow(t *testing.T, s *db.CoreStore, runID, bot, delivery, deliveredAt string) {
	t.Helper()
	if _, err := db.EnsureConversationID(context.Background(), s, bot); err != nil {
		t.Fatal(err)
	}
	var at any
	if deliveredAt != "" {
		at = deliveredAt
	}
	execSQL(t, s, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivered_at, created_at)
		SELECT ?, id, ?, 'web', 'completed', ?, ?, ? FROM conversations WHERE bot_id = ?`,
		"turn-"+runID, runID, delivery, at, "2026-01-01T00:00:00Z", bot)
}

func TestValidSleepMarkersMatchTheReferenceExceptDeletedBots(t *testing.T) {
	s := shadowStore(t)
	const slept = "2026-01-01T10:00:00+08:00"
	bots := []string{"none", "later", "earlier", "equal", "spaced", "delivered", "undelivered", "ok-only", "no-turn", "many-invalid", "many-valid", "bad-time", "gone", "gone-later"}
	for _, b := range bots {
		at := slept
		switch b {
		case "spaced":
			at = "2026-01-01 02:00:00"
		case "bad-time":
			at = "not-a-time"
		}
		seedMarker(t, s, b, at)
	}
	for _, b := range []string{"later", "gone-later"} {
		seedRunRow(t, s, "r-"+b, b, "2026-01-01T03:00:00Z", "running")
	}
	seedRunRow(t, s, "r-earlier", "earlier", "2026-01-01T09:59:59+08:00", "running")
	seedRunRow(t, s, "r-equal", "equal", "2026-01-01T02:00:00Z", "running")
	seedRunRow(t, s, "r-spaced", "spaced", "2026-01-01T10:00:01+08:00", "stopped")
	seedRunRow(t, s, "r-delivered", "delivered", "2026-01-01T03:00:00Z", "exited")
	seedTurnRow(t, s, "r-delivered", "delivered", "ok", "2026-01-01T03:00:05Z")
	seedRunRow(t, s, "r-undelivered", "undelivered", "2026-01-01T03:00:00Z", "exited")
	seedTurnRow(t, s, "r-undelivered", "undelivered", "failed", "")
	seedRunRow(t, s, "r-ok-only", "ok-only", "2026-01-01T03:00:00Z", "exited")
	seedTurnRow(t, s, "r-ok-only", "ok-only", "ok", "")
	seedRunRow(t, s, "r-no-turn", "no-turn", "2026-01-01T03:00:00Z", "exited")
	seedRunRow(t, s, "r-m1", "many-invalid", "2026-01-01T09:00:00+08:00", "running")
	seedRunRow(t, s, "r-m2", "many-invalid", "2026-01-01T05:00:00Z", "stopped")
	seedRunRow(t, s, "r-v1", "many-valid", "2026-01-01T01:00:00Z", "stopped")
	seedRunRow(t, s, "r-v2", "many-valid", "2026-01-01T03:00:00Z", "exited")
	seedRunRow(t, s, "r-v3", "many-valid", "2026-01-01T05:00:00Z", "starting")
	seedRunRow(t, s, "r-bad", "bad-time", "2026-01-01T03:00:00Z", "running")
	execSQL(t, s, "UPDATE bots SET deleted_at = ? WHERE id IN ('gone','gone-later')", db.Now())

	deleted := map[string]bool{"gone": true, "gone-later": true}
	wantValid := []string{"bad-time", "earlier", "equal", "many-valid", "no-turn", "none", "undelivered"}

	got := markerRows(t, s, validSleepMarkersSQL, nil)
	if ids := markerIDs(got); !slices.Equal(ids, wantValid) {
		t.Fatalf("valid markers = %v, want %v", ids, wantValid)
	}
	ref := markerRows(t, s, referenceValidSleepMarkersSQL, nil)
	var refKept []string
	for _, r := range ref {
		if !deleted[strings.Split(r, "|")[0]] {
			refKept = append(refKept, r)
		}
	}
	if !slices.Equal(got, refKept) {
		t.Fatalf("all bots differ from the reference:\n got %v\nwant %v", got, refKept)
	}
	all := AllAsleep(context.Background(), s)
	var keys []string
	for id := range all {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	if !slices.Equal(keys, wantValid) {
		t.Fatalf("AllAsleep = %v, want %v", keys, wantValid)
	}
	for _, b := range bots {
		m, err := readAsleep(context.Background(), s, b)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(wantValid, b) != (m != nil) {
			t.Fatalf("readAsleep(%s) = %v, want valid=%v", b, m, slices.Contains(wantValid, b))
		}
	}
	for _, b := range bots {
		bot := b
		g := markerRows(t, s, validSleepMarkersSQL, &bot)
		if deleted[b] {
			if len(g) != 0 {
				t.Fatalf("deleted bot %s still listed: %v", b, g)
			}
			continue
		}
		r := markerRows(t, s, referenceValidSleepMarkersSQL, &bot)
		if !slices.Equal(g, r) {
			t.Fatalf("bot %s: got %v want %v", b, g, r)
		}
	}
}

func TestSleepMarkerQueryScale(t *testing.T) {
	if os.Getenv("AM_SLEEP_SCALE") == "" {
		t.Skip("set AM_SLEEP_SCALE=1 to time the resident sleep queries on synthetic data")
	}
	s := shadowStore(t)
	ctx := context.Background()
	const bots, markers, runCount = 400, 200, 15000
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for b := 0; b < bots; b++ {
		id := fmt.Sprintf("bot-%03d", b)
		seedBot(t, s, id, id)
		if _, err := db.EnsureConversationID(ctx, s, id); err != nil {
			t.Fatal(err)
		}
		if b < markers {
			execSQL(t, s, "INSERT INTO bot_sleeps (bot_id, native_session_id, idle_minutes, reason, slept_at) VALUES (?, 'sid', 90, 'idle', ?)",
				id, base.Add(time.Duration(b%500)*time.Hour+12*time.Hour).Format("2006-01-02T15:04:05Z"))
		}
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		for i := 0; i < runCount; i++ {
			bot := fmt.Sprintf("bot-%03d", i%bots)
			runID := fmt.Sprintf("run-%05d", i)
			started := base.Add(time.Duration(i%1000) * time.Hour).Format("2006-01-02T15:04:05Z")
			state := "stopped"
			switch {
			case i < bots:
				state = "running"
			case i%5 >= 3:
				state = "exited"
			case i%5 == 2:
				state = "stopped"
			}
			if _, err := q.ExecContext(ctx, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES (?, ?, ?, 'unknown', ?)", runID, bot, state, started); err != nil {
				return err
			}
			if state == "exited" && i%2 == 0 {
				if _, err := q.ExecContext(ctx, `INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, delivered_at, created_at)
					SELECT ?, id, ?, 'web', 'completed', 'ok', ?, ? FROM conversations WHERE bot_id = ?`,
					"turn-"+runID, runID, started, started, bot); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	timed := func(name string, fn func()) {
		for pass := 1; pass <= 2; pass++ {
			start := time.Now()
			fn()
			t.Logf("%-42s pass %d  %8.1f ms", name, pass, float64(time.Since(start).Microseconds())/1000)
		}
	}
	timed("reference valid_sleep_markers (all)", func() { markerRows(t, s, referenceValidSleepMarkersSQL, nil) })
	timed("candidate valid_sleep_markers (all)", func() { markerRows(t, s, validSleepMarkersSQL, nil) })
	one := "bot-007"
	timed("reference valid_sleep_markers (one)", func() { markerRows(t, s, referenceValidSleepMarkersSQL, &one) })
	timed("candidate valid_sleep_markers (one)", func() { markerRows(t, s, validSleepMarkersSQL, &one) })
	timed("AllAsleep", func() { AllAsleep(ctx, s) })
	timed("last_activity (one bot)", func() {
		conv, err := db.EnsureConversationID(ctx, s, one)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scalar[sql.NullString](ctx, s, lastActivitySQL, conv, "2026-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	})
	timed("has_live_children (one bot)", func() {
		if _, err := hasLiveChildren(ctx, s, one); err != nil {
			t.Fatal(err)
		}
	})
	timed("has_open_assignment (one bot)", func() {
		if _, err := hasOpenAssignment(ctx, s, one); err != nil {
			t.Fatal(err)
		}
	})
	timed("supervisor_bot_ids", func() {
		if _, err := supervisorBotIDs(ctx, s); err != nil {
			t.Fatal(err)
		}
	})
	for name, q := range map[string]string{"reference": referenceValidSleepMarkersSQL, "candidate": validSleepMarkersSQL} {
		explain(t, s, name, q, nil)
	}
}

func explain(t *testing.T, s *db.CoreStore, name, query string, arg any) {
	t.Helper()
	err := s.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, arg)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				return err
			}
			t.Logf("plan %s: %s", name, detail)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
}
