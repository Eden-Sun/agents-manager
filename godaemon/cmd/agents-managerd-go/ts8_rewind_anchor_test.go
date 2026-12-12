//go:build unix

package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
)

func TestTS8RewindAnchorFailuresStillProduceAResumePlan(t *testing.T) {
	for _, tc := range []struct {
		name, warning                string
		hasRow, allow, outside, file bool
		queryFails                   bool
	}{
		{name: "outside_shadow", warning: "rewind anchor not restored", hasRow: true, allow: true, outside: true, file: true},
		{name: "missing_row", allow: true},
		{name: "unreadable_row", warning: "anchor row is unreadable", allow: true, queryFails: true},
		{name: "unreadable_file", warning: "could not write the rewind point", hasRow: true, allow: true},
		{name: "allow_unwired", warning: "rewind anchor not restored", hasRow: true, file: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var repo, cfgDir, dataDir string
			c := shadowCore(t, pr1Options(t, &repo, &cfgDir, &dataDir))
			pr1Seed(t, c, repo, cfgDir)
			pr1Exec(t, c, "UPDATE runs SET state='stopped', ended_at='t', transcript_path=NULL WHERE id='pr1run'")
			root := c.shadowRoot
			if tc.outside {
				root = t.TempDir()
			}
			path := filepath.Join(root, pr1SID+".jsonl")
			const original = "{\"type\":\"cost-state\"}\n"
			if tc.file {
				if err := os.WriteFile(path, []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.hasRow {
				pr1Exec(t, c, "INSERT INTO rewind_anchors VALUES(?, 'pr1child', ?, 'leaf', ?, 't')", pr1SID, path, len(original))
			}
			transcripts := runwire.StagedTranscripts{Store: c.store}
			if tc.queryFails {
				opts := shadowOptions(t)
				conn, err := db.OpenShadowRW(opts.shadowDB, opts.dataDir)
				if err != nil {
					t.Fatal(err)
				}
				transcripts.Store, err = db.NewCoreStore(conn)
				closeErr := conn.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("create unreadable anchor store: %v, %v", err, closeErr)
				}
			}
			var calls []string
			if tc.allow {
				transcripts.Allow = func(path string) error {
					calls = append(calls, path)
					return c.transcriptWriteAllowed(path)
				}
			}
			c.lcRun.peers.StartTranscripts = func() start.Transcripts { return transcripts }
			var log bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(old) })
			plan, failure, err := c.lcRun.start.NativeResumePlan(wireCtx, db.Bot{ID: "pr1child", Kind: "claude"}, "local", false, nil)
			if err != nil || failure != nil || plan == nil || plan.SessionID != pr1SID || !slices.Equal(plan.Args, []string{"--resume", pr1SID}) {
				t.Fatalf("plan=%+v failure=%v err=%v", plan, failure, err)
			}
			if tc.warning == "" {
				if log.Len() != 0 {
					t.Fatalf("unexpected warning: %s", &log)
				}
			} else if !strings.Contains(log.String(), tc.warning) || !strings.Contains(log.String(), "session="+pr1SID) {
				t.Fatalf("want warning %q for session: %s", tc.warning, &log)
			}
			var wantCalls []string
			if tc.allow && tc.hasRow {
				wantCalls = []string{path}
			}
			if !slices.Equal(calls, wantCalls) {
				t.Fatalf("allow calls=%v, want %v", calls, wantCalls)
			}
			if tc.file {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != original {
					t.Fatalf("transcript changed: %q, %v", got, err)
				}
			}
			if tc.hasRow && pr1QueryInt(t, c, "SELECT COUNT(*) FROM rewind_anchors WHERE session_id=? AND transcript_path=?", pr1SID, path) != 1 {
				t.Fatal("anchor row changed")
			}
		})
	}
}
