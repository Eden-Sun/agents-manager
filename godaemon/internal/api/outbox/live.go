package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agyimages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	outboxremote "github.com/Eden-Sun/agents-manager/godaemon/internal/outbox/remote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
)

var errRollback = errors.New("rolled back")

func lcNotFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func lcUpstream(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func pathRequired() *ports.LcError {
	return &ports.LcError{Kind: ports.LcBad, Message: "path required"}
}

func lastParam(r *http.Request, key string) (string, bool) {
	v, found := "", false
	for _, pair := range axumjson.ParsePairs(r.URL.RawQuery) {
		if pair[0] == key {
			v, found = pair[1], true
		}
	}
	return v, found
}

func listLive(w http.ResponseWriter, r *http.Request, d deps.Deps, env outboxremote.Env, id string) {
	now := time.Now().Unix()
	body, err := listFiles(r.Context(), d, env, id, now)
	if err != nil {
		writeRemoteErr(w, err)
		return
	}
	extra, err := agyimages.OutboxEntries(r.Context(), d.DB, id, now)
	if err != nil {
		slog.Warn("agy images: not listed in the outbox", "bot", id, "error", err)
	}
	if err == nil && len(extra) > 0 {
		body, err = withAgyImages(body, extra)
		if err != nil {
			writeRemoteErr(w, lcUpstream(err.Error()))
			return
		}
	}
	apierr.JSON(w, http.StatusOK, body)
}

func listFiles(ctx context.Context, d deps.Deps, env outboxremote.Env, id string, now int64) (map[string]any, error) {
	body, handled, err := outboxremote.ListFor(ctx, env, id, uint64(max(now, 0)), d.OutboxExpiredKeepDays)
	if err != nil {
		return nil, err
	}
	if handled {
		return body, nil
	}
	if _, ok := outbox.DirFor(d.DataDir, id); !ok {
		return nil, lcNotFound("bot")
	}
	l, ok := outbox.ListLocal(d.DataDir, id, now)
	if !ok {
		return map[string]any{"files": []any{}, "ttl_secs": outbox.TTLSecs, "reason": "outbox_untrusted"}, nil
	}
	if shared, err := env.IsShareBot(ctx, id); err == nil && shared {
		for _, f := range l.Files {
			f["expires_at"] = nil
			f["remaining_secs"] = nil
		}
		return map[string]any{
			"dir": l.Dir, "ttl_secs": nil, "kept": true, "keep_days": outbox.ShareKeepDays,
			"share_usage": outbox.ShareUsage(d.DataDir, id), "files": l.Files,
		}, nil
	}
	return map[string]any{"dir": l.Dir, "ttl_secs": outbox.TTLSecs, "files": l.Files}, nil
}

func withAgyImages(body map[string]any, extra []map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	files, ok := v["files"].([]any)
	if !ok {
		return v, nil
	}
	for _, e := range extra {
		files = append(files, e)
	}
	sort.SliceStable(files, func(i, j int) bool {
		a, b := files[i], files[j]
		return outbox.ListOrderLess(int64(landedOf(a)), int64(modifiedOf(a)), int64(landedOf(b)), int64(modifiedOf(b)), nameOf(a), nameOf(b))
	})
	v["files"] = files
	return v, nil
}

func uintField(m map[string]any, key string) (uint64, bool) {
	switch n := m[key].(type) {
	case json.Number:
		u, err := strconv.ParseUint(n.String(), 10, 64)
		if err != nil {
			return 0, false
		}
		return u, true
	case uint64:
		return n, true
	case int64:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	}
	return 0, false
}

func landedOf(entry any) uint64 {
	m, ok := entry.(map[string]any)
	if !ok {
		return 0
	}
	if u, ok := uintField(m, "landed"); ok {
		return u
	}
	u, _ := uintField(m, "modified")
	return u
}

func modifiedOf(entry any) uint64 {
	m, ok := entry.(map[string]any)
	if !ok {
		return 0
	}
	u, _ := uintField(m, "modified")
	return u
}

func nameOf(entry any) string {
	m, ok := entry.(map[string]any)
	if !ok {
		return ""
	}
	s, _ := m["name"].(string)
	return s
}

func fileLive(w http.ResponseWriter, r *http.Request, d deps.Deps, env outboxremote.Env, id string) {
	requested, ok := lastParam(r, "path")
	if !ok {
		writeRemoteErr(w, pathRequired())
		return
	}
	inline := inlineRequested(r)
	if sha, ext, ok := outbox.AgyOutboxName(requested); ok {
		serveAgyImage(w, r, d, id, sha, ext, inline)
		return
	}
	target, err := outboxremote.ResolveTarget(r.Context(), env, id)
	if err != nil {
		writeRemoteErr(w, err)
		return
	}
	if target != nil {
		var dl *outboxremote.Download
		if spec, ok := outbox.ParseRangeSpec(r.Header.Get("Range")); ok {
			dl, err = outboxremote.FileRange(r.Context(), target, requested, inline, spec, r.Header.Get("If-Range"))
		} else {
			dl, err = outboxremote.File(r.Context(), target, requested, inline)
		}
		if err != nil {
			writeRemoteErr(w, err)
			return
		}
		_ = dl.Write(w)
		return
	}
	if _, ok := outbox.DirFor(d.DataDir, id); !ok {
		writeRemoteErr(w, lcNotFound("bot"))
		return
	}
	f, name, ok := outbox.OpenDownload(d.DataDir, id, requested)
	if !ok {
		writeRemoteErr(w, lcNotFound("file"))
		return
	}
	defer f.Close()
	size, err := outbox.CheckDownload(f)
	if err != nil {
		var big outbox.TooLarge
		if errors.As(err, &big) {
			writeRemoteErr(w, ports.NewLcConflict("file_too_large", map[string]any{"reason": "file_too_large", "size": big.Size, "max": outbox.MaxBytes}))
			return
		}
		writeRemoteErr(w, lcNotFound("file"))
		return
	}
	serveLocalFile(w, r, f, name, size, inline)
}

func writeDownloadHeaders(w http.ResponseWriter, mime, name string, size int64, inline bool) {
	setDownloadHeaders(w.Header(), mime, name, size, inline)
	w.WriteHeader(http.StatusOK)
}

func setDownloadHeaders(h http.Header, mime, name string, size int64, inline bool) {
	h.Set("Content-Type", mime)
	h.Set("Content-Disposition", outbox.ContentDisposition(name, inline))
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if inline {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	}
}

func serveAgyImage(w http.ResponseWriter, r *http.Request, d deps.Deps, id, sha, ext string, inline bool) {
	img, found, err := agyimages.OutboxFile(r.Context(), d.DB, id, sha, ext, time.Now().Unix())
	if err != nil || !found {
		writeRemoteErr(w, lcNotFound("file"))
		return
	}
	data, ok := readAgyImage(img.Path)
	if !ok {
		writeRemoteErr(w, lcNotFound("file"))
		return
	}
	writeDownloadHeaders(w, img.Mime, img.Name, int64(len(data)), inline && outbox.IsInlineAllowed(img.Name))
	_, _ = w.Write(data)
}

func readAgyImage(path string) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, outbox.MaxBytes+1))
	if err != nil || len(data) > outbox.MaxBytes {
		return nil, false
	}
	return data, true
}

func removeLive(w http.ResponseWriter, r *http.Request, d deps.Deps, env outboxremote.Env, id string) {
	requested, ok := lastParam(r, "path")
	if !ok {
		writeRemoteErr(w, pathRequired())
		return
	}
	if _, ok := outbox.DirFor(d.DataDir, id); !ok {
		writeRemoteErr(w, lcNotFound("bot"))
		return
	}
	parts, ok := outbox.DeletablePath(d.DataDir, id, requested)
	if !ok {
		writeRemoteErr(w, outboxremote.Invalid())
		return
	}
	if sha, ext, ok := outbox.AgyOutboxName(requested); ok {
		removeAgyImage(w, r, d, id, sha, ext)
		return
	}
	target, err := outboxremote.ResolveTarget(r.Context(), env, id)
	if err != nil {
		writeRemoteErr(w, err)
		return
	}
	if target != nil {
		if err := outboxremote.Delete(r.Context(), target, requested); err != nil {
			writeRemoteErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := outbox.DeleteFromOutbox(d.DataDir, id, parts); err != nil {
		writeRemoteErr(w, deleteFailure(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func deleteFailure(err error) error {
	switch {
	case errors.Is(err, outbox.ErrGone):
		return outboxremote.Gone()
	case errors.Is(err, outbox.ErrInvalid):
		return outboxremote.Invalid()
	case errors.Is(err, outbox.ErrChanged):
		return outboxremote.Changed()
	}
	return lcUpstream(rustio.Format(err))
}

func alreadyGone(attachmentID string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{"error": "not_found", "reason": "outbox_file_gone", "attachment_id": attachmentID}}
}

func removeAgyImage(w http.ResponseWriter, r *http.Request, d deps.Deps, id, sha, ext string) {
	if d.LiveStore == nil {
		writeRemoteErr(w, lcUpstream(db.ErrStoreNotOpen.Error()))
		return
	}
	var attachmentID string
	var refused error
	err := d.LiveStore.Write(r.Context(), func(q db.CoreConn) error {
		row, err := agyimages.OutboxRowFor(r.Context(), q, id, sha, ext)
		if errors.Is(err, agyimages.ErrOutboxImageGone) {
			refused = outboxremote.Gone()
			return errRollback
		}
		if err != nil {
			return err
		}
		if row.LocalPath == "" {
			refused = alreadyGone(row.AttachmentID)
			return errRollback
		}
		filename := "agy-" + sha + "." + ext
		if row.LocalPath != filepath.Join(d.DataDir, "attachments", id, filename) {
			refused = outboxremote.Invalid()
			return errRollback
		}
		if err := agyimages.ClearLocalPath(r.Context(), q, row.AttachmentID); err != nil {
			return err
		}
		switch derr := outbox.DeleteAttachment(d.DataDir, id, filename); {
		case derr == nil:
			attachmentID = row.AttachmentID
			return nil
		case errors.Is(derr, outbox.ErrGone):
			refused = alreadyGone(row.AttachmentID)
			return nil
		default:
			refused = deleteFailure(derr)
			return errRollback
		}
	})
	if err != nil && !errors.Is(err, errRollback) {
		writeRemoteErr(w, lcUpstream(err.Error()))
		return
	}
	if refused != nil {
		writeRemoteErr(w, refused)
		return
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"attachment_id": attachmentID})
}

func imageLive(w http.ResponseWriter, r *http.Request, d deps.Deps, id string) {
	requested, ok := lastParam(r, "path")
	if !ok {
		writeRemoteErr(w, pathRequired())
		return
	}
	p, found := lookupPlaceAny(d, r, id)
	if !found {
		writeRemoteErr(w, lcNotFound("bot"))
		return
	}
	if p.host != localHost {
		writeRemoteErr(w, lcNotFound("image"))
		return
	}
	f, mime, ok := outbox.ResolveImage(p.path, strings.TrimSpace(p.cwd), requested)
	if !ok {
		writeRemoteErr(w, lcNotFound("image"))
		return
	}
	data, ok := outbox.ReadImage(f)
	f.Close()
	if !ok {
		writeRemoteErr(w, lcNotFound("image"))
		return
	}
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("Cache-Control", "private, no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
