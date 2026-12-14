package aiapi

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

var metaProxyUpstream = muse.MetaAPIBaseURL

const metaProxyPathPrefix = "/api/meta-proxy"

const metaProxyMaxBody = 128 << 20

func metaProxyHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" && r.Header.Get("X-Api-Key") == "" {
			http.Error(w, "missing anthropic credentials", http.StatusUnauthorized)
			return
		}
		suffix := strings.TrimPrefix(r.URL.Path, metaProxyPathPrefix)
		if suffix == "" || suffix == r.URL.Path {
			http.NotFound(w, r)
			return
		}
		var body []byte
		if r.Body != nil {
			raw, err := io.ReadAll(io.LimitReader(r.Body, metaProxyMaxBody+1))
			if err != nil {
				http.Error(w, "read body failed", http.StatusBadRequest)
				return
			}
			if len(raw) > metaProxyMaxBody {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			body = muse.TransformMetaMessagesRequest(raw)
		}
		upstream := metaProxyUpstream + suffix
		if r.URL.RawQuery != "" {
			upstream += "?" + r.URL.RawQuery
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream, bytes.NewReader(body))
		if err != nil {
			http.Error(w, "bad upstream request", http.StatusBadGateway)
			return
		}
		for k, values := range r.Header {
			if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Content-Length") {
				continue
			}
			for _, v := range values {
				req.Header.Add(k, v)
			}
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, "upstream request failed", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, values := range resp.Header {
			for _, v := range values {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 4096)
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if readErr != nil {
				return
			}
		}
	})
}
