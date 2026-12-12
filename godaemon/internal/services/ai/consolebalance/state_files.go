package consolebalance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const staleStateAge = 10 * time.Minute

func statePrefix(path string) string { return "." + filepath.Base(path) + ".tmp" }

func (s *Service) newStateDir(ctx context.Context, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	dir := filepath.Join(filepath.Dir(path), statePrefix(path)+"-"+hex.EncodeToString(nonce[:]))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", errors.New("state_temp_create")
	}
	return dir, nil
}

func removeStateDir(path string) {
	if err := os.RemoveAll(path); err != nil {
		slog.Warn("console balance: state_temp_cleanup")
	}
}

func removeStateDirBounded(ctx context.Context, path string) {
	done := make(chan struct{})
	go func() {
		defer gosafe.Recover("consolebalance.removeStateDirBounded")
		defer close(done)
		removeStateDir(path)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		slog.Warn("console balance: state_temp_cleanup_timeout")
	}
}

func (s *Service) cleanStale(ctx context.Context, statePath string, includeAtomic bool) {
	dir := filepath.Dir(statePath)
	prefix := statePrefix(statePath)
	atomicPrefix := "." + filepath.Base(statePath) + ".am-tmp."
	entries, err := s.Files.ReadDir(ctx, dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && ctx.Err() == nil {
			slog.Warn("console balance: state_temp_scan")
		}
		return
	}
	cutoff := s.Clock.Now().Add(-staleStateAge)
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		suffix, own := strings.CutPrefix(entry.Name(), prefix)
		atomic, legacy := strings.CutPrefix(entry.Name(), atomicPrefix)
		if !own && !(includeAtomic && legacy) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if nonce, ok := strings.CutPrefix(suffix, "-"); ok && len(nonce) == 32 && strings.Trim(nonce, "0123456789abcdef") == "" && info.IsDir() {
			removeStateDir(path)
		} else if info.Mode().IsRegular() && (own && suffix != "" && strings.Trim(suffix, "0123456789") == "" ||
			includeAtomic && legacy && abandonedAtomicState(atomic)) {
			if err := s.Files.Remove(ctx, path); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("console balance: state_temp_cleanup")
			}
		}
	}
}

func abandonedAtomicState(suffix string) bool {
	pidText, seqText, ok := strings.Cut(suffix, ".")
	if !ok {
		return false
	}
	pid, err := strconv.ParseUint(pidText, 10, 31)
	if err != nil || pid == 0 || strconv.FormatUint(pid, 10) != pidText {
		return false
	}
	seq, err := strconv.ParseUint(seqText, 10, 64)
	if err != nil || strconv.FormatUint(seq, 10) != seqText {
		return false
	}
	proc, err := os.FindProcess(int(pid))
	if err != nil {
		return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
	}
	defer proc.Release()
	err = proc.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}

func (s *Service) checkStateFile(ctx context.Context, path string) error {
	info, err := s.Files.Lstat(ctx, path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("state_temp_type")
	}
	return nil
}

func (s *Service) replaceStateFile(ctx context.Context, tmp, statePath string) error {
	if err := s.checkStateFile(ctx, tmp); err != nil {
		return err
	}
	if err := s.Files.Chmod(ctx, tmp, 0o600); err != nil {
		return errors.New("state_temp_chmod")
	}
	if err := s.Files.Rename(ctx, tmp, statePath); err != nil {
		return errors.New("state_replace")
	}
	return nil
}
