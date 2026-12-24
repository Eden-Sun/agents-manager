package preview

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	FilePrefix   = "/__agm_file/"
	maxFileBytes = 64 << 20
)

type FileSource interface {
	OpenFile(ctx context.Context, botID, rel string) (io.ReadCloser, string, error)
}

type fileSession struct {
	botID string
	seen  time.Time
}

func (s *fileSession) expired(now time.Time) bool {
	return now.Sub(s.seen) >= sessionIdle
}

func (p *Proxy) SetFileSource(src FileSource) {
	p.files = src
}

func (p *Proxy) ProbeFile(ctx context.Context, botID, rel string) error {
	if p.files == nil {
		return upstreamErr("file source not wired")
	}
	body, _, err := p.files.OpenFile(ctx, botID, rel)
	if err != nil {
		return err
	}
	body.Close()
	return nil
}

func (p *Proxy) IssueFileTicket(botID, rel string) (string, bool) {
	if p.files == nil || botID == "" || rel == "" {
		return "", false
	}
	sid := p.randomToken()
	tok := p.randomToken()
	now := p.now()
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	for k, v := range p.st.fileSessions {
		if v.expired(now) {
			delete(p.st.fileSessions, k)
		}
	}
	for len(p.st.fileSessions) >= maxSessions {
		victim := ""
		var oldest *fileSession
		for k, v := range p.st.fileSessions {
			if oldest == nil || v.seen.Before(oldest.seen) {
				victim, oldest = k, v
			}
		}
		if oldest == nil {
			break
		}
		delete(p.st.fileSessions, victim)
	}
	p.st.fileSessions[sid] = &fileSession{botID: botID, seen: now}
	for k, v := range p.st.tickets {
		if !now.Before(v.expires) {
			delete(p.st.tickets, k)
		}
	}
	p.st.tickets[tok] = ticket{botID: botID, fileSession: sid, fileRel: rel, expires: now.Add(TicketTTL)}
	return tok, true
}

func (p *Proxy) takeFileTicket(tok string) (sid, rel string, isFile, ok bool) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	k, found := p.st.tickets[tok]
	if !found || k.fileSession == "" {
		return "", "", false, false
	}
	delete(p.st.tickets, tok)
	if !p.now().Before(k.expires) {
		return "", "", true, false
	}
	fs, live := p.st.fileSessions[k.fileSession]
	if !live || fs.expired(p.now()) {
		if live {
			delete(p.st.fileSessions, k.fileSession)
		}
		return "", "", true, false
	}
	fs.seen = p.now()
	return k.fileSession, k.fileRel, true, true
}

func filePlain(w http.ResponseWriter, status int, msg string) {
	h := w.Header()
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	plain(w, status, msg)
}

func fileGone(w http.ResponseWriter) {
	filePlain(w, http.StatusNotFound, "這個檔案已經過期或被刪掉了，請回到 AG Man 重新開啟。")
}

func fileErrPage(w http.ResponseWriter, err error) {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		reason, _ := lc.Body["reason"].(string)
		switch {
		case lc.Kind == ports.LcConflict && reason == "file_too_large":
			filePlain(w, http.StatusNotFound, "這個檔案太大了，超過上限，請回 AG Man 用下載，或請 bot 換個小一點的。")
			return
		case lc.Kind == ports.LcUpstream || lc.Kind == ports.LcUnavailable || reason == "outbox_remote_unreachable":
			filePlain(w, http.StatusBadGateway, "連不上這個檔案所在的遠端主機，請稍後回 AG Man 再試一次。")
			return
		}
	}
	fileGone(w)
}

var filePageMimes = map[string]string{
	"js":   "text/javascript; charset=utf-8",
	"mjs":  "text/javascript; charset=utf-8",
	"css":  "text/css; charset=utf-8",
	"svg":  "image/svg+xml",
	"json": "application/json",
	"map":  "application/json",
	"wasm": "application/wasm",
	"woff": "font/woff",
	"woff2": "font/woff2",
	"ttf":  "font/ttf",
	"otf":  "font/otf",
	"eot":  "application/vnd.ms-fontobject",
	"png":  "image/png",
	"jpg":  "image/jpeg",
	"jpeg": "image/jpeg",
	"gif":  "image/gif",
	"webp": "image/webp",
	"avif": "image/avif",
	"ico":  "image/x-icon",
	"bmp":  "image/bmp",
	"mp3":  "audio/mpeg",
	"wav":  "audio/wav",
	"ogg":  "audio/ogg",
	"flac": "audio/flac",
	"m4a":  "audio/mp4",
	"mp4":  "video/mp4",
	"webm": "video/webm",
	"mov":  "video/quicktime",
}

func filePageMime(rel string) (string, bool) {
	i := strings.LastIndex(rel, ".")
	if i < 0 {
		return "", false
	}
	ct, ok := filePageMimes[strings.ToLower(rel[i+1:])]
	return ct, ok
}

func isHTMLRel(rel string) bool {
	lower := strings.ToLower(rel)
	return strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm")
}

func escapedRel(rel string) string {
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func (p *Proxy) serveFile(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, FilePrefix)
	sid, rel, found := strings.Cut(rest, "/")
	if !found || sid == "" || rel == "" {
		fileGone(w)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		plain(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	now := p.now()
	p.st.mu.Lock()
	botID := ""
	fs, live := p.st.fileSessions[sid]
	if live && fs.expired(now) {
		delete(p.st.fileSessions, sid)
		live = false
	}
	if live {
		fs.seen = now
		botID = fs.botID
	}
	p.st.mu.Unlock()
	if !live || p.files == nil {
		fileGone(w)
		return
	}
	body, mime, err := p.files.OpenFile(r.Context(), botID, rel)
	if err != nil {
		fileErrPage(w, err)
		return
	}
	if body == nil {
		fileGone(w)
		return
	}
	defer body.Close()
	h := w.Header()
	ct := strings.TrimSpace(mime)
	if isHTMLRel(rel) {
		ct = "text/html; charset=utf-8"
	} else if pageCT, ok := filePageMime(rel); ok {
		ct = pageCT
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	h.Set("Content-Type", ct)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = io.Copy(w, io.LimitReader(body, maxFileBytes+1))
	}
}
