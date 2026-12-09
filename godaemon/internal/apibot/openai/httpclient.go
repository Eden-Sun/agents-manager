package openai

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type liveHTTP struct{ *http.Transport }

func (liveHTTP) PortMode() ports.Mode { return ports.ModeLive }

func NewLiveHTTP(noProxy bool) ports.APIHTTPPort {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableCompression = true
	if noProxy {
		tr.Proxy = nil
	} else {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return liveHTTP{tr}
}
