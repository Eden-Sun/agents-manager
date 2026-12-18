package aiapi

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

var metaProxyUpstream = muse.MetaAPIBaseURL

const metaProxyPathPrefix = "/api/meta-proxy"

const metaProxyMaxBody = 32 << 20

var metaProxyClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          16,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 10 * time.Minute,
	ExpectContinueTimeout: time.Second,
}}

var metaProxyForwardHeaders = map[string]bool{
	"Authorization": true,
	"X-Api-Key":     true,
	"Content-Type":  true,
	"Accept":        true,
	"User-Agent":    true,
}

func metaProxyForwardable(name string) bool {
	k := http.CanonicalHeaderKey(name)
	return metaProxyForwardHeaders[k] || strings.HasPrefix(k, "Anthropic-")
}

func metaProxyHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, rej := auth.MetaProxyCaller(r.Context(), deps.DB(), r.Header.Values(muse.MetaProxyAuthHeader)); rej != nil {
			auth.WriteRejection(w, rej)
			return
		}
		if r.Header.Get("Authorization") == "" && r.Header.Get("X-Api-Key") == "" {
			http.Error(w, "missing anthropic credentials", http.StatusUnauthorized)
			return
		}
		suffix := strings.TrimPrefix(r.URL.Path, metaProxyPathPrefix)
		if suffix == "" || suffix == r.URL.Path {
			http.NotFound(w, r)
			return
		}
		if r.ContentLength > metaProxyMaxBody {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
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
			if !metaProxyForwardable(k) {
				continue
			}
			for _, v := range values {
				req.Header.Add(k, v)
			}
		}
		resp, err := metaProxyClient.Do(req)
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
