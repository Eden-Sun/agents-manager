package herdrport

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestReadRPCsReturnWhenTheCallerGivesUp(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f := &fakeHerdr{reply: func(string, map[string]any) (any, *[2]string) {
		<-release
		return map[string]any{}, nil
	}}
	p, fence := newPort(t, f)
	reads := map[string]func(context.Context) error{
		"PaneList": func(ctx context.Context) error { _, err := p.PaneList(ctx, fence, "s1", "w1"); return err },
		"PaneReadANSI": func(ctx context.Context) error {
			_, err := p.PaneReadANSI(ctx, fence, "s1", "w1:p1", ports.PaneReadRecent, 10)
			return err
		},
		"PaneViewportRows": func(ctx context.Context) error { _, err := p.PaneViewportRows(ctx, fence, "s1", "w1:p1"); return err },
		"PaneSize":         func(ctx context.Context) error { _, _, err := p.PaneSize(ctx, fence, "s1", "w1:p1"); return err },
		"PaneProcessInfo":  func(ctx context.Context) error { _, err := p.PaneProcessInfo(ctx, fence, "s1", "w1:p1"); return err },
		"AgentList":        func(ctx context.Context) error { _, err := p.AgentList(ctx, fence, "s1"); return err },
		"AgentGet":         func(ctx context.Context) error { _, err := p.AgentGet(ctx, fence, "s1", "w1:p1"); return err },
		"AgentWait": func(ctx context.Context) error {
			_, err := p.AgentWait(ctx, fence, "s1", "w1:p1", []string{"idle"}, 60_000)
			return err
		},
		"AgentWaitReady": func(ctx context.Context) error {
			_, err := p.AgentWaitReady(ctx, fence, "s1", "codex", "w1:p1", []string{"idle"}, 60_000)
			return err
		},
		"WorkspaceList":   func(ctx context.Context) error { _, err := p.WorkspaceList(ctx, fence, "s1"); return err },
		"WorkspaceGet":    func(ctx context.Context) error { _, err := p.WorkspaceGet(ctx, fence, "s1", "w1"); return err },
		"TabList":         func(ctx context.Context) error { _, err := p.TabList(ctx, fence, "s1", "w1"); return err },
		"SessionSnapshot": func(ctx context.Context) error { _, err := p.SessionSnapshot(ctx, fence, "s1"); return err },
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- read(ctx) }()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("%s error = %v, want the caller's deadline", name, err)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("%s kept waiting on herdr after the caller's 50ms deadline", name)
			}
		})
	}
}
