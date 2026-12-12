//go:build unix

package promote

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestPR6LocateLiveSessions(t *testing.T) {
	dir := t.TempDir()
	transcripts := filepath.Join(dir, "projects", "-work")
	sessions := filepath.Join(dir, "sessions")
	for _, path := range []string{transcripts, sessions} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, sid := range []string{"one", "two"} {
		if err := os.WriteFile(filepath.Join(transcripts, sid+".jsonl"), []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []struct {
		pid, recorded int64
		sid           string
	}{{1, 1, "one"}, {2, 2, "one"}, {3, 3, "two"}, {4, 4, "two"}, {5, 6, "two"}} {
		raw := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":"/work"}`, file.recorded, file.sid)
		if err := os.WriteFile(filepath.Join(sessions, fmt.Sprintf("%d.json", file.pid)), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name  string
		pids  []int64
		calls []int64
		want  []string
	}{
		{"same_session", []int64{1, 2}, []int64{1, 2}, nil},
		{"different_sessions", []int64{1, 3}, []int64{1, 3}, []string{"one", "two"}},
		{"nonpositive_pid", []int64{0, -1, 1}, []int64{1}, nil},
		{"unreadable_environment", []int64{1, 4}, []int64{1, 4}, nil},
		{"mismatched_session_pid", []int64{1, 5}, []int64{1, 5}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []int64
			got, err := LocateLive(context.Background(), tc.pids, dir, func(_ context.Context, pid int64) (map[string]string, bool) {
				calls = append(calls, pid)
				return map[string]string{"CLAUDE_CONFIG_DIR": dir}, pid != 4
			})
			if !slices.Equal(calls, tc.calls) {
				t.Fatalf("environment reads=%v, want %v", calls, tc.calls)
			}
			if tc.want == nil {
				if err != nil || got != (Located{SessionID: "one", Src: filepath.Join(transcripts, "one.jsonl")}) {
					t.Fatalf("session=%+v err=%v", got, err)
				}
				return
			}
			var lc *ports.LcError
			if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "session_ambiguous" || !reflect.DeepEqual(lc.Body["sessions"], tc.want) {
				t.Fatalf("session=%+v err=%#v", got, err)
			}
		})
	}
}
