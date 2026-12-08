package portstest

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestFakeStdioReplaysRepliesPerWriteThenTimesOutOrExits(t *testing.T) {
	ctx := context.Background()
	f := NewFakeStdioSpawner(NewCallLog())
	f.Script(StdioScript{Replies: [][]string{{"note", "r1"}}})
	f.Script(StdioScript{Replies: [][]string{{"bye"}}, Exit: true})
	for i, exits := range []bool{false, true} {
		p, err := f.Spawn(ctx, ports.StdioSpec{Program: "codex", Args: []string{"app-server"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.WriteLine(ctx, []byte("q")); err != nil {
			t.Fatal(err)
		}
		for range f.Processes()[i].script.Replies[0] {
			if _, err := p.ReadLine(ctx); err != nil {
				t.Fatal(err)
			}
		}
		short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		_, err = p.ReadLine(short)
		cancel()
		want := context.DeadlineExceeded
		if exits {
			want = io.EOF
		}
		if !errors.Is(err, want) {
			t.Fatalf("script %d: err = %v, want %v", i, err, want)
		}
		_ = p.Close()
		if got := f.Processes()[i]; !got.Closed() || len(got.Written()) != 1 {
			t.Fatalf("closed=%v written=%v", got.Closed(), got.Written())
		}
	}
	if _, err := f.Spawn(ctx, ports.StdioSpec{Program: "codex"}); err == nil {
		t.Fatal("spawn without a script must fail")
	}
}
