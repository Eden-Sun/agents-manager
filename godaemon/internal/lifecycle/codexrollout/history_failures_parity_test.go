package codexrollout

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const parityInit = `{"id":1,"result":{}}`
const parityItem = `{"id":2,"result":{"data":[{"turnId":"t","item":{"type":"userMessage","id":"u","content":[{"type":"text","text":"a prompt"}]}}],"nextCursor":null}}`

func TestStructuredHistoryFailuresProvideNoDeliveryEvidenceAndCloseTheProcess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		script  portstest.StdioScript
		methods []string
		expires bool
	}{
		{"spawn_failure", portstest.StdioScript{SpawnErr: errors.New("cannot start")}, nil, false},
		{"startup_timeout", portstest.StdioScript{Replies: [][]string{nil}}, []string{"initialize"}, true},
		{"null_error", portstest.StdioScript{Replies: [][]string{{parityInit}, nil, {`{"error":null,` + parityItem[1:]}}, Exit: true}, []string{"initialize", "initialized", "thread/items/list"}, false},
		{"non_utf8", portstest.StdioScript{Replies: [][]string{{parityInit}, nil, {strings.Replace(parityItem, `"id":2`, `"id":2,"diagnostic":"`+string([]byte{0xff})+`"`, 1)}}, Exit: true}, []string{"initialize", "initialized", "thread/items/list"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				log := portstest.NewCallLog()
				spawner := portstest.NewFakeStdioSpawner(log)
				spawner.Script(tc.script)
				src := &AppServerSource{Spawner: spawner, CallTimeout: time.Second, ClientVersion: "test-version"}
				env := &fakeHistoryEnv{hook: NewHistoryHook(src)}
				home := "/fake-codex-home"
				mark := Mark{Binding: bind("local", &home, "thread-1")}
				var conn HistoryConn
				if landed := PromptLanded(t.Context(), env, mark, &conn, "a prompt"); landed || conn != nil {
					t.Fatalf("history failure must leave no delivery evidence or open connection: landed=%v, connection open=%v", landed, conn != nil)
				}
				if tc.expires && time.Since(now) != time.Second {
					t.Fatalf("startup elapsed %v, want 1s", time.Since(now))
				}
				parityCheckSpawn(t, log, env.CodexProgram(t.Context()), home)
				ps := spawner.Processes()
				if tc.methods == nil {
					if len(ps) != 0 {
						t.Fatalf("spawn failure created %d children", len(ps))
					}
					return
				}
				if len(ps) != 1 || !ps[0].Closed() {
					t.Fatalf("expected one closed child, got %+v", ps)
				}
				parityCheckRPC(t, ps[0].Written(), tc.methods)
			})
		})
	}
}

func parityCheckRPC(t *testing.T, frames, want []string) {
	t.Helper()
	var got []string
	for _, line := range frames {
		var frame struct {
			Method string
			Params map[string]any
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		got = append(got, frame.Method)
		switch frame.Method {
		case "initialize":
			info := frame.Params["clientInfo"].(map[string]any)
			if info["name"] != "agents-manager" || info["version"] != "test-version" {
				t.Fatalf("initialize = %s", line)
			}
		case "thread/items/list":
			if frame.Params["threadId"] != "thread-1" {
				t.Fatalf("items request = %s", line)
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("methods = %v, want %v", got, want)
	}
}

func parityCheckSpawn(t *testing.T, log *portstest.CallLog, program, home string) {
	t.Helper()
	calls := paritySpawns(log)
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Detail, map[string]any{"program": program, "args": []string{"app-server"}, "env": map[string]string{"CODEX_HOME": home}}) {
		t.Fatalf("spawn calls = %+v", calls)
	}
}

func TestDisabledStructuredHistoryDoesNotSpawn(t *testing.T) {
	log := portstest.NewCallLog()
	spawner := portstest.NewFakeStdioSpawner(log)
	env := &fakeHistoryEnv{hook: NewHistoryHook(&AppServerSource{Spawner: spawner}), hosts: map[string]string{"bot": "local"}}
	thread := "thread-1"
	bot, run := makeCodexBotAndRun("p", &thread, "")
	bot.ID = "bot"
	run.BotID = bot.ID
	if mark, ok := MarkBaseline(context.Background(), env, bot, run); ok || mark != nil || len(paritySpawns(log)) != 0 {
		t.Fatalf("off: mark=%+v, ok=%v, calls=%v", mark, ok, paritySpawns(log))
	}
}

func paritySpawns(log *portstest.CallLog) []portstest.CallEntry {
	return slices.DeleteFunc(log.Snapshot(), func(c portstest.CallEntry) bool { return c.Port != "stdio" || c.Method != "spawn" })
}
