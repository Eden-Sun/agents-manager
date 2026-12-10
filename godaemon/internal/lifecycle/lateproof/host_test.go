package lateproof

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type armLog []string

func (a *armLog) ArmStall(_ context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	*a = append(*a, "stall:"+string(run)+":"+string(bot)+":"+string(turn))
}

func (a *armLog) ArmProgress(_ context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	*a = append(*a, "progress:"+string(run)+":"+string(bot)+":"+string(turn))
}

const hookSeed = seed + `
INSERT INTO hook_events (id, provider, source, bot_id, received_at, body_json) VALUES
 ('h1','claude','http','b','2026-01-01T00:00:01.000Z','{"payload":{"hook_event_name":"SessionStart"}}'),
 ('h2','claude','http','b','2026-01-01T00:00:02.000Z','{"payload":{"hook_event_name":"UserPromptSubmit"}}'),
 ('h3','claude','http','b','2026-01-01T00:00:03.000Z','{"payload":{"hook_event_name":"Notification"}}'),
 ('h4','claude','http','b','2026-01-01T00:00:04.000Z','{"payload":{"hook_event_name":"PreToolUse"}}');
INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at)
  VALUES ('t2','c',NULL,'web','completed','ok','2026-01-01T00:00:00.000Z');
INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at)
  VALUES ('m1','c','t2','assistant','x','hook','2026-01-01T00:00:00.000Z');
`

type hostKit struct {
	store  *db.CoreStore
	host   *AppHost
	reader *portstest.FakeRunPaneReader
	parser *portstest.FakeCaptureParser
	turns  *portstest.FakeTurnEvents
	arms   *armLog
}

func newHostKit(t *testing.T) hostKit {
	t.Helper()
	store, _ := testdb.ShadowStore(t, hookSeed)
	k := hostKit{
		store:  store,
		reader: portstest.NewFakeRunPaneReader(),
		parser: &portstest.FakeCaptureParser{},
		turns:  portstest.NewFakeTurnEvents(portstest.NewCallLog()),
		arms:   &armLog{},
	}
	h, err := NewHost(HostDeps{Store: store, Plain: k.reader, Styled: k.reader, Files: localfs.New(), Parser: k.parser, Turns: k.turns, Watchdogs: k.arms})
	if err != nil {
		t.Fatal(err)
	}
	k.host = h
	return k
}

func TestTheHostReadsThePaneThroughTheRunReaders(t *testing.T) {
	k := newHostKit(t)
	k.reader.SetStyled("pane", "\x1b[1m❯\x1b[0m ")
	k.reader.SetPlain("pane", "visible text")
	session := "s"
	c, err := k.host.ClientFor(context.Background(), db.Run{ID: "r", BotID: "b", HerdrSession: &session})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.ReadComposer(context.Background(), "pane"); err != nil || got != "\x1b[1m❯\x1b[0m " {
		t.Fatal(got, err)
	}
	if got, err := c.ReadVisible(context.Background(), "pane", 60); err != nil || got != "visible text" {
		t.Fatal(got, err)
	}
	if _, err := c.ReadComposer(context.Background(), "other"); !errors.Is(err, ErrNothingToRead) {
		t.Fatal(err)
	}
}

func TestEvidenceCountsEchoRowsWithoutStylingAndTranscriptEntriesAfterTheOffset(t *testing.T) {
	k := newHostKit(t)
	ctx := context.Background()
	styled := "\x1b[2m❯\x1b[0m ping\r\n⏺ ok\n\x1b[2m❯\x1b[0m ping\n─────\n❯ \n─────\n"
	n, err := k.host.Evidence(ctx, "claude", delivery.Proof{Kind: delivery.ProofEchoRow}, 0, styled, "ping")
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	p := filepath.Join(t.TempDir(), "log.jsonl")
	line := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi there"}]}}` + "\n"
	if err := os.WriteFile(p, []byte(line+line), 0o600); err != nil {
		t.Fatal(err)
	}
	proof := delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogCodex, Path: p}
	if n, err := k.host.Evidence(ctx, "codex", proof, 0, "", "hi there"); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if n, err := k.host.Evidence(ctx, "codex", proof, uint64(len(line)), "", "hi there"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, err := k.host.Evidence(ctx, "codex", delivery.Proof{Kind: delivery.ProofUnverified}, 0, "❯ hi there", "hi there"); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestHookActivityIgnoresSessionStartPromptSubmitAndNotifications(t *testing.T) {
	k := newHostKit(t)
	ctx := context.Background()
	for _, c := range []struct {
		since string
		turn  ports.TurnID
		want  bool
	}{
		{"2026-01-01T00:00:04.000Z", "t1", true},
		{"2026-01-01T00:00:00.000Z", "t1", true},
		{"2026-01-01T00:00:05.000Z", "t1", false},
		{"2026-01-01T00:00:05.000Z", "t2", true},
	} {
		if got := k.host.HasHookActivity(ctx, "b", c.since, c.turn); got != c.want {
			t.Error(c.since, c.turn, got)
		}
	}
}

func TestHookActivityCountsANonJSONBodyButNotOnlyIgnoredKinds(t *testing.T) {
	store, _ := testdb.ShadowStore(t, seed+`
INSERT INTO hook_events (id, provider, source, bot_id, received_at, body_json) VALUES
 ('h5','claude','http','b','2026-01-01T00:00:00.500Z','not json'),
 ('h6','claude','http','b','2026-01-01T00:00:01.000Z','{"payload":{"hook_event_name":"x"},"note":"SessionStart"}'),
 ('h7','claude','http','b','2026-01-01T00:00:02.000Z','{"payload":{"hook_event_name":"UserPromptSubmit"}}');
`)
	ctx := context.Background()
	if !HasHookActivity(ctx, store, "b", "2026-01-01T00:00:00.000Z", "t1") {
		t.Fatal("a non-json body is not one of the ignored kinds")
	}
	if HasHookActivity(ctx, store, "b", "2026-01-01T00:00:00.800Z", "t1") {
		t.Fatal("only a sessionstart mention and a prompt submit are in the window")
	}
}

func TestTheHostForwardsBusyScreensTurnEventsAndWatchdogs(t *testing.T) {
	k := newHostKit(t)
	ctx := context.Background()
	if k.host.IsScreenBusy("idle") {
		t.Fatal("idle screen is busy")
	}
	k.parser.SetBusy(true)
	if !k.host.IsScreenBusy("idle") {
		t.Fatal("parser said busy")
	}
	k.host.EmitTurn(ctx, "t1")
	k.host.ArmStall(ctx, "r", "b", "t1")
	k.host.ArmProgress(ctx, "r", "b", "t1")
	if got := k.turns.ChangedSnapshot(); !slices.Equal(got, []ports.TurnID{"t1"}) {
		t.Fatal(got)
	}
	if !slices.Equal(*k.arms, armLog{"stall:r:b:t1", "progress:r:b:t1"}) {
		t.Fatal(*k.arms)
	}
	if !k.host.BoxEmpty("claude", "─────\n❯ \n─────", "ping") || k.host.BoxEmpty("claude", "─────\n❯ draft\n─────", "ping") {
		t.Fatal("box state")
	}
}

func TestNewHostRefusesMissingDeps(t *testing.T) {
	store, _ := testdb.ShadowStore(t, seed)
	reader := portstest.NewFakeRunPaneReader()
	var typedNil *armLog
	if _, err := NewHost(HostDeps{Store: store, Plain: reader, Styled: reader, Files: localfs.New(), Parser: &portstest.FakeCaptureParser{}, Turns: portstest.NewFakeTurnEvents(nil), Watchdogs: typedNil}); !errors.Is(err, ErrMissingHostDeps) {
		t.Fatal(err)
	}
	if _, err := NewHost(HostDeps{Store: store}); !errors.Is(err, ErrMissingHostDeps) {
		t.Fatal(err)
	}
}

func TestTheHostDrivesAWatchToPromotion(t *testing.T) {
	k := newHostKit(t)
	k.reader.SetStyled("pane", "❯ ping\n─────\n❯ \n─────")
	svc := New(Deps{Store: k.store, Clock: portstest.NewFakeClock(0), Host: k.host})
	p := NewPending("claude", "pane", delivery.Proof{Kind: delivery.ProofEchoRow}, 0, 0, "ping", "2026-01-01T00:00:00.000Z", 0)
	if got := svc.Look(context.Background(), "b", "t1", p); got != LookSubmitted {
		t.Fatal(got)
	}
}
