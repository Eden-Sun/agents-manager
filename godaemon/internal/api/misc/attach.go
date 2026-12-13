package misc

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	maxAttachBytes = 50 * 1024 * 1024
	trashKindAtt   = "attachments"
)

func readAttachmentForPreview(ctx context.Context, ro *sql.DB, dataDir, id string) (mime string, data []byte, generated bool, err error) {
	var localPath, botID string
	err = ro.QueryRowContext(ctx,
		`SELECT mime, local_path, bot_id, EXISTS(SELECT 1 FROM agy_images i WHERE i.bot_id = attachments.bot_id AND i.attachment_id = attachments.id)
		 FROM attachments WHERE id = ? AND state = 'ready' AND local_path <> ''`,
		id,
	).Scan(db.StrictDests(&mime, &localPath, &botID, &generated)...)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, false, errors.New("unknown attachment")
	}
	if err != nil {
		return "", nil, false, err
	}
	data, readErr := readContained(dataDir, localPath)
	if readErr != nil {
		if alt, ok := trashedCopy(dataDir, botID, localPath); ok {
			data, altErr := readContained(dataDir, alt)
			if altErr != nil {
				return "", nil, false, fmt.Errorf("read %s (trashed): %w", alt, altErr)
			}
			return mime, data, generated, nil
		}
		return "", nil, false, fmt.Errorf("read %s: %w", localPath, readErr)
	}
	return mime, data, generated, nil
}

func ReadAttachment(ctx context.Context, ro *sql.DB, dataDir, id string) (mime string, data []byte, err error) {
	mime, data, _, err = readAttachmentForPreview(ctx, ro, dataDir, id)
	return mime, data, err
}

func stripPathPrefix(base, target string) (string, bool) {
	cb := filepath.Clean(base)
	if cb == "" {
		return "", false
	}
	if !strings.HasPrefix(target, cb) {
		return "", false
	}
	rest := strings.TrimPrefix(target, cb)
	if cb != "/" {
		if rest == "" || rest[0] != '/' {
			return "", false
		}
		rest = rest[1:]
	} else {
		rest = strings.TrimPrefix(rest, "/")
	}
	if rest == "" {
		return "", false
	}
	return rest, true
}

func readContained(dataDir, target string) ([]byte, error) {
	var base, rel string
	if stripped, ok := stripPathPrefix(dataDir, target); ok {
		base = filepath.Clean(dataDir)
		rel = stripped
	} else {
		if !filepath.IsAbs(target) {
			return nil, fmt.Errorf("`%s` is not an attachment location", target)
		}
		parts := splitNonEmpty(target)
		n := len(parts)
		if n < 4 || parts[n-3] != ".agents-manager" || parts[n-2] != "attachments" {
			return nil, fmt.Errorf("`%s` is not an attachment location", target)
		}
		if n == 4 {
			base = "/" + parts[0]
		} else {
			base = "/" + strings.Join(parts[:n-3], "/")
		}
		var ok bool
		rel, ok = stripPathPrefix(base, target)
		if !ok {
			return nil, fmt.Errorf("`%s` is not an attachment location", target)
		}
	}
	comps, ok := safeRelativeComponents(rel)
	if !ok {
		return nil, errors.New("unsafe attachment path")
	}
	file, err := openBoundFile(base, comps)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := readLimited(file, maxAttachBytes)
	if err != nil {
		return nil, errors.New("attachment is too large or unreadable")
	}
	return data, nil
}

func splitNonEmpty(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." || s == ".." {
			continue
		}
		out = append(out, s)
	}
	return out
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("attachment exceeds limit")
	}
	return data, nil
}

func trashedCopy(dataDir, botID, localPath string) (string, bool) {
	under := filepath.Join(dataDir, trashKindAtt, botID)
	name, ok := stripPathPrefix(under, localPath)
	if !ok {
		return "", false
	}
	trashDir, err := openBoundDir(dataDir, []string{"bots-trash"})
	if err != nil {
		return "", false
	}
	defer trashDir.Close()

	prefix := botID + "." + trashKindAtt + "."
	var bestName string
	var bestMS uint64
	var found bool
	_, err = readDirBoundWhile(trashDir, func(entry boundEntry) bool {
		if !entry.isDir && !entry.isSymlink {
			return true
		}
		suffix, ok := strings.CutPrefix(entry.name, prefix)
		if !ok || suffix == "" {
			return true
		}
		ms, err := strconv.ParseUint(suffix, 10, 64)
		if err != nil {
			return true
		}
		if !found || ms > bestMS {
			found = true
			bestMS = ms
			bestName = entry.name
		}
		return true
	})
	if err != nil || !found {
		return "", false
	}
	candidate := filepath.Join(dataDir, "bots-trash", bestName, name)
	st, err := os.Stat(candidate)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return candidate, true
}

func servedMIME(raw string) string {
	head, _, _ := strings.Cut(raw, ";")
	switch strings.ToLower(strings.TrimSpace(head)) {
	case "image/png":
		return "image/png"
	case "image/jpeg":
		return "image/jpeg"
	case "image/gif":
		return "image/gif"
	case "image/webp":
		return "image/webp"
	case "image/svg+xml":
		return "image/svg+xml"
	case "application/pdf":
		return "application/pdf"
	case "text/plain":
		return "text/plain; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func isInline(served string) bool {
	return strings.HasPrefix(served, "image/")
}
