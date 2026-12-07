package proxy

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/access"
)

func New(upstream string) (http.Handler, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, fmt.Errorf("upstream %q: %w", upstream, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("upstream %q must be an http(s) URL with a host", upstream)
	}
	return &httputil.ReverseProxy{Rewrite: rewrite(u), FlushInterval: -1}, nil
}

func rewrite(target *url.URL) func(*httputil.ProxyRequest) {
	return func(pr *httputil.ProxyRequest) {
		pr.Out.URL.Scheme = target.Scheme
		pr.Out.URL.Host = target.Host
		if target.Path != "" {
			pr.Out.URL.Path = strings.TrimSuffix(target.Path, "/") + "/" + strings.TrimPrefix(pr.In.URL.Path, "/")
			pr.Out.URL.RawPath = ""
		}
		pr.Out.URL.RawQuery = joinQuery(target.RawQuery, pr.In.URL.RawQuery)
		if g, ok := access.GatewayFrom(pr.In.Context()); ok {
			pr.Out.Header.Set(access.GatewaySecretHeader, g.Secret)
			pr.Out.Header.Set(access.ClientAddrHeader, g.Addr)
		}
	}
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
