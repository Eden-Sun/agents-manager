package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

func New(upstream string) (http.Handler, error) {
	return newProxy(upstream, nil)
}

func NewWithShutdown(upstream string, shutdown <-chan struct{}) (http.Handler, error) {
	return newProxy(upstream, shutdown)
}

func newProxy(upstream string, shutdown <-chan struct{}) (http.Handler, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, fmt.Errorf("upstream %q: %w", upstream, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("upstream %q must be an http(s) URL with a host", upstream)
	}
	return targetProxy{ReverseProxy: &httputil.ReverseProxy{Rewrite: rewrite(u), FlushInterval: -1}, target: u, shutdown: shutdown}, nil
}

type targetProxy struct {
	*httputil.ReverseProxy
	target   *url.URL
	shutdown <-chan struct{}
}

func (p targetProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.shutdown != nil {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			defer gosafe.Recover("proxy shutdown")
			select {
			case <-p.shutdown:
				cancel()
			case <-ctx.Done():
			}
		}()
		r = r.WithContext(ctx)
	}
	p.ReverseProxy.ServeHTTP(w, r)
}

func (p targetProxy) ForwardPath(r *http.Request) string {
	return targetPath(p.target, r.URL)
}

func targetPath(target, request *url.URL) string {
	if target.Path == "" {
		return request.Path
	}
	return strings.TrimSuffix(target.Path, "/") + "/" + strings.TrimPrefix(request.Path, "/")
}

func rewrite(target *url.URL) func(*httputil.ProxyRequest) {
	return func(pr *httputil.ProxyRequest) {
		pr.Out.URL.Scheme = target.Scheme
		pr.Out.URL.Host = target.Host
		if target.Path != "" {
			pr.Out.URL.Path = targetPath(target, pr.In.URL)
			pr.Out.URL.RawPath = ""
		} else if raw := pr.In.URL.RawPath; raw != "" {
			pr.Out.URL.RawPath = escapeStrayBytes(raw)
		}
		pr.Out.URL.RawQuery = joinQuery(target.RawQuery, pr.In.URL.RawQuery)
		if g, ok := access.GatewayFrom(pr.In.Context()); ok {
			pr.Out.Header.Set(access.GatewaySecretHeader, g.Secret)
			pr.Out.Header.Set(access.ClientAddrHeader, g.Addr)
		}
	}
}

func escapeStrayBytes(raw string) string {
	var b strings.Builder
	for i := range len(raw) {
		c := raw[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("%/-._~!$&'()*+,;=:@[]", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func joinQuery(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "&" + b
}
