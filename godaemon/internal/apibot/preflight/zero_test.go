package preflight

import (
	"context"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func secretBytes(t *testing.T, s *runner.Secret) (length int, nonZero bool) {
	t.Helper()
	b := reflect.ValueOf(s).Elem().FieldByName("b")
	if !b.IsValid() || b.Kind() != reflect.Slice {
		t.Fatal("runner.Secret no longer keeps its bytes in field b")
	}
	for i := 0; i < b.Len(); i++ {
		if b.Index(i).Uint() != 0 {
			nonZero = true
		}
	}
	return b.Len(), nonZero
}

func TestKeyReadyZeroesTheSnapshotOnEveryReturn(t *testing.T) {
	r := newRig(t)
	bot, project := enabledClaude(r, t)
	ctx := context.Background()
	var captured []*runner.Secret
	prev := snapshotKey
	snapshotKey = func(ctx context.Context, source runner.KeySource) (*runner.Secret, error) {
		s, err := prev(ctx, source)
		if s != nil {
			if n, _ := secretBytes(t, s); n == 0 {
				t.Fatal("the snapshot under test must start non-empty")
			}
			captured = append(captured, s)
		}
		return s, err
	}
	t.Cleanup(func() { snapshotKey = prev })
	for _, tc := range []struct {
		name, body, reason string
	}{
		{"blank key is refused", "  \n", reasonKeyUnavailable},
		{"usable key passes", " " + testKey + "\n", ""},
	} {
		captured = nil
		pre, err := New(Deps{
			Config:  func(context.Context) (config.Config, error) { return r.cfg, nil },
			ReadKey: func(context.Context, string) (string, error) { return tc.body, nil },
			Files:   localfs.New(),
			Hosts:   r.hosts,
			Sandbox: r.sandbox,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := pre.KeyReady(ctx, bot, project, runtime.StartLimits{}); got != tc.reason {
			t.Fatalf("%s: reason = %q, want %q", tc.name, got, tc.reason)
		}
		if len(captured) != 1 {
			t.Fatalf("%s: snapshots taken = %d, want 1", tc.name, len(captured))
		}
		if n, nonZero := secretBytes(t, captured[0]); n != 0 || nonZero {
			t.Fatalf("%s: the key snapshot outlives KeyReady (len=%d nonZero=%v)", tc.name, n, nonZero)
		}
	}
}
