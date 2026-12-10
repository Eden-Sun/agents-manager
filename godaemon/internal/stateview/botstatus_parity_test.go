package stateview

import (
	"bytes"
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type sharedRunSources struct {
	*fakeSources
	d botstatus.Deps
}

func (s sharedRunSources) RunValue(ctx context.Context, bot db.Bot, run *db.Run, last *cacheclock.LastTurn) (any, error) {
	return botstatus.RunValue(ctx, s.d, bot, run, last), nil
}

type noHits struct{}

func (noHits) TryLimitHitForBot(context.Context, db.Bot) (*quota.LimitHit, error) { return nil, nil }

type closedWindows struct{}

func (closedWindows) WindowOpen(string) bool { return false }
func (closedWindows) EchoOpen(string) bool   { return false }
func (closedWindows) RetainRuns([]string)    {}

func TestStateRunIsByteForByteTheBotStatusRun(t *testing.T) {
	e := newEnv(t)
	b := e.bot("p", "runner")
	e.run(b)
	e.exec("UPDATE runs SET native_session_id='s1', status_json='{\"model\":\"x\"}' WHERE bot_id=?", b)
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES ('conv-r',?,'2026-09-15T00:00:00.000Z')", b)
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, prompt_text, created_at) VALUES ('turn-r','conv-r',?,'web','completed','ok','x','2026-09-15T00:00:01.000Z')", "run-"+b)
	clock := portstest.NewFakeClock(1789000000000)
	d := botstatus.Deps{Store: e.store, Clock: clock, Counts: lcaux.NewBackgroundCounts(clock), CacheClock: cacheclock.New(closedWindows{}, clock), LimitHits: noHits{}}
	views := Views{Builder: Builder{Store: e.store, Sources: sharedRunSources{fakeSources: e.src, d: d}}, Baseline: e.src}
	st, err := views.StateJSON(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var stateRun any
	for _, bot := range botsOf(st) {
		if bot["id"] == b {
			stateRun = bot["run"]
		}
	}
	payload, found, err := botstatus.New(d).Payload(e.ctx, b)
	if err != nil || !found {
		t.Fatalf("payload: %v %v", found, err)
	}
	want, err := serdejson.Marshal(payload["run"])
	if err != nil {
		t.Fatal(err)
	}
	got, err := serdejson.Marshal(stateRun)
	if err != nil {
		t.Fatal(err)
	}
	if stateRun == nil || !bytes.Equal(got, want) {
		t.Fatalf("state run and bot_status run must be one projection:\nstate:      %s\nbot_status: %s", got, want)
	}
}
