package webpush

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type flakyReadFS struct {
	ports.LocalFS
	path  string
	allow atomic.Int32
}

func (f *flakyReadFS) ReadFile(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	if filepath.Clean(path) == f.path && f.allow.Add(-1) < 0 {
		return nil, &fs.PathError{Op: "open", Path: path, Err: syscall.EACCES}
	}
	return f.LocalFS.ReadFile(ctx, path, maxBytes)
}

func endpointsOnDisk(t *testing.T, dir string) []string {
	t.Helper()
	subs, err := readSubs(context.Background(), localfs.New(), dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(subs))
	for i, sub := range subs {
		out[i] = sub.Endpoint
	}
	return out
}

func TestVAPIDKeyIsNotReplacedWhenItCannotBeRead(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := loadOrCreateKey(ctx, localfs.New(), dir); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(vapidPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	flaky := &flakyReadFS{LocalFS: localfs.New(), path: vapidPath(dir)}
	if sk, err := loadOrCreateKey(ctx, flaky, dir); err == nil {
		t.Fatalf("unreadable vapid.json must be an error, got key %v", sk != nil)
	}
	after, err := os.ReadFile(vapidPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("vapid.json was replaced by a new key after a read error")
	}
}

func TestVAPIDKeyIsCreatedWhenMissing(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadOrCreateKey(context.Background(), localfs.New(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(vapidPath(dir)); err != nil {
		t.Fatal(err)
	}
}

func TestPruneKeepsSubscriptionsWhenTheFileCannotBeReRead(t *testing.T) {
	ctx := context.Background()
	flaky := &flakyReadFS{LocalFS: localfs.New()}
	s, httpClient, _, dir := newTestService(t, func(d *Deps) { d.FS = flaky })
	if err := saveSubs(ctx, localfs.New(), dir, []Subscription{
		freshTestSub(t, "https://push.example/ok").sub,
		freshTestSub(t, "https://push.example/gone").sub,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateKey(ctx, localfs.New(), dir); err != nil {
		t.Fatal(err)
	}
	flaky.path = subsPath(dir)
	flaky.allow.Store(1)
	httpClient.SetHandler(func(_ context.Context, req ports.PushHTTPRequest) (ports.PushHTTPResponse, error) {
		if strings.HasSuffix(req.Endpoint, "/gone") {
			return ports.PushHTTPResponse{StatusCode: 410, Status: "410 Gone"}, nil
		}
		return ports.PushHTTPResponse{StatusCode: 201, Status: "201 Created"}, nil
	})
	if sent, removed, failed := s.Broadcast(ctx, "", map[string]any{"title": "t"}); sent != 1 || removed != 1 || failed != 0 {
		t.Fatalf("got (%d,%d,%d)", sent, removed, failed)
	}
	if got := endpointsOnDisk(t, dir); !slices.Equal(got, []string{"https://push.example/ok", "https://push.example/gone"}) {
		t.Fatalf("subscriptions on disk after a failed re-read: %v", got)
	}
}

func TestSubscribeAndUnsubscribeRefuseWhenTheFileCannotBeRead(t *testing.T) {
	ctx := context.Background()
	flaky := &flakyReadFS{LocalFS: localfs.New()}
	s, _, _, dir := newTestService(t, func(d *Deps) { d.FS = flaky })
	keep := []Subscription{freshTestSub(t, "https://push.example/a").sub, freshTestSub(t, "https://push.example/b").sub}
	if err := saveSubs(ctx, localfs.New(), dir, keep); err != nil {
		t.Fatal(err)
	}
	flaky.path = subsPath(dir)
	user := auth.Principal{Kind: auth.User}
	ts := freshTestSub(t, "https://push.example/new")
	if _, err := s.Subscribe(ctx, user, SubInput{Endpoint: ts.sub.Endpoint, Keys: SubKeys{P256dh: ts.sub.P256dh, Auth: ts.sub.Auth}}); err == nil {
		t.Fatal("Subscribe must fail when the subscription file cannot be read")
	}
	if _, err := s.Unsubscribe(ctx, user, "https://push.example/a"); err == nil {
		t.Fatal("Unsubscribe must fail when the subscription file cannot be read")
	}
	if got := endpointsOnDisk(t, dir); !slices.Equal(got, []string{"https://push.example/a", "https://push.example/b"}) {
		t.Fatalf("subscriptions on disk after a failed read: %v", got)
	}
}
