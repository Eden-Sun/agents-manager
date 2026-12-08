package core

import (
	"bytes"
	"errors"
	"strings"
	"unicode/utf8"
)

var (
	ErrBadMultipart = errors.New("bad_multipart")
	ErrNoFile       = errors.New("no_file")
)

func FilePart(contentType string, body []byte) (string, []byte, error) {
	boundary, ok := multipartBoundary(contentType)
	if !ok {
		return "", nil, ErrBadMultipart
	}
	delim := append([]byte("--"), boundary...)
	first := indexFrom(body, delim, 0)
	if first < 0 {
		return "", nil, ErrBadMultipart
	}
	at := first + len(delim)
	found := false
	var foundName string
	var foundContent []byte
	for {
		if at > len(body) {
			return "", nil, ErrBadMultipart
		}
		rest := body[at:]
		if bytes.HasPrefix(rest, []byte("--")) {
			break
		}
		if !bytes.HasPrefix(rest, []byte("\r\n")) {
			return "", nil, ErrBadMultipart
		}
		headStart := at + 2
		headEnd := indexFrom(body, []byte("\r\n\r\n"), headStart)
		if headEnd < 0 {
			return "", nil, ErrBadMultipart
		}
		headers := body[headStart:headEnd]
		if !utf8.Valid(headers) {
			return "", nil, ErrBadMultipart
		}
		contentStart := headEnd + 4
		next := nextDelimiter(body, delim, contentStart)
		if next < 0 {
			return "", nil, ErrBadMultipart
		}
		content := body[contentStart:next]
		if name, filename, ok := disposition(string(headers)); ok && name == "file" {
			if found || filename == nil {
				return "", nil, ErrBadMultipart
			}
			found = true
			foundName = *filename
			foundContent = content
		}
		at = next + 2 + len(delim)
	}
	if !found {
		return "", nil, ErrNoFile
	}
	return foundName, foundContent, nil
}

func multipartBoundary(contentType string) (string, bool) {
	mime, params, ok := strings.Cut(contentType, ";")
	if !ok || !asciiEqualFold(strings.TrimSpace(mime), "multipart/form-data") {
		return "", false
	}
	for _, p := range strings.Split(params, ";") {
		k, v, ok := strings.Cut(p, "=")
		if !ok || !asciiEqualFold(strings.TrimSpace(k), "boundary") {
			continue
		}
		b := strings.Trim(strings.TrimSpace(v), `"`)
		if b == "" || len(b) > 70 || !boundaryBytesOK(b) {
			return "", false
		}
		return b, true
	}
	return "", false
}

func boundaryBytesOK(b string) bool {
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !(c > 0x20 && c < 0x7f) && c != ' ' {
			return false
		}
	}
	return true
}

func disposition(headers string) (string, *string, bool) {
	var line string
	found := false
	for _, l := range strings.Split(headers, "\r\n") {
		if strings.HasPrefix(asciiLower(l), "content-disposition:") {
			line = l
			found = true
			break
		}
	}
	if !found {
		return "", nil, false
	}
	parts := splitParams(line[len("content-disposition:"):])
	if len(parts) == 0 || !asciiEqualFold(strings.TrimSpace(parts[0]), "form-data") {
		return "", nil, false
	}
	var name *string
	var filename *string
	for _, p := range parts[1:] {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		v = strings.ReplaceAll(v, "%22", `"`)
		switch asciiLower(strings.TrimSpace(k)) {
		case "name":
			s := v
			name = &s
		case "filename":
			s := v
			filename = &s
		}
	}
	if name == nil {
		return "", nil, false
	}
	return *name, filename, true
}

func splitParams(s string) []string {
	var out []string
	start := 0
	quoted := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			quoted = !quoted
		case ';':
			if !quoted {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

func nextDelimiter(body, delim []byte, from int) int {
	needle := append([]byte("\r\n"), delim...)
	at := from
	for {
		hit := indexFrom(body, needle, at)
		if hit < 0 {
			return -1
		}
		after := body[hit+len(needle):]
		if bytes.HasPrefix(after, []byte("\r\n")) || bytes.HasPrefix(after, []byte("--")) {
			return hit
		}
		at = hit + 1
	}
}

func indexFrom(hay, needle []byte, from int) int {
	if len(needle) == 0 || from > len(hay) {
		return -1
	}
	i := bytes.Index(hay[from:], needle)
	if i < 0 {
		return -1
	}
	return i + from
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func asciiEqualFold(a, b string) bool {
	return len(a) == len(b) && asciiLower(a) == asciiLower(b)
}
