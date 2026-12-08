package ports

import "net/http"

type APIHTTPPort interface {
	ModeMarker
	RoundTrip(req *http.Request) (*http.Response, error)
}
