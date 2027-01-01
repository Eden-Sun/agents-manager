package winbg

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"golang.org/x/sys/windows"
)

const (
	maxLogBytes = 5 << 20
	logCheck    = time.Minute
)

func Spawn(exe, dataDir string, args []string) (*exec.Cmd, error) {
	path := filepath.Join(dataDir, LogName)
	if err := rotate(path, maxLogBytes); err != nil {
		return nil, err
	}
	log, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	start := func(flags uint32) (*exec.Cmd, error) {
		cmd := exec.Command(exe, args...)
		cmd.Dir = dataDir
		cmd.Env = append(os.Environ(), EnvMarker+"=1")
		cmd.Stdout, cmd.Stderr = log, log
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags}
		return cmd, cmd.Start()
	}
	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP)
	cmd, err := start(flags | windows.CREATE_BREAKAWAY_FROM_JOB)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		cmd, err = start(flags)
	}
	return cmd, err
}

func KeepLogSmall(dataDir string) {
	path := filepath.Join(dataDir, LogName)
	go func() {
		defer gosafe.Recover("winbg.KeepLogSmall")
		for range time.Tick(logCheck) {
			if err := rotate(path, maxLogBytes); err != nil {
				slog.Warn("background log not rotated", "error", err)
			}
		}
	}()
}

func rotate(path string, limit int64) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && info.Size() <= limit) {
		return nil
	}
	if err != nil {
		return err
	}
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	old, err := os.OpenFile(path+".1", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(old, src)
	if err := errors.Join(err, old.Close()); err != nil {
		return err
	}
	return os.Truncate(path, 0)
}
