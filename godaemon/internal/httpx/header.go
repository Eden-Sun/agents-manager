package httpx

import "strings"

func HeaderTextOK(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c != '\t' && (c < 0x20 || c > 0x7e) {
			return false
		}
	}
	return true
}

func StripPort(authority string) string {
	i := strings.LastIndexByte(authority, ':')
	if i < 0 {
		return authority
	}
	tail := authority[i+1:]
	if tail == "" {
		return authority
	}
	for j := 0; j < len(tail); j++ {
		if tail[j] < '0' || tail[j] > '9' {
			return authority
		}
	}
	return authority[:i]
}
