package zhconvert

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const Model = "opencc-s2twp"

//go:embed data/*.gz data/simplified_chars.txt
var data embed.FS

type dict struct {
	entries map[string]string
	longest int
}

func (d *dict) match(text string) (key, value string, ok bool) {
	end := 0
	for n := 0; n < d.longest && end < len(text); n++ {
		_, size := utf8.DecodeRuneInString(text[end:])
		end += size
		if v, hit := d.entries[text[:end]]; hit {
			key, value, ok = text[:end], v, true
		}
	}
	return key, value, ok
}

type group []*dict

func (g group) match(text string) (key, value string, ok bool) {
	for _, d := range g {
		if k, v, hit := d.match(text); hit && (!ok || len(k) > len(key)) {
			key, value, ok = k, v, true
		}
	}
	return key, value, ok
}

func (g group) apply(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	for len(text) > 0 {
		if key, value, ok := g.match(text); ok {
			out.WriteString(value)
			text = text[len(key):]
			continue
		}
		_, size := utf8.DecodeRuneInString(text)
		out.WriteString(text[:size])
		text = text[size:]
	}
	return out.String()
}

func load(name string) (*dict, error) {
	packed, err := data.ReadFile("data/" + name + ".txt.gz")
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		return nil, err
	}
	d := &dict{entries: map[string]string{}}
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if t := strings.TrimSpace(line); t == "" || t[0] == '#' {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 2 || parts[0] == "" || anyEmpty(strings.Split(parts[1], " ")) {
			continue
		}
		value, _, _ := strings.Cut(parts[1], " ")
		d.entries[parts[0]] = value
		d.longest = max(d.longest, utf8.RuneCountInString(parts[0]))
	}
	return d, nil
}

func anyEmpty(values []string) bool {
	for _, v := range values {
		if v == "" {
			return true
		}
	}
	return false
}

var chain = sync.OnceValue(func() []group {
	var out []group
	for _, names := range [][]string{{"STPhrases", "STCharacters"}, {"TWPhrases"}, {"TWVariants"}} {
		var g group
		for _, name := range names {
			d, err := load(name)
			if err != nil {
				panic(fmt.Sprintf("embedded OpenCC s2twp dictionary %s: %v", name, err))
			}
			g = append(g, d)
		}
		out = append(out, g)
	}
	return out
})

var simplified = sync.OnceValue(func() map[rune]bool {
	raw, err := data.ReadFile("data/simplified_chars.txt")
	if err != nil {
		panic(fmt.Sprintf("embedded simplified character list: %v", err))
	}
	set := map[rune]bool{}
	for _, c := range string(raw) {
		set[c] = true
	}
	return set
})

type segment struct {
	prose bool
	text  string
}

func keepEnd(rest string) (int, bool) {
	switch {
	case strings.HasPrefix(rest, "```"):
		if j := strings.Index(rest[3:], "```"); j >= 0 {
			return 3 + j + 3, true
		}
		return len(rest), true
	case strings.HasPrefix(rest, "`"):
		if j := strings.IndexAny(rest[1:], "`\n"); j >= 0 && rest[1+j] == '`' {
			return 1 + j + 1, true
		}
	case strings.HasPrefix(rest, "http://"), strings.HasPrefix(rest, "https://"):
		if j := strings.IndexFunc(rest, unicode.IsSpace); j >= 0 {
			return j, true
		}
		return len(rest), true
	}
	return 0, false
}

func segments(text string) []segment {
	var out []segment
	start, i := 0, 0
	for i < len(text) {
		n, keep := keepEnd(text[i:])
		if !keep {
			_, size := utf8.DecodeRuneInString(text[i:])
			i += size
			continue
		}
		if start < i {
			out = append(out, segment{true, text[start:i]})
		}
		out = append(out, segment{false, text[i : i+n]})
		i += n
		start = i
	}
	if start < len(text) {
		out = append(out, segment{true, text[start:]})
	}
	return out
}

func IsMostlySimplified(text string) bool {
	han, simp, kana := 0, 0, 0
	set := simplified()
	for _, seg := range segments(text) {
		if !seg.prose {
			continue
		}
		for _, c := range seg.text {
			switch {
			case c >= 0x4E00 && c <= 0x9FFF:
				han++
				if set[c] {
					simp++
				}
			case c >= 0x3040 && c <= 0x30FF:
				kana++
			}
		}
	}
	if kana > 0 && kana*4 >= han {
		return false
	}
	return simp >= 3 && simp*20 >= han
}

func ToTraditional(text string) string {
	var out strings.Builder
	for _, seg := range segments(text) {
		if !seg.prose {
			out.WriteString(seg.text)
			continue
		}
		converted := seg.text
		for _, g := range chain() {
			converted = g.apply(converted)
		}
		out.WriteString(converted)
	}
	return out.String()
}
