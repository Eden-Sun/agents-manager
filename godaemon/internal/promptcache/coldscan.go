package promptcache

import (
	"bytes"
	"context"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	scanChunk   = 1024 * 1024
	scanMaxLine = 8 * 1024 * 1024
)

type RolloutFile struct {
	Path  string
	Size  int64
	MTime time.Time
}

func RecentRollouts(ctx context.Context, files ports.LocalFS, sessions string, since time.Time) ([]RolloutFile, error) {
	dirs := []string{sessions}
	for range 3 {
		var next []string
		for _, dir := range dirs {
			entries, err := files.ReadDir(ctx, dir)
			if err != nil {
				return nil, err
			}
			for _, e := range entries {
				if e.IsDir() {
					next = append(next, path.Join(dir, e.Name()))
				}
			}
		}
		dirs = next
	}
	var out []RolloutFile
	for _, dir := range dirs {
		entries, err := files.ReadDir(ctx, dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Type() != fs.FileMode(0) || !strings.HasPrefix(e.Name(), "rollout-") || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			info, err := files.Lstat(ctx, path.Join(dir, e.Name()))
			if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(since) {
				continue
			}
			out = append(out, RolloutFile{Path: path.Join(dir, e.Name()), Size: info.Size(), MTime: info.ModTime()})
		}
	}
	slices.SortFunc(out, func(a, b RolloutFile) int {
		if c := b.MTime.Compare(a.MTime); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out, nil
}

func ScanColdCalls(ctx context.Context, files ports.LocalFS, file RolloutFile, limit int64, pause func(context.Context) error, found func(ColdCall)) (int64, error) {
	f, err := files.OpenRegular(ctx, file.Path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	start := max(file.Size-limit, 0)
	var tracker callTracker
	var rest []byte
	skipLine := start > 0
	at := start
	for at < file.Size {
		if at > start {
			if err := pause(ctx); err != nil {
				return at - start, err
			}
		}
		chunk, err := f.ReadAt(ctx, at, int(min(scanChunk, file.Size-at)))
		if err != nil {
			return at - start, err
		}
		if len(chunk) == 0 {
			break
		}
		at += int64(len(chunk))
		if skipLine {
			i := bytes.IndexByte(chunk, '\n')
			if i < 0 {
				continue
			}
			chunk, skipLine = chunk[i+1:], false
		}
		rest = append(rest, chunk...)
		if end := bytes.LastIndexByte(rest, '\n') + 1; end > 0 {
			for _, c := range tracker.feed(validText(rest[:end])) {
				found(c)
			}
			rest = append(rest[:0], rest[end:]...)
		}
		if len(rest) > scanMaxLine {
			rest, skipLine = rest[:0], true
		}
	}
	return at - start, nil
}
