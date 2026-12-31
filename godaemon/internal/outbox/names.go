package outbox

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type Usage struct {
	Bytes     uint64
	Files     uint64
	Truncated bool
}

type Listing struct {
	Dir   string
	Files []map[string]any
}

const (
	TTLSecs        = 3600
	MaxEntries     = 300
	MaxBytes       = 64 * 1024 * 1024
	MaxImageBytes  = 20 * 1024 * 1024
	walkMaxEntries = 200000
	walkMaxDepth   = 32
)

func validBotID(botID string) bool {
	if botID == "" {
		return false
	}
	for i := 0; i < len(botID); i++ {
		if !isAlnum(botID[i]) {
			return false
		}
	}
	return true
}

func DirFor(dataDir, botID string) (string, bool) {
	if !validBotID(botID) {
		return "", false
	}
	return filepath.Join(dataDir, "outbox", botID), true
}

func ExpiredDirFor(dataDir, botID string) (string, bool) {
	if !validBotID(botID) {
		return "", false
	}
	return filepath.Join(dataDir, "outbox-expired", botID), true
}

const DefaultExpiredKeepDays = 7

func ExpiredKeepDaysOrDefault(n int) int {
	if n < 1 {
		return DefaultExpiredKeepDays
	}
	if n > 36500 {
		return 36500
	}
	return n
}

type ExpiredFile struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	ExpiredAt int64  `json:"expired_at"`
	DeleteAt  int64  `json:"delete_at"`
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func withheldName(name string) bool {
	if strings.HasPrefix(name, ".") {
		return true
	}
	if strings.Contains(name, ".sqlite") || strings.HasSuffix(name, ".db") || strings.Contains(name, ".db-") || strings.Contains(name, ".db.") {
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".ppk", ".kdbx", ".env", ".token", ".keychain", ".keychain-db"} {
		if strings.HasSuffix(name, ext) {
			return true
		}
	}
	switch name {
	case "auth.json", "credentials.json", "application_default_credentials.json", "hosts.yml", "ui-token":
		return true
	}
	for _, k := range []string{"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa"} {
		if strings.HasPrefix(name, k) {
			return true
		}
	}
	return false
}

func contentIsWithheld(head []byte) bool {
	if len(head) > 64 {
		head = head[:64]
	}
	if bytes.HasPrefix(head, []byte("SQLite format 3\x00")) {
		return true
	}
	return bytes.HasPrefix(head, []byte("-----BEGIN")) && bytes.Contains(head, []byte("PRIVATE KEY"))
}

func safeComponents(rel string) ([]string, bool) {
	if rel == "" || strings.ContainsRune(rel, 0) {
		return nil, false
	}
	var out []string
	for i, part := range strings.Split(rel, "/") {
		switch part {
		case "":
		case ".":
			if i == 0 {
				return nil, false
			}
		case "..":
			return nil, false
		default:
			out = append(out, part)
		}
	}
	return out, len(out) > 0
}

func safeOutboxPath(root, requested string) ([]string, bool) {
	if requested == "" {
		return nil, false
	}
	rel := requested
	if strings.HasPrefix(requested, "/") {
		if !strings.HasPrefix(requested, root+"/") {
			return nil, false
		}
		rel = requested[len(root)+1:]
	}
	parts, ok := safeComponents(rel)
	if !ok || len(parts) > walkMaxDepth+1 {
		return nil, false
	}
	for _, c := range parts {
		if strings.HasPrefix(c, ".") || withheldName(asciiLower(c)) {
			return nil, false
		}
	}
	return parts, true
}

func extOf(name string) string {
	i := strings.LastIndex(name, ".")
	if i <= 0 {
		return ""
	}
	return name[i+1:]
}

func MimeOf(name string) string {
	switch asciiLower(extOf(name)) {
	case "txt", "log", "md", "csv", "tsv":
		return "text/plain; charset=utf-8"
	case "json":
		return "application/json"
	case "png":
		return "image/png"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	case "pdf":
		return "application/pdf"
	case "mp4":
		return "video/mp4"
	case "wav":
		return "audio/wav"
	case "mp3":
		return "audio/mpeg"
	case "m4a":
		return "audio/mp4"
	case "aac":
		return "audio/aac"
	case "ogg", "oga", "opus":
		return "audio/ogg"
	case "flac":
		return "audio/flac"
	case "weba":
		return "audio/webm"
	case "xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case "docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case "pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case "zip":
		return "application/zip"
	}
	return "application/octet-stream"
}

func imageMime(name string) (string, bool) {
	switch asciiLower(extOf(name)) {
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

var inlinePreview = map[string]bool{
	"pdf": true, "mp4": true,
	"wav": true, "mp3": true, "m4a": true, "aac": true, "ogg": true, "oga": true, "opus": true, "flac": true, "weba": true,
	"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true,
	"txt": true, "log": true, "md": true, "csv": true, "tsv": true, "json": true,
}

func IsInlineAllowed(name string) bool {
	return inlinePreview[asciiLower(extOf(name))]
}

func ContentDisposition(name string, inline bool) string {
	kind := "attachment"
	if inline {
		kind = "inline"
	}
	var safe strings.Builder
	for _, r := range name {
		if r < utf8.RuneSelf && (isAlnum(byte(r)) || r == '-' || r == '_' || r == '.') {
			safe.WriteRune(r)
		} else {
			safe.WriteByte('_')
		}
	}
	var encoded strings.Builder
	for i := 0; i < len(name); i++ {
		b := name[i]
		if isAlnum(b) || b == '-' || b == '_' || b == '.' || b == '~' {
			encoded.WriteByte(b)
		} else {
			encoded.WriteString("%" + upperHex2(b))
		}
	}
	return kind + `; filename="` + safe.String() + `"; filename*=UTF-8''` + encoded.String()
}

func percentDecode(s string) (string, bool) {
	if !strings.Contains(s, "%") {
		return "", false
	}
	b := []byte(s)
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		if b[i] == '%' && i+2 < len(b) {
			h, okh := hexVal(b[i+1])
			l, okl := hexVal(b[i+2])
			if okh && okl {
				out = append(out, h*16+l)
				i += 3
				continue
			}
		}
		out = append(out, b[i])
		i++
	}
	if !utf8.Valid(out) {
		return "", false
	}
	return string(out), true
}

func isAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func upperHex2(b byte) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[b>>4], digits[b&0xf]})
}

const AgyOutboxPrefix = "agy-images/"

func AgyOutboxName(requested string) (sha, ext string, ok bool) {
	rest, found := strings.CutPrefix(requested, AgyOutboxPrefix)
	if !found {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, '.')
	if i < 0 {
		return "", "", false
	}
	sha, ext = rest[:i], rest[i+1:]
	if len(sha) != 64 {
		return "", "", false
	}
	for j := 0; j < len(sha); j++ {
		c := sha[j]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", "", false
		}
	}
	switch ext {
	case "jpg", "png", "gif", "webp":
		return sha, ext, true
	}
	return "", "", false
}

type TooLarge struct {
	Size int64
}

func (e TooLarge) Error() string { return "file too large" }

const (
	ShareKeepDays        = 14
	ShareCapBytes uint64 = 500 * 1024 * 1024
	ShareCapFiles uint64 = 1000
)

func shareUsageJSON(u Usage) map[string]any {
	return map[string]any{
		"bytes":     u.Bytes,
		"files":     u.Files,
		"truncated": u.Truncated,
		"cap":       map[string]any{"bytes": ShareCapBytes, "files": ShareCapFiles},
		"keep_days": ShareKeepDays,
	}
}

var (
	ErrGone    = errors.New("outbox file gone")
	ErrInvalid = errors.New("outbox path untrusted")
	ErrChanged = errors.New("outbox file changed")
)

func DeletablePath(dataDir, botID, requested string) ([]string, bool) {
	root, ok := DirFor(dataDir, botID)
	if !ok || !strictRelative(requested) {
		return nil, false
	}
	return safeOutboxPath(root, requested)
}

func strictRelative(requested string) bool {
	if strings.HasPrefix(requested, "/") {
		return false
	}
	for _, part := range strings.Split(requested, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
