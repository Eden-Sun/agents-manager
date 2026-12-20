package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func lfOnly(b []byte) string { return strings.ReplaceAll(string(b), "\r\n", "\n") }

func TestHelpMatchesTheRustBytes(t *testing.T) {
	want, err := os.ReadFile("testdata/rust_help.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		var out bytes.Buffer
		code, ok := dispatch(args, nil, &out, io.Discard)
		if !ok || code != 0 || out.String() != lfOnly(want) {
			t.Fatalf("dispatch(%v) = (%d, %v), stdout differs from the Rust help", args, code, ok)
		}
	}
}

func TestUnknownSubcommandMatchesTheRustBytesAndExitsTwo(t *testing.T) {
	want, err := os.ReadFile("testdata/rust_unknown_subcommand.txt")
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code, ok := dispatch([]string{"bogus-cmd"}, nil, &out, &errb)
	if !ok || code != 2 || out.Len() != 0 || errb.String() != lfOnly(want) {
		t.Fatalf("dispatch = (%d, %v) stdout=%q stderr=%q", code, ok, out.String(), errb.String())
	}
}

func TestVersionPrintsTheRustShapedLine(t *testing.T) {
	for _, args := range [][]string{{"--version"}, {"-V"}} {
		var out bytes.Buffer
		code, ok := dispatch(args, nil, &out, io.Discard)
		if !ok || code != 0 || !strings.HasPrefix(out.String(), "agents-managerd 0.3.3 ") || !strings.HasSuffix(out.String(), "\n") {
			t.Fatalf("dispatch(%v) = (%d, %v) %q", args, code, ok, out.String())
		}
	}
}

func TestServeWordReachesTheServeParser(t *testing.T) {
	for _, args := range [][]string{{"serve"}, {"serve", "--config", "x/config.toml"}} {
		if code, ok := dispatch(args, nil, io.Discard, io.Discard); ok {
			t.Fatalf("dispatch(%v) = %d, must fall through to serve", args, code)
		}
	}
}
