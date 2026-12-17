package changelog

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"time"
)

const (
	cacheTTL               = 600 * time.Second
	maxConsecutiveFailures = 3
	maxFailureDuration     = 6 * time.Hour
	cacheFileCap           = 16 << 20
)

type entry struct {
	text                string
	fetchedAt           time.Time
	lastSuccessAt       time.Time
	consecutiveFailures int
}

func (e *entry) servable(now time.Time) bool {
	if e.consecutiveFailures > maxConsecutiveFailures {
		return false
	}
	return e.consecutiveFailures == 0 || now.Sub(e.lastSuccessAt) <= maxFailureDuration
}

type diskEntry struct {
	Text          string    `json:"text"`
	FetchedAt     time.Time `json:"fetched_at"`
	LastSuccessAt time.Time `json:"last_success_at"`
}

type loader func(ctx context.Context) (string, error)

type flight struct {
	done chan struct{}
	text string
	err  error
}

func releaseKey(url string) string {
	sum := sha256.Sum256([]byte(url))
	return fmt.Sprintf("releases-%x", sum[:8])
}

func (s *Service) path(key string) string {
	return filepath.Join(s.dir, "cache", "changelog", key+".json")
}

func (s *Service) read(ctx context.Context, key string, load loader, ok func(string) bool) (string, error) {
	s.mu.Lock()
	now := s.clock.Now()
	e := s.entryLocked(key)
	if e != nil && e.servable(now) && (ok == nil || ok(e.text) || now.Sub(e.fetchedAt) < cacheTTL) {
		if now.Sub(e.lastSuccessAt) >= cacheTTL {
			s.startLocked(key, load)
		}
		text := e.text
		s.mu.Unlock()
		return text, nil
	}
	f := s.startLocked(key, load)
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.text, f.err
	case <-ctx.Done():
		return "", ctx.Err()
	case <-s.life.Done():
		return "", s.life.Err()
	}
}

func (s *Service) startLocked(key string, load loader) *flight {
	if f := s.inflight[key]; f != nil {
		return f
	}
	f := &flight{done: make(chan struct{})}
	s.inflight[key] = f
	s.bg.Go(s.life, "changelog "+key, func(ctx context.Context) {
		text, err := load(ctx)
		s.finish(ctx, key, f, text, err)
	})
	return f
}

func (s *Service) finish(ctx context.Context, key string, f *flight, text string, err error) {
	if err != nil && ctx.Err() != nil {
		s.complete(key, f, "", ctx.Err())
		return
	}
	s.mu.Lock()
	d, text, err := s.settleLocked(key, text, err)
	s.mu.Unlock()
	if d != nil {
		s.save(key, *d)
	}
	s.complete(key, f, text, err)
}

func (s *Service) complete(key string, f *flight, text string, err error) {
	s.mu.Lock()
	f.text, f.err = text, err
	delete(s.inflight, key)
	s.mu.Unlock()
	close(f.done)
}

func (s *Service) settleLocked(key, text string, err error) (*diskEntry, string, error) {
	now := s.clock.Now()
	if err == nil {
		s.entries[key] = &entry{text: text, fetchedAt: now, lastSuccessAt: now}
		return &diskEntry{Text: text, FetchedAt: now, LastSuccessAt: now}, text, nil
	}
	e := s.entries[key]
	if e == nil {
		return nil, "", err
	}
	e.consecutiveFailures++
	e.fetchedAt = now
	age := now.Sub(e.lastSuccessAt)
	about := []any{"kind", key, "error", err, "consecutive", e.consecutiveFailures, "last_success_secs", int64(age.Seconds())}
	if e.servable(now) {
		slog.Warn("抓 CHANGELOG 暫時性失敗，沿用上次成功快取", about...)
		return nil, e.text, nil
	}
	slog.Error("抓 CHANGELOG 連續失敗超過門檻，通知使用者", about...)
	return nil, "", err
}

func (s *Service) entryLocked(key string) *entry {
	if !s.loaded[key] {
		s.loaded[key] = true
		if e := s.readDisk(key); e != nil {
			s.entries[key] = e
		}
	}
	return s.entries[key]
}

func (s *Service) readDisk(key string) *entry {
	raw, err := s.files.ReadFile(s.life, s.path(key), cacheFileCap)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("讀 CHANGELOG 磁碟快取失敗，當作沒有快取", "key", key, "error", err)
		}
		return nil
	}
	var d diskEntry
	if err := json.Unmarshal(raw, &d); err != nil || d.Text == "" {
		slog.Warn("CHANGELOG 磁碟快取格式錯誤，當作沒有快取", "key", key)
		return nil
	}
	return &entry{text: d.Text, fetchedAt: d.FetchedAt, lastSuccessAt: d.LastSuccessAt}
}

func (s *Service) save(key string, d diskEntry) {
	raw, err := json.Marshal(d)
	if err == nil {
		err = s.files.MkdirAll(s.life, filepath.Dir(s.path(key)), 0o700)
	}
	if err == nil {
		err = s.files.WriteFileAtomic(s.life, s.path(key), raw, 0o600)
	}
	if err != nil {
		slog.Warn("寫 CHANGELOG 磁碟快取失敗", "key", key, "error", err)
	}
}
