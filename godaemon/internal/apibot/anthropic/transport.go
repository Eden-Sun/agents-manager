package anthropic

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type liveHTTP struct{ *http.Transport }

func (liveHTTP) PortMode() ports.Mode { return ports.ModeLive }

func NewLiveHTTP() ports.APIHTTPPort {
	return liveHTTP{&http.Transport{Proxy: http.ProxyFromEnvironment, DisableCompression: true, ForceAttemptHTTP2: true}}
}
