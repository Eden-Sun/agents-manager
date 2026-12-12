package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/panelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type closeBoundaryHerdr struct {
	*shellHerdr
	pauseAfterClose bool
	reached         chan struct{}
	request         context.Context
}

func (h *closeBoundaryHerdr) PaneShell(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string) (ports.HerdrPaneShell, error) {
	shell, err := h.shellHerdr.PaneShell(ctx, fence, session, pane)
	if err == nil && !h.pauseAfterClose {
		close(h.reached)
		<-h.request.Done()
	}
	return shell, err
}

func (h *closeBoundaryHerdr) PaneClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string) error {
	err := h.shellHerdr.PaneClose(ctx, fence, session, pane)
	if err == nil && h.pauseAfterClose {
		close(h.reached)
		<-h.request.Done()
	}
	return err
}

type closeEventRecorder struct{ *recorder }

func (r closeEventRecorder) Emit(ctx context.Context, kind string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	return r.recorder.Emit(ctx, kind, body)
}

func TestCancelingPaneClosePreservesOrClearsStateAtTheDispatchBoundary(t *testing.T) {
	for _, when := range []string{"before_close", "after_close"} {
		t.Run(when, func(t *testing.T) {
			pe := newPaneEnv(t)
			const host, pane = "local", "w1:s20"
			pe.pane(pane, "shell")
			key := "shell:" + host + "/" + pane
			pe.exec("INSERT INTO composer_drafts (key, text, rev, updated_at) VALUES (?, 'draft', 3, '2026-01-01T00:00:00.000Z')", key)
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			live := panelive.New(func() time.Time { return now })
			live.Record(host, pane, panelive.ReadOnly)
			side := &Side{Store: pe.store, Events: closeEventRecorder{pe.events}, Live: live}
			side.AnnounceIfChanged(t.Context(), host)
			pe.p.deps.Side = side

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			after := when == "after_close"
			boundary := &closeBoundaryHerdr{shellHerdr: pe.herdr, pauseAfterClose: after, reached: make(chan struct{}), request: ctx}
			pe.p.deps.Herdr = boundary
			type result struct {
				body map[string]any
				err  error
			}
			done := make(chan result, 1)
			go func() {
				body, err := pe.p.CloseTracked(ctx, host, pane, true)
				done <- result{body, err}
			}()
			select {
			case <-boundary.reached:
				cancel()
			case early := <-done:
				t.Fatalf("close returned before the cancellation boundary: %v %v", early.body, early.err)
			case <-time.After(5 * time.Second):
				t.Fatal("close did not reach the cancellation boundary")
			}
			var got result
			select {
			case got = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("close did not settle after cancellation")
			}

			wantCalls := []string{"pane.get", "pane.shell"}
			wantRows, wantDraft := int64(1), "draft:3"
			if after {
				wantCalls = append(wantCalls, "pane.close", "pane.get")
				wantRows, wantDraft = 0, ":4"
				if got.err != nil || got.body["closed"] != true {
					t.Fatalf("close response = %v %v", got.body, got.err)
				}
			} else if got.body != nil || !errors.Is(got.err, context.Canceled) {
				t.Fatalf("close before dispatch = %v %v", got.body, got.err)
			}
			var methods []string
			for _, call := range pe.herdr.CallsSnapshot() {
				if call.Fence.HostID != host || call.Fence.Generation != 1 || call.Session != "test" || call.PaneID != pane {
					t.Fatalf("unexpected herdr call: %+v", call)
				}
				methods = append(methods, call.Method)
			}
			if !reflect.DeepEqual(methods, wantCalls) {
				t.Fatalf("herdr calls = %v, want %v", methods, wantCalls)
			}
			if rows, draft := pe.rows(pane), pe.scalar("SELECT text || ':' || rev FROM composer_drafts WHERE key=?", key); rows != wantRows || draft != wantDraft {
				t.Fatalf("pane rows=%d draft=%v, want %d %q", rows, draft, wantRows, wantDraft)
			}
			if live.FreshReadOnly(host, pane) == after {
				t.Fatalf("live cache does not match pane state after cancellation: after=%v", after)
			}
			events := pe.events.snapshot()
			if after {
				if len(events) != 2 || events[0].kind != "draft_updated" || events[0].data["key"] != key ||
					events[0].data["text"] != "" || events[0].data["rev"] != float64(4) || events[1].kind != "panes_changed" || events[1].data["host"] != host {
					t.Fatalf("cleanup events = %+v", events)
				}
			} else if len(events) != 0 {
				t.Fatalf("close canceled before dispatch emitted events: %+v", events)
			}
		})
	}
}
