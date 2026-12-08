//go:build unix

package outbox

import (
	"errors"
	"io"
	"os"
	"sort"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

type scanned struct {
	name     string
	size     int64
	modified int64
	landed   int64
}

type walker struct {
	seen  int
	files []scanned
	agy   bool
}

func (w *walker) walk(dir *os.File, prefix string, depth int) {
	type sub struct {
		name   string
		prefix string
	}
	var subs []sub
	_, _ = fsbound.ReadDirBound(dir, func(e fsbound.BoundEntry) bool {
		w.seen++
		if w.seen > walkMaxEntries {
			return false
		}
		if withheldName(asciiLower(e.Name)) {
			return true
		}
		if e.IsFile {
			if !utf8.ValidString(e.Name) || fileWithheld(dir, e.Name) {
				return true
			}
			modified := e.Modified.Unix()
			landed := modified
			if c := e.Changed.Unix(); c > landed {
				landed = c
			}
			w.files = append(w.files, scanned{name: prefix + e.Name, size: e.Size, modified: modified, landed: landed})
		} else if e.IsDir && depth < walkMaxDepth && utf8.ValidString(e.Name) {
			if depth == 0 && e.Name == "agy-images" {
				w.agy = true
			}
			subs = append(subs, sub{name: e.Name, prefix: prefix + e.Name + "/"})
		}
		return true
	})
	if len(subs) == 0 || w.seen > walkMaxEntries || depth >= walkMaxDepth {
		return
	}
	for _, s := range subs {
		if w.seen > walkMaxEntries {
			break
		}
		child, err := fsbound.OpenDirEntry(dir, s.name)
		if err != nil {
			continue
		}
		w.walk(child, s.prefix, depth+1)
		child.Close()
	}
}

func fileWithheld(dir *os.File, name string) bool {
	f, err := fsbound.OpenEntry(dir, name)
	if err != nil {
		return true
	}
	defer f.Close()
	head := make([]byte, 64)
	n, err := f.Read(head)
	if err != nil && !errors.Is(err, io.EOF) {
		return true
	}
	return contentIsWithheld(head[:n])
}

func scan(dir *os.File, now int64) ([]map[string]any, bool) {
	w := &walker{}
	w.walk(dir, "", 0)
	if w.agy {
		return nil, false
	}
	files := w.files
	sort.Slice(files, func(i, j int) bool {
		if files[i].landed != files[j].landed {
			return files[i].landed > files[j].landed
		}
		return files[i].name < files[j].name
	})
	if len(files) > MaxEntries {
		files = files[:MaxEntries]
	}
	out := make([]map[string]any, 0, len(files))
	for _, f := range files {
		expires := f.landed + TTLSecs
		out = append(out, map[string]any{
			"name":           f.name,
			"size":           f.size,
			"modified":       f.modified,
			"expires_at":     expires,
			"remaining_secs": saturating(expires - now),
		})
	}
	return out, true
}

func saturating(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
