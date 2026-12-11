//go:build unix

package shellstream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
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
