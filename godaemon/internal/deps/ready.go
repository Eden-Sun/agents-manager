package deps

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"time"
)

const (
	readyPath    = "/api/healthz"
	readyTimeout = 5 * time.Second
)

type captured struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *captured) Header() http.Header { return c.header }

func (c *captured) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}

func (c *captured) Write(b []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	return c.body.Write(b)
}

func rustReady(upstream http.Handler, w http.ResponseWriter, r *http.Request) bool {
	ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
	defer cancel()
	probe := r.Clone(ctx)
	probe.Method = http.MethodGet
	probe.URL = &url.URL{Path: readyPath}
	probe.RequestURI = ""
	probe.Header = http.Header{}
	probe.Body = http.NoBody
	probe.ContentLength = 0
	probe.TransferEncoding = nil
	got := &captured{header: http.Header{}}
	upstream.ServeHTTP(got, probe)
	if got.status == http.StatusOK {
		return true
	}
	w.Header().Del(ServedByHeader)
	for _, name := range []string{"Content-Type", "Retry-After"} {
		if v := got.header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	if got.status == 0 {
		got.status = http.StatusBadGateway
	}
	w.WriteHeader(got.status)
	_, _ = w.Write(got.body.Bytes())
	return false
}
