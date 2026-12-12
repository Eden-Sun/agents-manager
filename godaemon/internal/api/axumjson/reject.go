package axumjson

import (
	"io"
	"net/http"
	"strings"
)

type Rejection struct {
	Status  int
	Message string
}

const (
	bodyTooLarge = "Failed to buffer the request body: length limit exceeded"
	needsJSON    = "Expected request with `Content-Type: application/json`"
	needsForm    = "Form requests must have `Content-Type: application/x-www-form-urlencoded`"
	badForm      = "Failed to deserialize form body: "
	badQuery     = "Failed to deserialize query string: "
)

func formContentType(h http.Header) bool {
	v := h.Get("Content-Type")
	for i := 0; i < len(v); i++ {
		if c := v[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return strings.HasPrefix(v, "application/x-www-form-urlencoded")
}

func DecodeForm(r *http.Request, params ...Param) (Rejection, error) {
	if !formContentType(r.Header) {
		return Rejection{http.StatusUnsupportedMediaType, needsForm}, nil
	}
	raw, ok := bufferBody(r)
	if len(raw) > maxBody {
		return Rejection{http.StatusRequestEntityTooLarge, bodyTooLarge}, nil
	}
	if !ok {
		return Rejection{}, io.ErrUnexpectedEOF
	}
	if msg := decodeParams(string(raw), params); msg != "" {
		return Rejection{http.StatusUnprocessableEntity, badForm + msg}, nil
	}
	return Rejection{}, nil
}

func DecodeQuery(r *http.Request, params ...Param) Rejection {
	if msg := decodeParams(r.URL.RawQuery, params); msg != "" {
		return Rejection{http.StatusBadRequest, badQuery + msg}
	}
	return Rejection{}
}
