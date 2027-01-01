package httpsrv

import (
	"io"
	"net/http"
	"time"
)

const (
	ReadHeaderTimeout = 10 * time.Second
	IdleTimeout       = 2 * time.Minute
	maxDrainBytes     = 256 << 10
	drainTimeout      = 5 * time.Second
)

func New(h http.Handler) *http.Server {
	return &http.Server{Handler: drainBeforeClose(h), ReadHeaderTimeout: ReadHeaderTimeout, IdleTimeout: IdleTimeout}
}

func drainBeforeClose(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := r.Body
		h.ServeHTTP(w, r)
		if !r.Close || r.ContentLength == 0 || r.ContentLength > maxDrainBytes || r.Header.Get("Expect") != "" {
			return
		}
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(drainTimeout))
		_, _ = io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes))
	})
}
