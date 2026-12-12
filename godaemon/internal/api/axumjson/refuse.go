package axumjson

import "net/http"

func Buffer(r *http.Request) ([]byte, bool) { return bufferBody(r) }

func Refusal(h http.Header, raw []byte, readOK bool, dst any) error {
	if len(raw) > maxBody {
		return &Refused{Rejection{http.StatusRequestEntityTooLarge, bodyTooLarge}}
	}
	if !jsonContentType(h) {
		return &Refused{Rejection{http.StatusUnsupportedMediaType, needsJSON}}
	}
	if !readOK {
		return nil
	}
	if rej := Parse(raw, dst); rej.Status != 0 {
		return &Refused{rej}
	}
	return nil
}
