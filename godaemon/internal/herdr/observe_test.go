package herdr

import (
	"reflect"
	"strings"
	"testing"
)

func TestAFrameLineDecodesBytesAndKeepsTheFlags(t *testing.T) {
	line := `{"bytes":"G1sySg==","encoding":"ansi","full":true,"height":24,"seq":1,"type":"terminal.frame","width":80}`
	got, ok := ParseObserveLine(line)
	want := ObserveFrame{Seq: 1, Full: true, Width: 80, Height: 24, Bytes: []byte("\x1b[2J")}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v ok=%v, want %#v", got, ok, want)
	}
}

func TestADeltaFrameIsNotFull(t *testing.T) {
	line := `{"type":"terminal.frame","seq":7,"encoding":"ansi","width":120,"height":40,"full":false,"bytes":"aGk="}`
	got, ok := ParseObserveLine(line)
	want := ObserveFrame{Seq: 7, Full: false, Width: 120, Height: 40, Bytes: []byte("hi")}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v ok=%v, want %#v", got, ok, want)
	}
}

func TestClosedAndGarbageLines(t *testing.T) {
	got, ok := ParseObserveLine(`{"type":"terminal.closed","reason":"server shutdown"}`)
	if !ok || !reflect.DeepEqual(got, ObserveClosed{Reason: "server shutdown"}) {
		t.Fatalf("closed = %#v ok=%v", got, ok)
	}
	for name, line := range map[string]string{
		"bad json":         "not json",
		"bad base64":       `{"type":"terminal.frame","seq":1,"full":true,"width":1,"height":1,"bytes":"!!!"}`,
		"unknown type":     `{"type":"something.new"}`,
		"kitty encoding":   `{"type":"terminal.frame","seq":1,"encoding":"kitty","full":true,"width":1,"height":1,"bytes":""}`,
		"null seq":         `{"type":"terminal.frame","seq":null,"full":true,"width":1,"height":1,"bytes":""}`,
		"fractional seq":   `{"type":"terminal.frame","seq":1.5,"full":true,"width":1,"height":1,"bytes":""}`,
		"null full":        `{"type":"terminal.frame","seq":1,"full":null,"width":1,"height":1,"bytes":""}`,
		"missing height":   `{"type":"terminal.frame","seq":1,"full":true,"width":1,"bytes":""}`,
		"null bytes":       `{"type":"terminal.frame","seq":1,"full":true,"width":1,"height":1,"bytes":null}`,
		"null type":        `{"type":null}`,
		"non-string bytes": `{"type":"terminal.frame","seq":1,"full":true,"width":1,"height":1,"bytes":7}`,
	} {
		if msg, ok := ParseObserveLine(line); ok {
			t.Fatalf("%s must be ignored, got %#v", name, msg)
		}
	}
}

func TestLocalArgvTargetsThePaneAndTheSocket(t *testing.T) {
	c := LocalObserveCmd("herdr", "/run/u/herdr.sock", "w17:p5X", 100, 30)
	if c.Program != "herdr" {
		t.Fatalf("program = %s", c.Program)
	}
	if want := []string{"terminal", "session", "observe", "w17:p5X", "--cols", "100", "--rows", "30"}; !reflect.DeepEqual(c.Args, want) {
		t.Fatalf("args = %v", c.Args)
	}
	if !reflect.DeepEqual(c.Env, map[string]string{"HERDR_SOCKET_PATH": "/run/u/herdr.sock"}) {
		t.Fatalf("env = %v", c.Env)
	}
}

func TestRemoteArgvRunsTheSameCLIOverSSHWithTheRemoteSocket(t *testing.T) {
	script := RemoteScript(`export PATH='/opt/bin':"$PATH"; `, "/home/u/.config/herdr/herdr.sock", "w2:p1", 80, 24)
	c := RemoteObserveCmd([]string{"-S", "/tmp/ctl"}, "mac_builder", script)
	if c.Program != "ssh" {
		t.Fatalf("program = %s", c.Program)
	}
	if !reflect.DeepEqual(c.Args[:4], []string{"-T", "-S", "/tmp/ctl", "mac_builder"}) {
		t.Fatalf("args = %v", c.Args)
	}
	want := "HERDR_SOCKET_PATH='/home/u/.config/herdr/herdr.sock' herdr terminal session observe 'w2:p1' --cols 80 --rows 24"
	if !strings.Contains(c.Args[4], want) {
		t.Fatalf("script = %s", c.Args[4])
	}
	if len(c.Env) != 0 {
		t.Fatalf("remote command must not set env, got %v", c.Env)
	}
}

func TestShQuoteSurvivesASingleQuote(t *testing.T) {
	if got := ShQuote("a'b"); got != `'a'\''b'` {
		t.Fatalf("ShQuote = %s", got)
	}
}

func TestStreamSkipsGarbageAndEndsAtClosed(t *testing.T) {
	frame := `{"type":"terminal.frame","seq":3,"encoding":"ansi","width":2,"height":1,"full":true,"bytes":"aGk="}`
	closed := `{"type":"terminal.closed","reason":"done"}`
	s, err := StartObserve(ObserveCmd{Program: "sh", Args: []string{"-c", "printf '%s\\n' 'junk' '" + frame + "' '" + closed + "'"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, ok := s.Next()
	if !ok || !reflect.DeepEqual(got, ObserveFrame{Seq: 3, Full: true, Width: 2, Height: 1, Bytes: []byte("hi")}) {
		t.Fatalf("first = %#v ok=%v", got, ok)
	}
	got, ok = s.Next()
	if !ok || !reflect.DeepEqual(got, ObserveClosed{Reason: "done"}) {
		t.Fatalf("second = %#v ok=%v", got, ok)
	}
	if _, ok := s.Next(); ok {
		t.Fatal("after closed the stream must end")
	}
}
