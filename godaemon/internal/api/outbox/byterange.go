package outbox

import (
	"io"
	"net/http"
	"os"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
)

func serveLocalFile(w http.ResponseWriter, r *http.Request, f *os.File, name string, size int64, inline bool) {
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	modified := ""
	if fi, err := f.Stat(); err == nil {
		modified = fi.ModTime().UTC().Format(http.TimeFormat)
		h.Set("Last-Modified", modified)
	}
	start, length, kind := outbox.ParseByteRange(r.Header.Get("Range"), size)
	if cond := r.Header.Get("If-Range"); cond != "" && cond != modified {
		kind = outbox.RangeNone
	}
	inline = inline && outbox.IsInlineAllowed(name)
	switch kind {
	case outbox.RangeUnsatisfiable:
		h.Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
	case outbox.RangeOK:
		h.Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(start+length-1, 10)+"/"+strconv.FormatInt(size, 10))
		setDownloadHeaders(h, outbox.MimeOf(name), name, length, inline)
		w.WriteHeader(http.StatusPartialContent)
		if _, err := io.Copy(w, io.NewSectionReader(f, start, length)); err != nil {
			panic(http.ErrAbortHandler)
		}
	case outbox.RangeNone:
		writeDownloadHeaders(w, outbox.MimeOf(name), name, size, inline)
		if _, err := io.CopyN(w, f, size); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
