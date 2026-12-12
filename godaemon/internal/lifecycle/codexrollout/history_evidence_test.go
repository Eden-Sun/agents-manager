package codexrollout

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type s11Host struct {
	enabled bool
	source  HistorySource
}

func (h s11Host) Enabled(context.Context) bool                     { return h.enabled }
func (h s11Host) Source() HistorySource                            { return h.source }
func (h s11Host) BotHost(context.Context, string) (string, bool)   { return localHost, true }
func (h s11Host) CodexHome(context.Context, db.Bot) (string, bool) { return "/fake/codex", true }
func (h s11Host) CodexProgram(context.Context) string              { return "codex" }

func s11Bot() db.Bot { return db.Bot{ID: "bot-1", Kind: "codex"} }

func s11Run() db.Run {
	thread := "thread-1"
	return db.Run{ID: "run-1", NativeSessionID: &thread}
}

func s11Source(spawner *portstest.FakeStdioSpawner) *AppServerSource {
	return &AppServerSource{Spawner: spawner, ClientVersion: "0.1.0", CallTimeout: 20 * time.Millisecond}
}

func s11Spawns(log *portstest.CallLog) int {
	n := 0
	for _, e := range log.Snapshot() {
		if e.Port == "stdio" && e.Method == "spawn" {
			n++
		}
	}
	return n
}

func s11Entry(t *testing.T, host CodexHistoryHost, call string) bool {
	t.Helper()
	ctx := context.Background()
	switch call {
	case "mark":
		_, ok := MarkBaseline(ctx, host, s11Bot(), s11Run())
		return ok
	case "reply":
		_, ok := ExactReply(ctx, host, s11Bot(), s11Run(), []string{"跑測試"})
		return ok
	case "interrupt":
		return InterruptedAfter(ctx, host, s11Bot(), s11Run(), []string{"跑測試"})
	case "landed":
		var conn HistoryConn
		return PromptLanded(ctx, host, Mark{Binding: bind(localHost, nil, "thread-1")}, &conn, "跑測試")
	}
	t.Fatalf("unknown call %q", call)
	return false
}

var s11Calls = []string{"mark", "reply", "interrupt", "landed"}

func TestAnAppServerThatDoesNotStartIsNoEvidenceForEveryReadAndTriesOnce(t *testing.T) {
	log := portstest.NewCallLog()
	spawner := portstest.NewFakeStdioSpawner(log)
	for range s11Calls {
		spawner.Script(portstest.StdioScript{SpawnErr: newHistoryErr(HistoryErrUnavailable, "not found")})
	}
	host := s11Host{enabled: true, source: s11Source(spawner)}
	for _, call := range s11Calls {
		if s11Entry(t, host, call) {
			t.Fatalf("%s: a spawn that failed must not count as evidence", call)
		}
	}
	if got := s11Spawns(log); got != len(s11Calls) {
		t.Fatalf("spawn attempts = %d, want one per read (%d)", got, len(s11Calls))
	}
	if len(spawner.Processes()) != 0 {
		t.Fatal("no process exists to be closed when the spawn failed")
	}
}

func TestAnAppServerThatNeverAnswersTimesOutIntoNoEvidenceAndItsChildIsClosed(t *testing.T) {
	spawner := portstest.NewFakeStdioSpawner(portstest.NewCallLog())
	spawner.Script(portstest.StdioScript{})
	source := s11Source(spawner)
	_, err := source.Open(context.Background(), bind(localHost, nil, "thread-1"), "codex")
	var he *HistoryError
	if !errors.As(err, &he) || he.Kind != HistoryErrRPC {
		t.Fatalf("a start that never answers must fail as an RPC timeout, got %v", err)
	}
	procs := spawner.Processes()
	if len(procs) != 1 || !procs[0].Closed() {
		t.Fatalf("the child of a timed-out start must be closed, processes=%d", len(procs))
	}
}

func TestANullErrorIsAnErrorNotAReplyAndTheChildIsClosed(t *testing.T) {
	spawner := portstest.NewFakeStdioSpawner(portstest.NewCallLog())
	spawner.Script(portstest.StdioScript{Replies: [][]string{{`{"id":1,"error":null,"result":{"codexHome":"x"}}`}}})
	source := s11Source(spawner)
	_, err := source.Open(context.Background(), bind(localHost, nil, "thread-1"), "codex")
	var he *HistoryError
	if !errors.As(err, &he) || he.Kind != HistoryErrRPC {
		t.Fatalf(`"error": null must refuse the start even with a result, got %v`, err)
	}
	if procs := spawner.Processes(); len(procs) != 1 || !procs[0].Closed() {
		t.Fatal("the child of a refused start must be closed")
	}
}

func TestANonUTF8LineIsNoEvidenceAndTheChildIsClosed(t *testing.T) {
	spawner := portstest.NewFakeStdioSpawner(portstest.NewCallLog())
	spawner.Script(portstest.StdioScript{Replies: [][]string{{"\xff\xfe\x00broken"}}, Exit: true})
	source := s11Source(spawner)
	if _, err := source.Open(context.Background(), bind(localHost, nil, "thread-1"), "codex"); err == nil {
		t.Fatal("a stream that only sends bytes that are not UTF-8 must not open a conversation")
	}
	if procs := spawner.Processes(); len(procs) != 1 || !procs[0].Closed() {
		t.Fatal("the child must be closed after the unreadable stream")
	}
}

func TestAFailedReadAfterAGoodStartClosesTheChildThroughEveryReadPath(t *testing.T) {
	spawner := portstest.NewFakeStdioSpawner(portstest.NewCallLog())
	spawner.Script(portstest.StdioScript{Replies: [][]string{
		{`{"id":1,"result":{"codexHome":"x"}}`},
		nil,
		{`{"id":2,"error":{"code":-1,"message":"items unavailable"}}`},
	}})
	host := s11Host{enabled: true, source: s11Source(spawner)}
	if _, ok := MarkBaseline(context.Background(), host, s11Bot(), s11Run()); ok {
		t.Fatal("a failed items read gives no baseline")
	}
	procs := spawner.Processes()
	if len(procs) != 1 || !procs[0].Closed() {
		t.Fatalf("the child of a failed read must be closed, processes=%d", len(procs))
	}
}

func TestDisabledHistoryNeverSpawnsForAnyRead(t *testing.T) {
	log := portstest.NewCallLog()
	spawner := portstest.NewFakeStdioSpawner(log)
	host := s11Host{enabled: false, source: s11Source(spawner)}
	for _, call := range []string{"mark", "reply", "interrupt"} {
		if s11Entry(t, host, call) {
			t.Fatalf("%s: disabled history must not answer", call)
		}
	}
	if got := s11Spawns(log); got != 0 {
		t.Fatalf("disabled history spawned %d times; want 0", got)
	}
}
