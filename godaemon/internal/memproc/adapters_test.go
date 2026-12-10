package memproc

import (
	"context"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type statusSource struct {
	names []string
	conn  map[string]bool
}

func (s statusSource) HostNames(context.Context) []string { return s.names }
func (s statusSource) Connected(n string) (bool, bool) {
	c, ok := s.conn[n]
	return c, ok
}

func TestTheHostListIsLocalFirstThenByNameAndKeepsDisconnectedHosts(t *testing.T) {
	got := HostList{statusSource{
		names: []string{"zeta", "local", "m4p", "gone"},
		conn:  map[string]bool{"zeta": false, "local": true, "m4p": true},
	}}.Hosts(context.Background())
	want := []HostEntry{{"local", true}, {"m4p", true}, {"zeta", false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("local 優先、其餘依名稱；離線的留著（報錯而不是消失）", got)
	}
}

const botsSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1','p1','alpha','claude','h1','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('b2','p1','beta','codex','h2','t','t2');
`

func TestBotRefsComeFromTheBotsTableAndMarkDeletedBots(t *testing.T) {
	store, _ := testdb.ShadowStore(t, botsSeed)
	d := DBBots{DB: store}
	ctx := context.Background()
	ref, ok, err := d.BotRef(ctx, "b1")
	if err != nil || !ok || ref != (BotRef{Name: "alpha", ProjectID: "p1"}) {
		t.Fatal(ref, ok, err)
	}
	ref, ok, err = d.BotRef(ctx, "b2")
	if err != nil || !ok || !ref.Deleted || ref.Name != "beta" {
		t.Fatal("已刪除的 bot：照顯示但標 deleted", ref, ok, err)
	}
	if _, ok, err := d.BotRef(ctx, "nope"); ok || err != nil {
		t.Fatal("沒有這顆", ok, err)
	}
}

func TestTheMemstatLoopSamplesAtOnceEmitsAndStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	emitted := make(chan MemSnapshot, 4)
	svc := &Service{Hosts: HostList{statusSource{}}, Emit: func(_ context.Context, s MemSnapshot) { emitted <- s }}
	done := make(chan struct{})
	go func() { NewMemstatLoop(svc).Run(ctx); close(done) }()
	snap := <-emitted
	if snap.Hosts == nil || MemstatLoopName != "memstat" || SampleEvery.Seconds() != 15 {
		t.Fatal(snap)
	}
	cancel()
	<-done
}
