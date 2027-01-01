package winbg

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"golang.org/x/sys/windows"
)

func objectName(dataDir, suffix string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(dataDir))))
	return `Global\agents-manager-` + hex.EncodeToString(sum[:8]) + "-" + suffix
}

func createEvent(name string) (windows.Handle, error) {
	var p *uint16
	if name != "" {
		var err error
		if p, err = windows.UTF16PtrFromString(name); err != nil {
			return 0, err
		}
	}
	h, err := windows.CreateEvent(nil, 1, 0, p)
	if h == 0 || (err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS)) {
		return 0, err
	}
	return h, windows.ResetEvent(h)
}

func openEvent(name string, access uint32) (windows.Handle, bool, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, false, err
	}
	h, err := windows.OpenEvent(access, false, p)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return h, true, nil
}

func Claim(dataDir string, background bool, stop func()) (func(), error) {
	var held []windows.Handle
	closeAll := func() {
		for _, h := range held {
			_ = windows.CloseHandle(h)
		}
	}
	names := []string{objectName(dataDir, "stop"), ""}
	if background {
		names = append(names, objectName(dataDir, "background"))
	}
	for _, name := range names {
		h, err := createEvent(name)
		if err != nil {
			closeAll()
			return nil, err
		}
		held = append(held, h)
	}
	requested, released := held[0], held[1]
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer gosafe.Recover("winbg.Claim")
		n, err := windows.WaitForMultipleObjects([]windows.Handle{requested, released}, false, windows.INFINITE)
		if err == nil && n == windows.WAIT_OBJECT_0 {
			stop()
		}
	}()
	return func() {
		_ = windows.SetEvent(released)
		<-done
		closeAll()
	}, nil
}

func Running(dataDir string) (running, background bool, err error) {
	h, running, err := openEvent(objectName(dataDir, "stop"), windows.SYNCHRONIZE)
	if err != nil || !running {
		return false, false, err
	}
	_ = windows.CloseHandle(h)
	h, background, err = openEvent(objectName(dataDir, "background"), windows.SYNCHRONIZE)
	if err != nil {
		return true, false, err
	}
	if background {
		_ = windows.CloseHandle(h)
	}
	return true, background, nil
}

var ErrStillRunning = errors.New("asked to stop, but it is still running")

func Stop(dataDir string, limit time.Duration) (bool, error) {
	h, running, err := openEvent(objectName(dataDir, "stop"), windows.EVENT_MODIFY_STATE)
	if err != nil || !running {
		return false, err
	}
	err = windows.SetEvent(h)
	_ = windows.CloseHandle(h)
	if err != nil {
		return true, err
	}
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		running, _, err := Running(dataDir)
		if err != nil || !running {
			return true, err
		}
	}
	return true, ErrStillRunning
}
