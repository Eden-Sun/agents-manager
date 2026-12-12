package axumjson

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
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

const maxRejectionBytes = 64 << 10

var ErrBodyUnread = errors.New("the request body could not be read")

type Refused struct{ Rejection }

func (r *Refused) Error() string { return r.Message }

func refused(rej Rejection, err error) error {
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrBodyUnread, err)
	case rej.Status != 0:
		return &Refused{rej}
	}
	return nil
}

func Body(r *http.Request, dst any) error { return refused(Read(r, dst)) }

func OptionalBody(r *http.Request, dst any) error { return refused(ReadOptional(r, dst)) }

func Query(r *http.Request, params ...Param) error { return refused(DecodeQuery(r, params...), nil) }

func WriteRefused(w http.ResponseWriter, err error) bool {
	var rej *Refused
	if !errors.As(err, &rej) {
		return false
	}
	contentType, body := "text/plain; charset=utf-8", []byte(rej.Message)
	if rej.Status != http.StatusRequestEntityTooLarge {
		message := rej.Message
		if len(message) > maxRejectionBytes {
			message = ""
		}
		raw, err := serdejson.Marshal(map[string]any{"error": "bad_request", "message": message})
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		contentType, body = "application/json", raw
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(rej.Status)
	_, _ = w.Write(body)
	return true
}
