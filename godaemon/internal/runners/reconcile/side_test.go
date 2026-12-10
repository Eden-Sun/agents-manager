package reconcile

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/panelive"
)

func TestAnnounceIfChangedEmitsOnlyWhenThePanesOfAHostChange(t *testing.T) {
	e := newEnv(t)
	ev := newRecorder()
	s := &Side{Store: e.store, Events: ev, Live: panelive.New(nil)}
	ctx := context.Background()
	now := db.Now()
	e.exec("INSERT INTO panes (pane_id, host, kind, last_output_at, first_seen, last_seen) VALUES ('w1:p1', 'local', 'shell', ?, ?, ?)", now, now, now)
	panesChanged := func() int {
		n := 0
		for _, x := range ev.snapshot() {
			if x.kind == "panes_changed" {
				n++
			}
		}
		return n
	}
	s.AnnounceIfChanged(ctx, "local")
	if panesChanged() != 0 {
		t.Fatal("the first look only records a baseline")
	}
	s.AnnounceIfChanged(ctx, "local")
	if panesChanged() != 0 {
		t.Fatal("nothing changed, nothing announced")
	}
	e.exec("UPDATE panes SET purpose='dev server' WHERE pane_id='w1:p1'")
	s.AnnounceIfChanged(ctx, "local")
	if panesChanged() != 1 || ev.snapshot()[0].data["host"] != "local" {
		t.Fatalf("a real change is announced once with its host: %+v", ev.snapshot())
	}
	s.AnnounceIfChanged(ctx, "mac2")
	e.exec("INSERT INTO panes (pane_id, host, kind, last_output_at, first_seen, last_seen) VALUES ('w9:p1', 'mac2', 'shell', ?, ?, ?)", now, now, now)
	s.AnnounceIfChanged(ctx, "local")
	if panesChanged() != 1 {
		t.Fatal("another host's rows are not this host's change")
	}
	s.AnnounceIfChanged(ctx, "mac2")
	if panesChanged() != 2 {
		t.Fatal("each host keeps its own baseline")
	}
}

func TestSideClearsTheShellDraftAndForgetsTheLiveVerdict(t *testing.T) {
	e := newEnv(t)
	ev := newRecorder()
	live := panelive.New(nil)
	s := &Side{Store: e.store, Events: ev, Live: live}
	ctx := context.Background()
	e.exec("INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES ('shell:local/w1:p1', 'ls -la', 3, ?)", db.Now())
	live.Record("local", "w1:p1", panelive.ReadOnly)
	s.ClearShellDraft(ctx, "local", "w1:p1")
	s.ForgetLive("local", "w1:p1")
	if got := e.scalar("SELECT text || ':' || rev FROM composer_drafts WHERE key='shell:local/w1:p1'"); got != ":4" {
		t.Fatalf("the draft is a tombstone with the next rev: %v", got)
	}
	if live.FreshReadOnly("local", "w1:p1") {
		t.Fatal("the live verdict is forgotten")
	}
	_, ok := ev.find(func(x event) bool { return x.kind == "draft_updated" })
	if !ok {
		t.Fatal("draft_updated is emitted")
	}
	s.ClearShellDraft(ctx, "local", "w1:p1")
	n := 0
	for _, x := range ev.snapshot() {
		if x.kind == "draft_updated" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("clearing an already empty draft emits nothing: %d", n)
	}
}

func TestPanesFingerprintSQLMatchesTheRustSourceVerbatim(t *testing.T) {
	src := readRustSource(t, "../../../../daemon/src/panes.rs")
	if !strings.Contains(src, `"`+collapseSpace(sqlPanesFingerprint)+`"`) {
		t.Errorf("sqlPanesFingerprint is not verbatim in panes.rs")
	}
	if !strings.Contains(src, `app.emit("panes_changed", json!({"host": host}))`) {
		t.Error("the panes_changed payload drifted")
	}
}
