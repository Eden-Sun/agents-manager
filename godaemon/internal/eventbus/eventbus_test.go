package eventbus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var _ interface {
	Emit(context.Context, string, any) error
} = (*Bus)(nil)

type fixture struct {
	Cases []struct {
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		Payload string `json:"payload"`
		Frame   string `json:"frame"`
	} `json:"cases"`
	Ping   string `json:"ping"`
	Resync string `json:"resync"`
}

func TestFramesMatchTheRustFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/ws_frames.json")
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	bus := NewBus()
	sink := &Sink{Bus: bus}
	sub := bus.Subscribe()
	defer sub.Close()
	for _, c := range f.Cases {
		if _, err := sink.Emit(context.Background(), ports.EventEnvelope{Kind: c.Kind, PayloadJSON: c.Payload}); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		ev, _, err := sub.Poll()
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if got := string(ev.DecoratedWire(nil)); got != c.Frame {
			t.Errorf("%s\n got %s\nwant %s", c.Name, got, c.Frame)
		}
	}
	if len(f.Cases) == 0 || string(PingFrame()) != f.Ping || string(ResyncFrame(bus.CurrentSeq())) != f.Resync {
		t.Fatalf("control frames: %s %s", PingFrame(), ResyncFrame(bus.CurrentSeq()))
	}
}

func TestKindsMatchRustEmitSites(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	dirs, err := filepath.Glob(filepath.Join(root, "crates", "*", "src"))
	if err != nil {
		t.Fatal(err)
	}
	dirs = append(dirs, filepath.Join(root, "daemon", "src"))
	call := regexp.MustCompile(`\b(?:emit|emit_lifecycle_event|emit_object)\(\s*(?:[^"(),]*(?:\([^()]*\))?,\s*)?"([a-z][a-z0-9_]*)"`)
	var all strings.Builder
	emitted := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".rs") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			all.Write(raw)
			if strings.Contains(path, "test") {
				return nil
			}
			body, _, _ := strings.Cut(string(raw), "\n#[cfg(test)]\nmod ")
			for _, m := range call.FindAllStringSubmatch(body, -1) {
				emitted[m[1]] = path
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for kind, path := range emitted {
		if !slices.Contains(Kinds, kind) {
			t.Errorf("Rust emits %q (%s) but eventbus.Kinds lacks it", kind, path)
		}
	}
	source := all.String()
	for _, kind := range Kinds {
		if !strings.Contains(source, `"`+kind+`"`) {
			t.Errorf("eventbus.Kinds has %q which no Rust source mentions", kind)
		}
	}
}

func TestScrubKeepsUsageCountersAndNameKeys(t *testing.T) {
	for _, key := range []string{"input_tokens", "recache_tokens_if_cold", "context_used_tokens", "turn_output_tokens", "cached_tokens_5m"} {
		if isCredentialKey(key) {
			t.Errorf("%s is a usage counter", key)
		}
	}
	for _, key := range []string{"hook_token", "AM_BOT_TOKEN", "client_secret", "service_tokens", "secret_input_tokens", "token_value"} {
		if !isCredentialKey(key) {
			t.Errorf("%s is a credential", key)
		}
	}
	bus := NewBus()
	sub := bus.Subscribe()
	defer sub.Close()
	payload := map[string]any{"hosts": map[string]any{"secret-lab": map[string]any{"access_token": "SECRET"}}, "other": []any{map[string]any{"ui_token": "SECRET"}}}
	if err := bus.Emit(context.Background(), KindHostChanged, payload); err != nil {
		t.Fatal(err)
	}
	ev, _, _ := sub.Poll()
	backlog, _ := bus.Backlog(0)
	want := `{"hosts":{"secret-lab":{}},"other":[{}]}`
	if string(ev.Data()) != want || string(backlog[0].Data()) != want {
		t.Fatalf("%s / %s", ev.Data(), backlog[0].Data())
	}
	if _, ok := payload["hosts"].(map[string]any)["secret-lab"].(map[string]any)["access_token"]; !ok {
		t.Fatal("scrub must not mutate the caller's payload")
	}
}

func TestConcurrentEmitsKeepSeqOrderForEverySubscriber(t *testing.T) {
	bus := NewBus()
	const events, readers = 200, 8
	var read sync.WaitGroup
	for range readers {
		sub := bus.Subscribe()
		read.Add(1)
		go func() {
			defer read.Done()
			defer sub.Close()
			for want := uint64(1); want <= events; want++ {
				ev, err := sub.Recv(context.Background())
				if err != nil || ev.Seq != want {
					t.Errorf("got seq %d err %v, want %d", ev.Seq, err, want)
					return
				}
			}
		}()
	}
	var write sync.WaitGroup
	for i := range events {
		write.Add(1)
		go func() {
			defer write.Done()
			_ = bus.Emit(context.Background(), "test_event", map[string]any{"i": i})
		}()
	}
	write.Wait()
	read.Wait()
	backlog, ok := bus.Backlog(0)
	if !ok || len(backlog) != events || bus.CurrentSeq() != events || bus.Listeners() != 0 {
		t.Fatalf("ok=%v len=%d seq=%d listeners=%d", ok, len(backlog), bus.CurrentSeq(), bus.Listeners())
	}
	for i, e := range backlog {
		if e.Seq != uint64(i+1) {
			t.Fatalf("ring order broke at %d: %d", i, e.Seq)
		}
	}
}

func TestSlowReceiverLagsThenResumesAtTheOldestKept(t *testing.T) {
	bus := NewBus()
	slow := bus.Subscribe()
	defer slow.Close()
	for range Capacity + 5 {
		_ = bus.Emit(context.Background(), KindTurnProgress, nil)
	}
	_, _, err := slow.Poll()
	var lagged *LaggedError
	if !errors.As(err, &lagged) || lagged.Missed != 5 {
		t.Fatalf("err = %v", err)
	}
	for want := uint64(6); want <= Capacity+5; want++ {
		ev, _, err := slow.Poll()
		if err != nil || ev.Seq != want {
			t.Fatalf("seq %d err %v want %d", ev.Seq, err, want)
		}
	}
	if _, _, err := slow.Poll(); !errors.Is(err, ErrEmpty) {
		t.Fatalf("err = %v", err)
	}
}

func TestBacklogBoundsAndEphemeralKinds(t *testing.T) {
	bus := NewBus()
	if got, ok := bus.Backlog(0); !ok || len(got) != 0 {
		t.Fatal("fresh bus has an empty backlog")
	}
	if _, ok := bus.Backlog(1); ok {
		t.Fatal("a seq from the future needs a resync")
	}
	ctx := context.Background()
	_ = bus.Emit(ctx, KindMessageAdded, nil)
	for range 240 {
		_ = bus.Emit(ctx, KindTurnProgress, nil)
	}
	_ = bus.Emit(ctx, KindTurnUpdated, nil)
	got, ok := bus.Backlog(1)
	if !ok || len(got) != 1 || got[0].Kind != KindTurnUpdated {
		t.Fatalf("ok=%v got=%v", ok, got)
	}
	for range RingSize {
		_ = bus.Emit(ctx, KindBotChanged, nil)
	}
	oldest := bus.CurrentSeq() - RingSize + 1
	if _, ok := bus.Backlog(oldest - 2); ok {
		t.Fatal("a gap before the oldest entry needs a resync")
	}
	if got, ok := bus.Backlog(oldest - 1); !ok || len(got) != RingSize {
		t.Fatalf("ok=%v len=%d", ok, len(got))
	}
}

func TestSinkRejectsBadPayloadsAndUnwiredProjections(t *testing.T) {
	sink := &Sink{Bus: NewBus()}
	for _, payload := range []string{"", "[1]", "null", "{} {}"} {
		if _, err := sink.Emit(context.Background(), ports.EventEnvelope{Kind: "x", PayloadJSON: payload}); err == nil {
			t.Errorf("%q accepted", payload)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := sink.Emit(ctx, ports.EventEnvelope{Kind: "x", PayloadJSON: "{}"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if sink.CurrentSeq() != 0 || sink.BotStatusChanged(context.Background(), "b") == nil || (&Turns{}).TurnChanged(context.Background(), "t") == nil {
		t.Fatal("rejected emits take no seq and unwired projections must fail")
	}
}

func TestTurnsPublishReadsTheRow(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"CREATE TABLE conversations(id TEXT, bot_id TEXT)",
		"CREATE TABLE turns(id TEXT, conversation_id TEXT, run_id TEXT, status TEXT, delivery TEXT, created_at TEXT)",
		"INSERT INTO conversations VALUES('c','b1')",
		"INSERT INTO turns VALUES('t1','c','r','failed','ok','2'),('t2','c','r','completed','ok','2'),('t0','c','r','queued','ok','1')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	turns := &Turns{Bus: NewTurnBus(), DB: db}
	sub := turns.Bus.Subscribe()
	defer sub.Close()
	ctx := context.Background()
	t0, missing := "t0", "nope"
	for _, ev := range []ports.TurnEvent{
		{Kind: ports.TurnEventCompleted, RunID: "r"},
		{Kind: ports.TurnEventDeliveryChanged, TurnID: &t0, State: "unconfirmed"},
		{Kind: ports.TurnEventCompleted, TurnID: &missing},
		{Kind: ports.TurnEventCompleted, RunID: "no-run"},
	} {
		if err := turns.Publish(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	want := []TurnEvent{
		{BotID: "b1", TurnID: "t2", Status: "completed", Delivery: "ok"},
		{BotID: "b1", TurnID: "t0", Status: "queued", Delivery: "unconfirmed"},
	}
	for _, w := range want {
		got, _, err := sub.Poll()
		if err != nil || got != w {
			t.Fatalf("got %+v err %v want %+v", got, err, w)
		}
	}
	if _, _, err := sub.Poll(); !errors.Is(err, ErrEmpty) {
		t.Fatal("missing rows publish nothing")
	}
	if !want[0].IsDone() || want[1].IsDone() {
		t.Fatal("queued is not done")
	}
	if turns.Publish(ctx, ports.TurnEvent{Kind: ports.TurnEventDeliveryChanged}) == nil {
		t.Fatal("delivery change without a turn id")
	}
}

func retained(b *Bus) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, s := range b.live.buf {
		if s.v.data != nil {
			n++
		}
	}
	return n
}

func TestBroadcastSlotsAreFreedOnceEveryReceiverIsDone(t *testing.T) {
	bus := NewBus()
	emit := func(n int) {
		for range n {
			_ = bus.Emit(context.Background(), KindBotChanged, nil)
		}
	}
	read := func(r *Receiver[WsEvent], n int) {
		for range n {
			if _, _, err := r.Poll(); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := func(n int) {
		t.Helper()
		if got := retained(bus); got != n {
			t.Fatalf("retained %d slots, want %d", got, n)
		}
	}
	fast, slow := bus.Subscribe(), bus.Subscribe()
	emit(3)
	late := bus.Subscribe()
	read(fast, 3)
	want(3)
	read(slow, 2)
	want(1)
	read(slow, 1)
	want(0)
	emit(2)
	read(fast, 2)
	read(slow, 2)
	want(2)
	late.Close()
	late.Close()
	want(0)

	emit(Capacity + 7)
	for _, r := range []*Receiver[WsEvent]{fast, slow} {
		var lagged *LaggedError
		if _, _, err := r.Poll(); !errors.As(err, &lagged) {
			t.Fatal(err)
		}
	}
	read(fast, Capacity)
	want(Capacity)
	slow.Close()
	want(0)
	emit(Capacity + 1)
	fast.Close()
	want(0)
}
