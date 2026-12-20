package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

const bigFrame = 6 << 20

type filler byte

func (f filler) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(f)
	}
	return len(p), nil
}

func writeOversizeLine(w io.Writer) {
	chunk := []byte(strings.Repeat("a", 1<<20))
	for written := 0; written <= maxLineBytes; written += len(chunk) {
		if _, err := w.Write(chunk); err != nil {
			return
		}
	}
	_, _ = w.Write([]byte("\n"))
}

func TestReadLineStopsAtTheCapAndKeepsLargeLines(t *testing.T) {
	_, err := readLine(bufio.NewReader(io.LimitReader(filler('a'), maxLineBytes+1)))
	if !errors.Is(err, errLineTooLong) {
		t.Fatalf("a line over the cap must fail, got %v", err)
	}
	big := strings.Repeat("b", bigFrame) + "\n"
	r := bufio.NewReader(strings.NewReader(big + "tail"))
	got, err := readLine(r)
	if err != nil || got != big {
		t.Fatalf("a %d byte line must come back whole, len=%d err=%v", bigFrame, len(got), err)
	}
	got, err = readLine(r)
	if got != "tail" || !errors.Is(err, io.EOF) {
		t.Fatalf("an unterminated last line must come back with EOF, got %q %v", got, err)
	}
}

func TestACallWithAnOversizeResponseFailsCleanly(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if req.Method == "pane.read" {
			replyOK(conn, req.ID, map[string]any{"text": strings.Repeat("x", bigFrame)})
			return
		}
		writeOversizeLine(conn)
	})
	c := NewClient(sock)
	raw, err := c.CallTimeout("pane.read", map[string]any{}, 30*time.Second)
	if err != nil {
		t.Fatalf("a %d byte response must pass: %v", bigFrame, err)
	}
	var res struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &res); err != nil || len(res.Text) != bigFrame {
		t.Fatalf("large response len=%d err=%v", len(res.Text), err)
	}
	if _, err := c.CallTimeout("pane.list", map[string]any{}, 30*time.Second); !errors.Is(err, errLineTooLong) {
		t.Fatalf("an oversize response must fail with the line cap, got %v", err)
	}
}

func TestAnOversizeSubscribeAckFailsTheSubscribe(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) { writeOversizeLine(conn) })
	c := NewClient(sock)
	c.handshake = 30 * time.Second
	if _, err := c.Subscribe([]map[string]any{{"type": "pane.exited"}}); !errors.Is(err, errLineTooLong) {
		t.Fatalf("want the line cap error, got %v", err)
	}
}

func TestAnOversizeEventEndsTheStreamAfterLargeEventsPass(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"type": "subscription_started"})
		writeLine(conn, map[string]any{"event": "pane.output", "data": map[string]any{"text": strings.Repeat("y", bigFrame)}})
		writeOversizeLine(conn)
		writeLine(conn, map[string]any{"event": "pane.exited", "data": map[string]any{}})
	})
	sub, err := NewClient(sock).Subscribe([]map[string]any{{"type": "pane.exited"}})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	first, ok := nextEvent(t, sub)
	if !ok || first.Event != "pane.output" || len(first.Data) < bigFrame {
		t.Fatalf("the large event must arrive whole, ok=%v event=%q len=%d", ok, first.Event, len(first.Data))
	}
	if next, ok := nextEvent(t, sub); ok {
		t.Fatalf("nothing may arrive after an oversize line: %+v", next)
	}
}

func TestARelayAnsweringWithAnOversizeLineFailsCleanly(t *testing.T) {
	skipWindowsLocalRelay(t)
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"text": strings.Repeat("z", bigFrame)})
	})
	relay := localRelay(sock)
	defer relay.Close()
	got := relay.Exchange(context.Background(), reqLine("big", "pane.read"), "big", 30*time.Second)
	if !got.Sent || got.Err != nil || len(got.Line) < bigFrame {
		t.Fatalf("a %d byte answer must pass through the relay: sent=%v err=%v len=%d", bigFrame, got.Sent, got.Err, len(got.Line))
	}

	over := NewRelay([]string{"sh", "-c", "read l; head -c " + strconv.Itoa(maxLineBytes+1) + " /dev/zero; echo"})
	defer over.Close()
	got = over.Exchange(context.Background(), reqLine("o", "ping"), "o", 30*time.Second)
	if !errors.Is(got.Err, errLineTooLong) {
		t.Fatalf("want the line cap error from the relay, got %+v", got.Err)
	}
}

func TestAnOversizeObserveLineEndsTheStreamAfterLargeFramesPass(t *testing.T) {
	script := `import base64,json,sys
o=sys.stdout
o.write(json.dumps({"type":"terminal.frame","seq":1,"encoding":"ansi","full":True,"width":80,"height":24,"bytes":base64.b64encode(b"q"*` + strconv.Itoa(bigFrame) + `).decode()})+"\n")
c=b"a"*(1<<20)
for _ in range(` + strconv.Itoa(maxLineBytes>>20+1) + `):
    o.buffer.write(c)
o.buffer.write(b"\n")
o.write(json.dumps({"type":"terminal.closed","reason":"late"})+"\n")
o.flush()
`
	s, err := StartObserve(ObserveCmd{Program: "python3", Args: []string{"-c", script}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	msg, ok := s.Next()
	f, isFrame := msg.(ObserveFrame)
	if !ok || !isFrame || len(f.Bytes) != bigFrame {
		t.Fatalf("the large frame must arrive whole, ok=%v msg=%T", ok, msg)
	}
	if msg, ok := s.Next(); ok {
		t.Fatalf("nothing may arrive after an oversize line: %#v", msg)
	}
}
