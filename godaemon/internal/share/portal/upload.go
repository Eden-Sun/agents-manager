package portal

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

const (
	MaxUpload                     = 25 * 1024 * 1024
	UploadsPerMin                 = 40
	InboxMaxBytes          uint64 = 200 * 1024 * 1024
	InboxMaxFiles                 = 300
	UploadSlots                   = 2
	UploadInflightPerShare        = 4
	UploadQueueMax                = 64
	UlidPrefixBytes               = 27
	CleanNameMaxBytes             = StoredNameMaxBytes - UlidPrefixBytes
	uploadBodyLimit               = MaxUpload + 64*1024
	defaultUploadWait             = 60 * time.Second
	UploadReadTimeout             = 5 * time.Minute
)

var ole2Magic = []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")

type InboxResult int

const (
	InboxUnavailable InboxResult = iota
	InboxWritten
	InboxFull
	InboxNotWired
)

func isRustAlnum(r rune) bool {
	return unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.Other_Alphabetic, r) || unicode.IsNumber(r)
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\f' || b == '\r'
}

func legacyXLSText(data []byte) bool {
	if bytes.HasPrefix(data, []byte("\xff\xfe")) || bytes.HasPrefix(data, []byte("\xfe\xff")) {
		return true
	}
	body := bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	for _, b := range body {
		if isASCIIWhitespace(b) {
			continue
		}
		if b == '<' {
			return bytes.IndexByte(body, 0) < 0
		}
		break
	}
	return utf8.Valid(body) && bytes.IndexByte(body, 0) < 0
}

func ClassifyUpload(name string, data []byte) (string, string) {
	ext := ""
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		ext = asciiLower(name[i+1:])
	}
	starts := func(m string) bool { return bytes.HasPrefix(data, []byte(m)) }
	text := utf8.Valid(data) && bytes.IndexByte(data, 0) < 0
	var ok bool
	var mime string
	switch ext {
	case "png":
		ok, mime = starts("\x89PNG\r\n\x1a\n"), "image/png"
	case "jpg", "jpeg":
		ok, mime = starts("\xff\xd8\xff"), "image/jpeg"
	case "gif":
		ok, mime = starts("GIF87a") || starts("GIF89a"), "image/gif"
	case "webp":
		ok, mime = starts("RIFF") && len(data) >= 12 && string(data[8:12]) == "WEBP", "image/webp"
	case "pdf":
		ok, mime = starts("%PDF-"), "application/pdf"
	case "docx":
		ok, mime = core.ValidFor(data, "word/document.xml"), "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case "xlsx":
		ok, mime = core.ValidFor(data, "xl/workbook.xml"), "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case "pptx":
		ok, mime = core.ValidFor(data, "ppt/presentation.xml"), "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case "xls":
		ok, mime = bytes.HasPrefix(data, ole2Magic) || legacyXLSText(data), "application/vnd.ms-excel"
	case "doc":
		ok, mime = bytes.HasPrefix(data, ole2Magic), "application/msword"
	case "ppt":
		ok, mime = bytes.HasPrefix(data, ole2Magic), "application/vnd.ms-powerpoint"
	case "txt", "md", "csv", "tsv", "json", "xml", "yaml", "yml", "log", "html", "htm", "py", "js", "ts", "rs", "go",
		"java", "c", "h", "cpp", "sql":
		ok, mime = text, "text/plain"
	default:
		return "", "unsupported_type"
	}
	if !ok {
		return "", "content_mismatch"
	}
	return mime, ""
}

func CleanUploadName(raw string) (string, bool) {
	base := raw
	if i := strings.LastIndexAny(raw, "/\\"); i >= 0 {
		base = raw[i+1:]
	}
	base = trimRust(base)
	var b strings.Builder
	for _, r := range base {
		if isControl(r) {
			continue
		}
		if isRustAlnum(r) || strings.ContainsRune("._- ()", r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	cleaned := trimRust(b.String())
	hasAlnum := false
	for _, r := range cleaned {
		if isRustAlnum(r) {
			hasAlnum = true
			break
		}
	}
	if cleaned == "" || strings.HasPrefix(cleaned, ".") || !hasAlnum || utf8.RuneCountInString(cleaned) > 120 || len(cleaned) > CleanNameMaxBytes {
		return "", false
	}
	if outbox.WithheldName(cleaned) {
		return "", false
	}
	return cleaned, true
}

func (s *Semaphore) AcquireWithin(ctx context.Context, d time.Duration) (*Permit, bool) {
	if p, ok := s.TryAcquire(); ok {
		return p, true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case s.ch <- struct{}{}:
		return &Permit{s: s}, true
	case <-t.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

func (p *Portal) uploadAdmission(w http.ResponseWriter, r *http.Request, token string) (string, func(), bool) {
	botID, ok := p.botFor(w, r, token)
	if !ok {
		return "", nil, false
	}
	raceHit("share_upload_after_bot_for", botID)
	share, ok := p.shareUploads.TryAcquire(botID)
	if !ok {
		tooMany(w, 5, "upload_per_share")
		return "", nil, false
	}
	permit, ok := p.uploads.TryAcquire()
	if !ok {
		queued, ok := p.uploadQueue.TryAcquire()
		if !ok {
			share.Release()
			tooMany(w, 5, "upload")
			return "", nil, false
		}
		permit, ok = p.uploads.AcquireWithin(r.Context(), p.uploadWait)
		queued.Release()
		if !ok {
			share.Release()
			tooMany(w, 5, "upload")
			return "", nil, false
		}
	}
	release := func() {
		permit.Release()
		share.Release()
	}
	if wait, limited := p.limits.Take(botID, "upload", UploadsPerMin, time.Minute); limited {
		release()
		tooMany(w, wait, "upload")
		return "", nil, false
	}
	return botID, release, true
}

func lastQuery(raw, key string) (string, bool) {
	vals, _ := url.ParseQuery(raw)
	v, ok := vals[key]
	if !ok || len(v) == 0 {
		return "", false
	}
	return v[len(v)-1], true
}

func (p *Portal) upload(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	botID, release, ok := p.uploadAdmission(w, r, token)
	if !ok {
		return
	}
	defer release()
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(UploadReadTimeout))
	body, err := io.ReadAll(io.LimitReader(r.Body, uploadBodyLimit+1))
	_ = rc.SetReadDeadline(time.Time{})
	if err != nil {
		http.Error(w, "Failed to buffer the request body", http.StatusBadRequest)
		return
	}
	if len(body) > uploadBodyLimit {
		http.Error(w, "length limit exceeded", http.StatusRequestEntityTooLarge)
		return
	}
	contentType := ""
	if cts := r.Header.Values("Content-Type"); len(cts) > 0 && httpx.HeaderTextOK(cts[0]) {
		contentType = cts[0]
	}
	var rawName string
	var hasName bool
	data := body
	if strings.HasPrefix(asciiLower(contentType), "multipart/") {
		name, part, err := core.FilePart(contentType, body)
		if err != nil {
			bad(w, err.Error(), "上傳的格式不對：要 multipart/form-data 的 file 欄位")
			return
		}
		rawName, hasName, data = name, true, part
	} else {
		rawName, hasName = lastQuery(r.URL.RawQuery, "name")
	}
	if len(data) == 0 {
		bad(w, "empty", "檔案是空的")
		return
	}
	if len(data) > MaxUpload {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "too_large", "max": MaxUpload})
		return
	}
	var name string
	if hasName {
		name, hasName = CleanUploadName(rawName)
	}
	if !hasName {
		bad(w, "bad_name", "檔名不能用（隱藏檔、金鑰／資料庫類的檔名、或太長）")
		return
	}
	mime, reason := ClassifyUpload(name, data)
	if reason != "" {
		message := "這種檔案沒辦法傳（可傳文字、圖片、PDF、Office）"
		if reason == "content_mismatch" {
			message = "檔案內容跟副檔名對不上"
		}
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "unsupported", "reason": reason, "message": message})
		return
	}
	raceHit("share_upload_before_authority_lock", botID+":"+name)
	g, f := p.authorityLock(r.Context(), token, botID)
	if f != authOK {
		writeAuthFail(w, f)
		return
	}
	defer g.Unlock()
	raceHit("share_upload_after_authority_lock", botID)
	stored := db.NewULID() + "-" + name
	switch p.d.Env.WriteInbox(r.Context(), botID, stored, data) {
	case InboxWritten:
		writeJSON(w, http.StatusOK, map[string]any{"id": stored, "name": name, "size": len(data), "mime": mime})
	case InboxFull:
		writeJSON(w, http.StatusInsufficientStorage, map[string]any{"error": "inbox_full", "message": "上傳空間滿了"})
	case InboxNotWired:
		notWired(w, "share host")
	case InboxUnavailable:
		unavailable(w)
	default:
		unavailable(w)
	}
}
