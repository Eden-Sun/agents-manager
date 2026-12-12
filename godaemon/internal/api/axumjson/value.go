package axumjson

import (
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func DecodeValue(r *http.Request) (any, bool) {
	if !jsonContentType(r.Header) {
		return nil, false
	}
	raw, ok := bufferBody(r)
	if !ok {
		return nil, false
	}
	v, err := serdejson.DecodeAny(string(raw))
	return v, err == nil
}
