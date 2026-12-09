package tuiprompts

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type runPaneCall struct {
	bot     ports.BotID
	session *ports.SessionID
	pane    string
	source  ports.PaneReadSource
	lines   uint32
}

type fakeRunPaneReader struct {
	screen *string
	err    error
	calls  []runPaneCall
}

func (f *fakeRunPaneReader) PortMode() ports.Mode { return "" }

func (f *fakeRunPaneReader) ReadRunPane(_ context.Context, bot ports.BotID, session *ports.SessionID, pane string, source ports.PaneReadSource, lines uint32) (*string, error) {
	f.calls = append(f.calls, runPaneCall{bot, session, pane, source, lines})
	return f.screen, f.err
}

func TestLoginProbeUsesTheRunPaneReaderWithTheVisibleTail(t *testing.T) {
	reader := &fakeRunPaneReader{screen: &notLoggedIn}
	session := ports.SessionID("session-1")
	shows, known := ShowsLoginProblem(context.Background(), reader, "bot-1", &session, " pane-1 ")
	if !shows || !known {
		t.Fatalf("ShowsLoginProblem = %v, %v; want true, true", shows, known)
	}
	want := []runPaneCall{{"bot-1", &session, "pane-1", ports.PaneReadVisible, 80}}
	if len(reader.calls) != len(want) {
		t.Fatalf("calls = %d; want %d", len(reader.calls), len(want))
	}
	got := reader.calls[0]
	if got.bot != want[0].bot || got.session == nil || *got.session != *want[0].session || got.pane != want[0].pane || got.source != want[0].source || got.lines != want[0].lines {
		t.Fatalf("call = %+v; want %+v", got, want[0])
	}
}

func TestLoginProbeKeepsUnavailableAndMissingPanesUnknown(t *testing.T) {
	reader := &fakeRunPaneReader{}
	if shows, known := ShowsLoginProblem(context.Background(), reader, "bot-1", nil, ""); shows || known {
		t.Error("no pane must stay unknown")
	}
	if shows, known := ShowsLoginProblem(context.Background(), reader, "bot-1", nil, "  "); shows || known {
		t.Error("a blank pane must stay unknown")
	}
	if shows, known := ShowsLoginProblem(context.Background(), reader, "bot-1", nil, "pane-1"); shows || known {
		t.Error("a read with no screen must stay unknown")
	}
	failing := &fakeRunPaneReader{err: errors.New("herdr down")}
	if shows, known := ShowsLoginProblem(context.Background(), failing, "bot-1", nil, "pane-1"); shows || known {
		t.Error("a failed read must stay unknown")
	}
	if len(reader.calls) != 1 || len(failing.calls) != 1 {
		t.Fatalf("reads = %d, %d; want 1, 1", len(reader.calls), len(failing.calls))
	}
}

func TestLoginProbeErrorWinsOverAScreenThatCameBack(t *testing.T) {
	reader := &fakeRunPaneReader{screen: &notLoggedIn, err: errors.New("herdr down")}
	if shows, known := ShowsLoginProblem(context.Background(), reader, "bot-1", nil, "pane-1"); shows || known {
		t.Fatal("a read that errs must stay unknown even when a screen came back")
	}
}
