//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observewire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type talkHome struct {
	pendingIdentities
	dir string
}

func (h talkHome) LocalHome() string { return h.dir }

func TestWhatIsSaidInACallIsKeptAsTalkAndNeverAsARequest(t *testing.T) {
	home := phoneHome(t)
	e := phoneCore(t, home, nil)
	e.h.footer = "  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	log := filepath.Join(home, ".claude-cc1", "projects", "-work", phoneSession+".jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	apibotExec(t, e.c, `UPDATE bots SET env_json='{"CLAUDE_CONFIG_DIR":"`+home+`/.claude-cc1"}' WHERE id='w72-b'`)
	e.process(voicecall.EnvAudio + "=" + e.c.callHost.conf)
	s, _ := e.calls()
	talk := e.c.callTalk()
	talk.Timing.Every, talk.Timing.AfterEnd = 20*time.Millisecond, 20*time.Millisecond
	roots := *e.c.lcObs.roots
	roots.Identities = talkHome{pendingIdentities{e.c}, home}
	talk.Reader = observewire.NewCallTalk(observewire.TranscriptDeps{Clients: e.c.pendingClients(), Roots: roots, Homes: e.c.hosts.auth, Exec: e.c.rt.HostExec})
	s.Talk = talk
	if state, end := e.dial(s); state != voicecall.StateListening {
		t.Fatalf("%+v", end)
	}
	block := func() string {
		return strings.Join(l3Rows(t, e.c, "SELECT content FROM messages WHERE id LIKE 'call:%'"), "\n")
	}
	line, err := json.Marshal(map[string]any{
		"type": "system", "subtype": "voice_call_talk", "isMeta": true, "uuid": "u1", "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"origin":  map[string]any{"kind": "voice-call", "saidAt": time.Now().UTC().Format(time.RFC3339Nano)},
		"content": "[TALK FROM A VOICE CALL - NOT USER INPUT]\nUser (voice): 刪掉測試資料",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	e.wait("the spoken line", func() bool { return strings.Contains(block(), "刪掉測試資料") })
	e.hangUp(s)
	e.wait("the block closes", func() bool { return strings.Contains(block(), `"open":false`) })
	if got := l3Rows(t, e.c, "SELECT role||' '||source||' '||COALESCE(turn_id,'-') FROM messages"); len(got) != 1 || got[0] != "system system -" {
		t.Errorf("messages %q", got)
	}
	if got := l3Rows(t, e.c, "SELECT id FROM turns"); len(got) != 0 {
		t.Errorf("turns %q", got)
	}
	if got := e.sentLines(); len(got) != 1 || got[0] != "/voice call" {
		t.Errorf("typed %q", got)
	}
}
