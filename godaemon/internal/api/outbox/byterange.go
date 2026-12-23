package outbox

import (
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

type rangeKind int

const (
	rangeNone rangeKind = iota
	rangeOK
	rangeUnsatisfiable
)

func parseByteRange(header string, size int64) (start, length int64, kind rangeKind) {
	spec, ok := strings.CutPrefix(header, "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0, 0, rangeNone
	}
	first, last, ok := strings.Cut(strings.TrimSpace(spec), "-")
	if !ok || !allDigits(first) || !allDigits(last) || (first == "" && last == "") {
		return 0, 0, rangeNone
	}
	if first == "" {
		n, err := strconv.ParseInt(last, 10, 64)
		if err != nil {
			return 0, 0, rangeNone
		}
		if n == 0 || size == 0 {
			return 0, 0, rangeUnsatisfiable
		}
		if n > size {
			n = size
		}
		return size - n, n, rangeOK
	}
	a, err := strconv.ParseInt(first, 10, 64)
	if err != nil {
		return 0, 0, rangeNone
	}
	b := size - 1
	if last != "" {
		b, err = strconv.ParseInt(last, 10, 64)
		if err != nil || b < a {
			return 0, 0, rangeNone
		}
		if b > size-1 {
			b = size - 1
		}
	}
	if a >= size {
		return 0, 0, rangeUnsatisfiable
	}
	return a, b - a + 1, rangeOK
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func serveLocalFile(w http.ResponseWriter, r *http.Request, f *os.File, name string, size int64, inline bool) {
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	modified := ""
	if fi, err := f.Stat(); err == nil {
		modified = fi.ModTime().UTC().Format(http.TimeFormat)
		h.Set("Last-Modified", modified)
	}
	start, length, kind := parseByteRange(r.Header.Get("Range"), size)
	if cond := r.Header.Get("If-Range"); cond != "" && cond != modified {
		kind = rangeNone
	}
	inline = inline && outbox.IsInlineAllowed(name)
	switch kind {
	case rangeUnsatisfiable:
		h.Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
	case rangeOK:
		h.Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(start+length-1, 10)+"/"+strconv.FormatInt(size, 10))
		setDownloadHeaders(h, outbox.MimeOf(name), name, length, inline)
		w.WriteHeader(http.StatusPartialContent)
		if _, err := io.Copy(w, io.NewSectionReader(f, start, length)); err != nil {
			panic(http.ErrAbortHandler)
		}
	case rangeNone:
		writeDownloadHeaders(w, outbox.MimeOf(name), name, size, inline)
		if _, err := io.CopyN(w, f, size); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
