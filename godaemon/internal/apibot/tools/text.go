package tools

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

func renderDir(names []string) (string, error) {
	var kept []string
	for _, n := range names {
		if n != "" && n != "." && n != ".." {
			kept = append(kept, n)
		}
	}
	sort.Strings(kept)
	joined := strings.Join(kept, "\n")
	if len(joined) > maxOutput {
		return "", errors.New("directory output limit exceeded")
	}
	return joined, nil
}

func renderView(text string, rng any, present bool) (string, error) {
	lines := rustLines(text)
	start, end := 0, len(lines)
	if present {
		arr, ok := rng.([]any)
		if !ok || len(arr) != 2 {
			return "", errors.New("invalid view_range")
		}
		s, ok := jsonInt(arr[0])
		if !ok || s < 1 {
			return "", errors.New("invalid view_range")
		}
		e, ok := jsonInt(arr[1])
		if !ok {
			return "", errors.New("invalid view_range")
		}
		if e == -1 {
			e = int64(len(lines))
		}
		if e < s || s > int64(len(lines)) || e > int64(len(lines)) {
			return "", errors.New("invalid view_range")
		}
		start, end = int(s)-1, int(e)
	}
	var sb strings.Builder
	for i, line := range lines[start:end] {
		fmt.Fprintf(&sb, "%d\t%s\n", start+i+1, line)
		if sb.Len() > maxOutput {
			return "", errors.New("view output limit exceeded; use view_range")
		}
	}
	return sb.String(), nil
}

func applyStrReplace(text, oldStr, newStr string) (string, error) {
	if oldStr == "" || strings.Count(text, oldStr) != 1 {
		return "", errors.New("old_str must match exactly once")
	}
	return strings.Replace(text, oldStr, newStr, 1), nil
}

func applyInsert(text string, line uint64, newStr string) (string, error) {
	offset := 0
	if line != 0 {
		rest := text
		for i := uint64(0); i < line; i++ {
			if rest == "" {
				return "", errors.New("invalid insert_line")
			}
			idx := strings.IndexByte(rest, '\n')
			if idx < 0 {
				offset += len(rest)
				rest = ""
			} else {
				offset += idx + 1
				rest = rest[idx+1:]
			}
		}
	}
	prefix := ""
	if offset > 0 && !strings.HasSuffix(text[:offset], "\n") {
		prefix = "\n"
	}
	return text[:offset] + prefix + newStr + "\n" + text[offset:], nil
}
