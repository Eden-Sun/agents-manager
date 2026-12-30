package webui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

const (
	minCompressBytes = 512
	immutable        = "public, max-age=31536000, immutable"
	revalidate       = "no-cache"
)

var mimeTypes = map[string]string{
	".html":        "text/html",
	".js":          "text/javascript",
	".mjs":         "text/javascript",
	".wasm":        "application/wasm",
	".css":         "text/css",
	".woff2":       "font/woff2",
	".woff":        "application/font-woff",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".webp":        "image/webp",
	".ico":         "image/x-icon",
	".map":         "text/plain",
	".json":        "application/json",
	".webmanifest": "application/manifest+json",
}

type file struct {
	data []byte
	mime string
	hash string
	once sync.Once
	gz   []byte
}

type Files struct {
	fsys   fs.FS
	loaded sync.Map
}

func NewFiles(fsys fs.FS) *Files { return &Files{fsys: fsys} }

func (f *Files) open(name string) *file {
	if hit, ok := f.loaded.Load(name); ok {
		return hit.(*file)
	}
	if !fs.ValidPath(name) {
		return nil
	}
	data, err := fs.ReadFile(f.fsys, name)
	if err != nil {
		return nil
	}
	mime, known := mimeTypes[strings.ToLower(path.Ext(name))]
	if !known {
		mime = "application/octet-stream"
	}
	sum := sha256.Sum256(data)
	kept, _ := f.loaded.LoadOrStore(name, &file{data: data, mime: mime, hash: hex.EncodeToString(sum[:16])})
	return kept.(*file)
}

func (f *file) gzipped() []byte {
	f.once.Do(func() {
		var out bytes.Buffer
		w, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
		if err != nil {
			return
		}
		if _, err := w.Write(f.data); err != nil || w.Close() != nil {
			return
		}
		f.gz = out.Bytes()
	})
	return f.gz
}

func (f *Files) Serve(w http.ResponseWriter, r *http.Request, name string) bool {
	found := f.open(name)
	if found == nil {
		return false
	}
	body, etag, encoded := found.data, `"`+found.hash+`"`, false
	if compressible(found.mime) && len(found.data) >= minCompressBytes && acceptsGzip(r.Header) {
		if gz := found.gzipped(); gz != nil {
			body, etag, encoded = gz, `"`+found.hash+`-gzip"`, true
		}
	}
	h := w.Header()
	h.Set("ETag", etag)
	if strings.HasPrefix(name, "assets/") {
		h.Set("Cache-Control", immutable)
	} else {
		h.Set("Cache-Control", revalidate)
	}
	h.Set("Vary", "Accept-Encoding")
	if ifNoneMatch(r.Header, etag) {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	h.Set("Content-Type", found.mime)
	if encoded {
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return true
}

func compressible(mime string) bool {
	switch mime {
	case "application/javascript", "application/json", "image/svg+xml":
		return true
	}
	return strings.HasPrefix(mime, "text/")
}

func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return true
}

func acceptsGzip(h http.Header) bool {
	value := h.Get("Accept-Encoding")
	if !visibleASCII(value) {
		return false
	}
	accepted := false
	for item := range strings.SplitSeq(value, ",") {
		parts := strings.Split(item, ";")
		if strings.ToLower(strings.TrimSpace(parts[0])) == "gzip" && !refused(parts[1:]) {
			accepted = true
		}
	}
	return accepted
}

func refused(params []string) bool {
	for _, p := range params {
		q, ok := strings.CutPrefix(strings.TrimSpace(p), "q=")
		if !ok {
			continue
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(q), 32); err == nil && v <= 0 {
			return true
		}
	}
	return false
}

func ifNoneMatch(h http.Header, etag string) bool {
	for _, v := range h.Values("If-None-Match") {
		if !visibleASCII(v) {
			continue
		}
		for tag := range strings.SplitSeq(v, ",") {
			tag = strings.TrimSpace(tag)
			if weak, ok := strings.CutPrefix(tag, "W/"); tag == "*" || tag == etag || ok && weak == etag {
				return true
			}
		}
	}
	return false
}
