package admin

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type RFSFrame struct {
	Tag  string
	Data []byte
}

func ParseRFSFrames(input []byte, allowed []string) ([]RFSFrame, error) {
	cursor := input
	switch {
	case bytes.HasPrefix(cursor, []byte(RFSVersionTag+"\n")):
		cursor = cursor[len(RFSVersionTag)+1:]
	case bytes.HasPrefix(cursor, []byte(RFSVersionTag+"\r\n")):
		cursor = cursor[len(RFSVersionTag)+2:]
	default:
		return nil, ErrUnavailable
	}
	frames := []RFSFrame{}
	for {
		if bytes.HasPrefix(cursor, []byte(RFSDoneTag)) {
			rest := cursor[len(RFSDoneTag):]
			if len(rest) == 0 || string(rest) == "\n" || string(rest) == "\r\n" {
				return frames, nil
			}
		}
		if len(cursor) == 0 {
			return nil, ErrUnavailable
		}
		lineEnd := bytes.IndexByte(cursor, '\n')
		if lineEnd < 0 {
			return nil, ErrUnavailable
		}
		lineBytes := cursor[:lineEnd]
		if !utf8.Valid(lineBytes) {
			return nil, ErrUnavailable
		}
		line := strings.TrimRight(string(lineBytes), "\r")
		cursor = cursor[lineEnd+1:]
		if line == RFSDoneTag {
			if len(cursor) == 0 || string(cursor) == "\n" || string(cursor) == "\r\n" {
				return frames, nil
			}
			return nil, ErrUnavailable
		}
		parts := strings.Fields(line)
		if len(parts) != 2 {
			return nil, ErrUnavailable
		}
		tag := parts[0]
		n, ok := parseUsize(parts[1])
		if !ok {
			return nil, ErrUnavailable
		}
		if tag != "ERR" && !slices.Contains(allowed, tag) {
			return nil, ErrUntrusted
		}
		if uint64(len(cursor)) < n {
			return nil, ErrUnavailable
		}
		data := bytes.Clone(cursor[:n])
		cursor = cursor[n:]
		switch {
		case bytes.HasPrefix(cursor, []byte("\n")):
			cursor = cursor[1:]
		case bytes.HasPrefix(cursor, []byte("\r\n")):
			cursor = cursor[2:]
		default:
			return nil, ErrUnavailable
		}
		frames = append(frames, RFSFrame{Tag: tag, Data: data})
	}
}

func parseUsize(s string) (uint64, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 10, 64)
	return v, err == nil
}

func parseU64(s string) (uint64, bool) { return parseUsize(s) }

func parseI128ish(s string) (int64, bool) {
	neg := false
	switch {
	case strings.HasPrefix(s, "-"):
		neg = true
		s = s[1:]
	case strings.HasPrefix(s, "+"):
		s = s[1:]
	}
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

func hasErrFrame(frames []RFSFrame) (RFSFrame, bool) {
	for _, f := range frames {
		if f.Tag == "ERR" {
			return f, true
		}
	}
	return RFSFrame{}, false
}

func hasTag(frames []RFSFrame, tag string) bool {
	for _, f := range frames {
		if f.Tag == tag {
			return true
		}
	}
	return false
}
