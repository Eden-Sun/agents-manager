package portal

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

const (
	DownloadSlots     = 8
	DownloadsPerShare = 2
	downloadChunk     = 64 * 1024
)

type FileResult int

const (
	FileUnavailable FileResult = iota
	FileOpened
	FileNotFound
	FileTooLarge
	FileBusy
	FileNotWired
)

type ShareDownload struct {
	Name   string
	Len    uint64
	Head   []byte
	Body   io.Reader
	Idle   bool
	closer func()
	embed  svgEmbed
}

func newDownload(name string, n uint64, head []byte, body io.Reader, idle bool, closeFn func() error) *ShareDownload {
	return &ShareDownload{Name: name, Len: n, Head: head, Body: body, Idle: idle, closer: sync.OnceFunc(func() { _ = closeFn() })}
}

func (d *ShareDownload) Close() {
	if d != nil && d.closer != nil {
		d.closer()
	}
}

func (d ShareDownload) String() string {
	return "ShareDownload{" + strconv.Itoa(len(d.Name)) + " " + strconv.FormatUint(d.Len, 10) + " " + strconv.Itoa(len(d.Head)) + "}"
}
func (d ShareDownload) GoString() string     { return d.String() }
func (d ShareDownload) LogValue() slog.Value { return slog.StringValue(d.String()) }

func InlineImage(name string) (string, bool) {
	ext := path.Ext(name)
	if ext == "" {
		return "", false
	}
	switch asciiLower(ext[1:]) {
	case "svg":
		return "image/svg+xml", true
	case "png":
		return "image/png", true
	case "jpg", "jpeg":
		return "image/jpeg", true
	case "gif":
		return "image/gif", true
	case "webp":
		return "image/webp", true
	}
	return "", false
}

func downloadNameOK(name string) bool {
	if name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") {
		return false
	}
	for _, r := range name {
		if isControl(r) {
			return false
		}
	}
	return true
}

func (p *Portal) file(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	name := r.PathValue("name")
	botID, g, ok := p.authorizedBot(w, r, token)
	if !ok {
		return
	}
	g.Unlock()
	raceHit("share_io_after_authority_released", botID)
	if !downloadNameOK(name) {
		notFound(w)
		return
	}
	share, ok := p.shareDownloads.TryAcquire(botID)
	if !ok {
		tooMany(w, 5, "download")
		return
	}
	defer share.Release()
	global, ok := p.downloads.TryAcquire()
	if !ok {
		tooMany(w, 5, "download")
		return
	}
	defer global.Release()
	dl, res := p.d.Env.OpenShareFile(r.Context(), botID, name)
	switch res {
	case FileOpened:
	case FileTooLarge:
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "too_large"})
		return
	case FileNotFound:
		notFound(w)
		return
	case FileBusy:
		tooMany(w, 5, "download")
		return
	case FileNotWired:
		notWired(w, "share host")
		return
	case FileUnavailable:
		slog.Warn("share outbox download unavailable", "bot", botID)
		unavailable(w)
		return
	default:
		slog.Warn("share outbox download unavailable", "bot", botID)
		unavailable(w)
		return
	}
	defer dl.Close()
	dl, ok = p.embedSVG(r.Context(), name, dl)
	if !ok {
		slog.Warn("share outbox download unavailable", "bot", botID)
		unavailable(w)
		return
	}
	defer dl.Close()
	h := w.Header()
	h.Set("Content-Type", outbox.MimeOf(dl.Name))
	h.Set("Content-Disposition", outbox.ContentDisposition(dl.Name, false))
	h.Set("Content-Length", strconv.FormatUint(dl.Len, 10))
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if q, _, _ := singleQuery(r, "inline"); q == "1" {
		if mime, ok := InlineImage(name); ok {
			h.Set("Content-Type", mime)
			h.Set("Content-Disposition", outbox.ContentDisposition(name, true))
			h.Set("Content-Security-Policy", InlineImageCSP)
		}
	}
	w.WriteHeader(http.StatusOK)
	if !p.sendExact(r.Context(), w, dl) {
		panic(http.ErrAbortHandler)
	}
}

func (p *Portal) sendExact(ctx context.Context, w io.Writer, dl *ShareDownload) bool {
	stop := context.AfterFunc(ctx, dl.Close)
	defer stop()
	var idle *time.Timer
	if dl.Idle {
		idle = time.AfterFunc(p.streamIdle, dl.Close)
		defer idle.Stop()
	}
	remaining := dl.Len
	head := dl.Head
	if uint64(len(head)) > remaining {
		head = head[:remaining]
	}
	if len(head) > 0 {
		if _, err := w.Write(head); err != nil {
			return false
		}
		remaining -= uint64(len(head))
	}
	buf := make([]byte, min(remaining, downloadChunk))
	for remaining > 0 {
		if idle != nil {
			idle.Reset(p.streamIdle)
		}
		n, err := dl.Body.Read(buf[:min(remaining, uint64(len(buf)))])
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return false
			}
			remaining -= uint64(n)
		}
		if remaining == 0 {
			break
		}
		if err != nil {
			return false
		}
		if n == 0 && err == nil {
			continue
		}
	}
	return true
}

func (a SiteAttachments) OpenShareFile(ctx context.Context, botID, name string) (*ShareDownload, FileResult) {
	if a.Store == nil || a.Sites == nil {
		return nil, FileUnavailable
	}
	site, err := admin.Resolve(ctx, a.Sites, botID)
	switch {
	case errors.Is(err, admin.ErrNotShareBot):
	case errors.Is(err, admin.ErrNotWired):
		return nil, FileNotWired
	case err != nil:
		return nil, FileUnavailable
	case site.Remote != nil:
		f, err := site.Remote.OutboxStream(ctx, name, outbox.MaxBytes)
		switch {
		case err == nil:
			dl := newDownload(name, f.Len, f.Head, f.Body, true, f.Close)
			dl.embed = remoteSVGEmbed(site.Remote)
			return dl, FileOpened
		case errors.Is(err, admin.ErrFileNotFound):
			return nil, FileNotFound
		case errors.Is(err, admin.ErrFileTooLarge):
			return nil, FileTooLarge
		case errors.Is(err, admin.ErrFileBusy):
			return nil, FileBusy
		default:
			return nil, FileUnavailable
		}
	}
	f, stored, size, res := outbox.OpenShareFile(a.DataDir, botID, name)
	switch res {
	case outbox.ShareFileOK:
		dl := newDownload(stored, uint64(size), nil, f, false, f.Close)
		dl.embed = a.localSVGEmbed(botID)
		return dl, FileOpened
	case outbox.ShareFileNotFound:
		return nil, FileNotFound
	case outbox.ShareFileTooLarge:
		return nil, FileTooLarge
	case outbox.ShareFileUnavailable:
		return nil, FileUnavailable
	default:
		return nil, FileUnavailable
	}
}
