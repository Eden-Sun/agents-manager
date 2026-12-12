package poller

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type styledPaneFake struct {
	read PaneRead
	err  error
}

func (f styledPaneFake) Read(context.Context, string, ports.PaneReadSource, uint32) (PaneRead, error) {
	return PaneRead{}, nil
}

func (f styledPaneFake) ReadStyled(context.Context, string, ports.PaneReadSource, uint32) (PaneRead, error) {
	return f.read, f.err
}

func TestMuseStyledReadFailureOrNonAnsiNeverCountsAsTurnEnd(t *testing.T) {
	rule := strings.Repeat("─", 80)
	plain := "◆ Hi.\n\n" + rule + "\n❯ typed but unstyled draft\n" + rule + "\n  muse-ember-1.1 · low\n"
	styledText, err := os.ReadFile("../../composer/testdata/muse-1.4.28-idle-placeholder.ansi")
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{d: Deps{Screen: Screens{}}}
	ctx := context.Background()
	cases := []struct {
		name string
		pane styledPaneFake
		want bool
	}{
		{"ansi read that awaits input", styledPaneFake{read: PaneRead{Text: string(styledText), Format: "ansi"}}, true},
		{"read failure", styledPaneFake{err: errors.New("pane gone")}, false},
		{"non-ansi format", styledPaneFake{read: PaneRead{Text: string(styledText), Format: "plain"}}, false},
		{"ansi read that does not await input", styledPaneFake{read: PaneRead{Text: plain, Format: "ansi"}}, false},
	}
	for _, c := range cases {
		if got := s.styledAwaitsInput(ctx, c.pane, "muse", "%1", plain); got != c.want {
			t.Fatalf("%s: styledAwaitsInput=%v want %v", c.name, got, c.want)
		}
	}
}
