package bottrash

import (
	"context"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	KeepDays       = 7
	MaxBytes       = uint64(2 * 1024 * 1024 * 1024)
	GCEvery        = 24 * time.Hour
	Attachments    = "attachments"
	ShareWorkspace = "share_workspace"

	rootName       = "bots-trash"
	deletingSuffix = "deleting"
	sqlKnownBotIDs = "SELECT id FROM bots"
)

type Entry struct {
	MS   uint64
	Path string
	Size uint64
}

func KeepDuration() time.Duration { return KeepDays * 86400 * time.Second }

func Root(dataDir string) string { return filepath.Join(dataDir, rootName) }

func NowMS() uint64 {
	ms := time.Now().UnixMilli()
	if ms < 0 {
		return 0
	}
	return uint64(ms)
}

func AttachmentsDir(dataDir, botID string) string {
	return filepath.Join(dataDir, Attachments, botID)
}

func entryName(botID, kind string) string {
	if kind != "" {
		return botID + "." + kind + "." + strconv.FormatUint(NowMS(), 10)
	}
	return botID + "." + strconv.FormatUint(NowMS(), 10)
}

func parseMS(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			if i == 0 && s[i] == '+' && len(s) > 1 {
				continue
			}
			return 0, false
		}
	}
	ms, err := strconv.ParseUint(strings.TrimPrefix(s, "+"), 10, 64)
	return ms, err == nil
}

func ownedMS(name string, known map[string]struct{}) (uint64, bool) {
	id, rest, ok := strings.Cut(name, ".")
	if !ok {
		return 0, false
	}
	if _, ok := known[id]; !ok {
		return 0, false
	}
	ms := rest
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		kind := rest[:i]
		if kind != Attachments && kind != ShareWorkspace {
			return 0, false
		}
		ms = rest[i+1:]
	}
	if ms == "" {
		return 0, false
	}
	for i := 0; i < len(ms); i++ {
		if ms[i] < '0' || ms[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(ms, 10, 64)
	return v, err == nil
}

func KnownBotIDs(ctx context.Context, store *db.CoreStore) map[string]struct{} {
	out := map[string]struct{}{}
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlKnownBotIDs)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			if id == "" || strings.Contains(id, ".") || strings.IndexFunc(id, unicode.IsSpace) >= 0 {
				continue
			}
			out[id] = struct{}{}
		}
		return rows.Err()
	})
	if err != nil {
		slog.Warn("could not list bot ids for the bots-trash gc; skipping this round", "error", err)
		return map[string]struct{}{}
	}
	return out
}

func GCOnce(ctx context.Context, dataDir string, keep time.Duration, maxBytes uint64, known map[string]struct{}) (int, int) {
	type result struct{ expired, evicted int }
	done := make(chan result, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				slog.Warn("bots-trash gc task did not finish", "panic", v)
				done <- result{}
			}
		}()
		expired, evicted := GCWithCap(dataDir, keep, maxBytes, known)
		done <- result{expired, evicted}
	}()
	select {
	case r := <-done:
		return r.expired, r.evicted
	case <-ctx.Done():
		return 0, 0
	}
}

func Sweep(ctx context.Context, store *db.CoreStore, dataDir string) {
	expired, evicted := GCOnce(ctx, dataDir, KeepDuration(), MaxBytes, KnownBotIDs(ctx, store))
	if expired > 0 || evicted > 0 {
		slog.Info("daily bots-trash sweep", "expired", expired, "evicted", evicted, "days", KeepDays)
	}
}
