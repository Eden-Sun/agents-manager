package cli

import (
	"io"
	"testing"
)

func TestRegisterAndLookup(t *testing.T) {
	Register("cli-test-echo", func(args []string, _ io.Reader, _, _ io.Writer) int { return len(args) })
	run, ok := Lookup("cli-test-echo")
	if !ok {
		t.Fatal("registered subcommand not found")
	}
	if got := run([]string{"a", "b"}, nil, nil, nil); got != 2 {
		t.Fatalf("run returned %d, want 2", got)
	}
	if _, ok := Lookup("cli-test-missing"); ok {
		t.Fatal("unknown subcommand must not be found")
	}
}

func TestDuplicateSubcommandPanics(t *testing.T) {
	Register("cli-test-dup", func([]string, io.Reader, io.Writer, io.Writer) int { return 0 })
	defer func() {
		if recover() == nil {
			t.Fatal("second registration of the same name must panic")
		}
	}()
	Register("cli-test-dup", func([]string, io.Reader, io.Writer, io.Writer) int { return 1 })
}
