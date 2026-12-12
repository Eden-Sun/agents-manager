package consolebalance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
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
		defer close(done)
		removeStateDir(path)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		slog.Warn("console balance: state_temp_cleanup_timeout")
	}
}

func (s *Service) cleanStale(ctx context.Context, statePath string) {
	dir := filepath.Dir(statePath)
	prefix := statePrefix(statePath)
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
		suffix, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if nonce, ok := strings.CutPrefix(suffix, "-"); ok && len(nonce) == 32 && strings.Trim(nonce, "0123456789abcdef") == "" && info.IsDir() {
			removeStateDir(path)
		} else if suffix != "" && strings.Trim(suffix, "0123456789") == "" && info.Mode().IsRegular() {
			if err := s.Files.Remove(ctx, path); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("console balance: state_temp_cleanup")
			}
		}
	}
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
