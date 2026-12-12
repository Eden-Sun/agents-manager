package portal

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const (
	sharePageFile     = "share.html"
	assetsDir         = "assets"
	assetsPrefix      = "/" + assetsDir + "/"
	minCompressBytes  = 512
	assetCacheControl = "public, max-age=31536000, immutable"
)

var assetTypes = map[string]string{
	".js":    "text/javascript",
	".css":   "text/css",
	".woff2": "font/woff2",
	".woff":  "application/font-woff",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".webp":  "image/webp",
	".ico":   "image/x-icon",
	".map":   "text/plain",
}

type webFile struct {
	data     []byte
	mime     string
	hash     string
	compress sync.Once
	gz       []byte
}

type Web struct {
	page   *webFile
	assets map[string]*webFile
}

func newWebFile(data []byte, mime string) *webFile {
	sum := sha256.Sum256(data)
	return &webFile{data: data, mime: mime, hash: hex.EncodeToString(sum[:16])}
}

func NewWeb(dist fs.FS) (*Web, error) {
	web := &Web{assets: map[string]*webFile{}}
	page, err := fs.ReadFile(dist, sharePageFile)
	if errors.Is(err, fs.ErrNotExist) {
		return web, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the embedded share page: %w", err)
	}
	names, err := assetNames(dist)
	if err != nil {
		return nil, err
	}
	web.page = newWebFile(page, "text/html")
	for queue := [][]byte{page}; len(queue) > 0; queue = queue[1:] {
		for _, name := range names {
			if web.assets[name] != nil || !bytes.Contains(queue[0], []byte(path.Base(name))) {
				continue
			}
			data, err := fs.ReadFile(dist, path.Join(assetsDir, name))
			if err != nil {
				return nil, fmt.Errorf("read the embedded share asset %s: %w", name, err)
			}
			web.assets[name] = newWebFile(data, assetTypes[path.Ext(name)])
			if ext := path.Ext(name); ext == ".js" || ext == ".css" {
				queue = append(queue, data)
			}
		}
	}
	return web, nil
}

func assetNames(dist fs.FS) ([]string, error) {
	var names []string
	err := fs.WalkDir(dist, assetsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == assetsDir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		name := strings.TrimPrefix(p, assetsDir+"/")
		if d.Type().IsRegular() && assetNameOK(name) {
			names = append(names, name)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the embedded share assets: %w", err)
	}
	return names, nil
}

func assetNameOK(name string) bool {
	return assetTypes[path.Ext(name)] != "" && !slices.ContainsFunc(strings.Split(name, "/"), func(seg string) bool {
		return seg == "" || seg[0] == '.'
	})
}

func (f *webFile) compressible() bool {
	return len(f.data) >= minCompressBytes && (strings.HasPrefix(f.mime, "text/") || f.mime == "image/svg+xml")
}

func (f *webFile) gzipped() []byte {
	f.compress.Do(func() {
		var out bytes.Buffer
		w, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
		if err == nil {
			_, err = w.Write(f.data)
		}
		if err == nil {
			err = w.Close()
		}
		if err != nil {
			slog.Warn("share asset was not compressed; serving it as it is", "error", err)
			return
		}
		f.gz = out.Bytes()
	})
	return f.gz
}

func acceptsGzip(h http.Header) bool {
	value := h.Get("Accept-Encoding")
	if !validHeaderText(value) {
		return false
	}
	for _, item := range strings.Split(value, ",") {
		name, params, _ := strings.Cut(item, ";")
		if asciiLower(trimRust(name)) != "gzip" {
			continue
		}
		refused := slices.ContainsFunc(strings.Split(params, ";"), func(p string) bool {
			raw, ok := strings.CutPrefix(trimRust(p), "q=")
			if !ok {
				return false
			}
			q, err := strconv.ParseFloat(trimRust(raw), 32)
			return err == nil && q <= 0
		})
		if !refused {
			return true
		}
	}
	return false
}

func noneMatch(h http.Header, etag string) bool {
	for _, v := range h.Values("If-None-Match") {
		if !validHeaderText(v) {
			continue
		}
		for _, t := range strings.Split(v, ",") {
			t = trimRust(t)
			if t == "*" || strings.TrimPrefix(t, "W/") == etag {
				return true
			}
		}
	}
	return false
}

func (f *webFile) serve(w http.ResponseWriter, r *http.Request) {
	body, etag, encoding := f.data, `"`+f.hash+`"`, ""
	if f.compressible() && acceptsGzip(r.Header) {
		if gz := f.gzipped(); gz != nil {
			body, etag, encoding = gz, `"`+f.hash+`-gzip"`, "gzip"
		}
	}
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Vary", "Accept-Encoding")
	if noneMatch(r.Header, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", f.mime)
	if encoding != "" {
		h.Set("Content-Encoding", encoding)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (p *Portal) asset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")
	if name == "" {
		notFound(w)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET,HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if p.d.Web == nil || p.d.Web.assets[name] == nil {
		notFound(w)
		return
	}
	p.d.Web.assets[name].serve(w, r)
}
