//go:build unix

package shellstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func pidObserve(t *testing.T) (string, func() int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	program := fakeObserve(t, "echo $$ > '"+pidFile+"'; "+helloThenHang)
	return program, func() int {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
}

func TestTheLastWatcherLeavingCancelsAGeometryCheckInFlightAndReapsEverything(t *testing.T) {
	program, pid := pidObserve(t)
	e := newEnv(t, program)
	e.src.setScreen("p1", "x")
	g := newGate()
	e.withGates(g, nil)
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := e.hub.attach(k)
	if nextFrame(t, j.sub, 3*time.Second) == nil {
		t.Fatal("first")
	}
	recv(t, g.entered, "observe 期間要查身分")
	observePid := pid()
	j.sub.leave()
	if err := recv(t, g.left, "最後一位離開要取消在途的身分查詢"); !errors.Is(err, context.Canceled) {
		t.Fatalf("查詢要吃串流的 ctx: %v", err)
	}
	recv(t, j.entry.done, "讀取迴圈與 observe 讀取 goroutine 都要結束")
	if e.has(k) {
		t.Fatal("登記要拿掉")
	}
	if err := syscall.Kill(observePid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("observe 子行程 %d 要收掉: %v", observePid, err)
	}
}

func gone(t *testing.T, pid int, what string) {
	t.Helper()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("%s observe 子行程 %d 要收掉: %v", what, pid, err)
	}
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestCancellingTheHubClosesAnObserveStreamAndReapsItsProcess(t *testing.T) {
	program, pid := pidObserve(t)
	e := newEnv(t, program)
	e.src.setScreen("p1", "x")
	k := Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24}
	j := e.hub.attach(k)
	if nextFrame(t, j.sub, 3*time.Second) == nil {
		t.Fatal("first")
	}
	observePid := pid()
	e.cancel()
	if _, st, ok := next(j.sub, 5*time.Second); !ok || st != recvClosed {
		t.Fatalf("Hub 取消是關串流，不是送錯誤: %v %v", st, ok)
	}
	recv(t, j.entry.done, "worker 與讀取 goroutine 要結束")
	if e.has(k) {
		t.Fatal("登記要拿掉")
	}
	gone(t, observePid, "Hub 取消後")
}

func TestDisconnectingAfterAResizeReapsTheNewSizesStream(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, fakeObserve(t, "echo $$ > '"+dir+"'/pid.$6; "+helloThenHang))
	e.src.setScreen("p1", "x")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		e.hub.Serve(r.Context(), conn, "local", "p1", 5*time.Second)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	waitCols := func(cols string) {
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), `"cols":`+cols+`,`) {
				return
			}
		}
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"size","cols":80,"rows":24}`)); err != nil {
		t.Fatal(err)
	}
	waitCols("80")
	small := e.current(Key{Host: "local", PaneID: "p1", Cols: 80, Rows: 24})
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"size","cols":120,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	waitCols("120")
	big := Key{Host: "local", PaneID: "p1", Cols: 120, Rows: 40}
	bigEntry := e.current(big)
	if small == nil || bigEntry == nil {
		t.Fatal("兩個尺寸都要有登記")
	}
	recv(t, small.done, "換尺寸後舊尺寸的 worker 要結束")
	_ = conn.CloseNow()
	recv(t, bigEntry.done, "斷線後新尺寸的 worker 要結束")
	if e.has(big) {
		t.Fatal("新尺寸的登記要拿掉")
	}
	gone(t, readPid(t, filepath.Join(dir, "pid.80")), "舊尺寸")
	gone(t, readPid(t, filepath.Join(dir, "pid.120")), "新尺寸")
}
