package axumjson

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxBody = 2 << 20

type Field struct {
	Dst      any
	Required bool
}

func bufferBody(r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	rest := r.Body
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), rest}
	return raw, err == nil && len(raw) <= maxBody
}

func jsonContentType(h http.Header) bool {
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		return false
	}
	return mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))
}

func JSONBody(r *http.Request) ([]byte, bool) {
	if !jsonContentType(r.Header) {
		return nil, false
	}
	return bufferBody(r)
}

func Decode(r *http.Request, fields map[string]Field) bool {
	raw, ok := JSONBody(r)
	return ok && DecodeObject(raw, fields)
}

func DecodeObject(raw []byte, fields map[string]Field) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		key, isString := tok.(string)
		f, known := fields[key]
		if err != nil || !isString || !known || seen[key] {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil || !decodeValue(value, f.Dst) {
			return false
		}
	}
	for key, f := range fields {
		if f.Required && !seen[key] {
			return false
		}
	}
	return true
}

func decodeString(raw []byte) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil || strings.ContainsRune(s, utf8.RuneError) {
		return "", false
	}
	return s, true
}

func decodeValue(raw []byte, dst any) bool {
	null := string(raw) == "null"
	switch d := dst.(type) {
	case *bool:
		*d = string(raw) == "true"
		return *d || string(raw) == "false"
	case *string:
		s, ok := decodeString(raw)
		*d = s
		return ok
	case **string:
		if null {
			return true
		}
		s, ok := decodeString(raw)
		*d = &s
		return ok
	case *json.RawMessage:
		*d = raw
		return true
	case **int64:
		if null {
			return true
		}
		n, err := strconv.ParseInt(string(raw), 10, 64)
		*d = &n
		return err == nil && string(raw) != "-0"
	}
	return false
}
