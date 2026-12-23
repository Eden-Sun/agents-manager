package core

import (
	"fmt"
	"net/url"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
)

func SafeLabel(s string) string {
	if len(s) == 0 || len(s) > 64 {
		return fmt.Sprintf("<len=%d>", len(s))
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return fmt.Sprintf("<len=%d>", len(s))
		}
	}
	return RustStrDebug(s)
}

func TypeLabel(s string) string {
	if s == "" {
		return "?"
	}
	return SafeLabel(s)
}

func EndpointOrigin(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "<invalid>"
	}
	return u.Scheme + "://" + u.Host
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func RustStrDebug(s string) string { return axumjson.RustDebug(s) }
