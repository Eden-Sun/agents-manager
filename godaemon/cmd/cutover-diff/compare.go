package main

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"mime"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type sameness int

const (
	different sameness = iota
	sameMeaning
	sameBytes
)

type difference struct {
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	RustType   string `json:"rust_type,omitempty"`
	GoType     string `json:"go_type,omitempty"`
	RustLen    *int   `json:"rust_len,omitempty"`
	GoLen      *int   `json:"go_len,omitempty"`
	RustStatus int    `json:"rust_status,omitempty"`
	GoStatus   int    `json:"go_status,omitempty"`
	Count      int    `json:"count"`
}

func (d difference) sig() string {
	n := func(p *int) int {
		if p == nil {
			return -1
		}
		return *p
	}
	return fmt.Sprint(d.Path, "|", d.Kind, "|", d.RustType, "|", d.GoType, "|", n(d.RustLen), "|", n(d.GoLen), "|", d.RustStatus, "|", d.GoStatus)
}

type member struct {
	name  string
	value *node
}

type node struct {
	kind    string
	text    string
	members []member
	items   []*node
}

func parseJSON(raw []byte) (*node, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(true))
	n, err := readNode(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return n, nil
}

func readNode(dec *jsontext.Decoder) (*node, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case jsontext.KindNull:
		return &node{kind: "null"}, nil
	case jsontext.KindTrue, jsontext.KindFalse:
		return &node{kind: "bool", text: tok.String()}, nil
	case jsontext.KindNumber:
		return &node{kind: "number", text: tok.String()}, nil
	case jsontext.KindString:
		return &node{kind: "string", text: tok.String()}, nil
	case jsontext.KindBeginArray:
		n := &node{kind: "array"}
		for dec.PeekKind() != jsontext.KindEndArray {
			item, err := readNode(dec)
			if err != nil {
				return nil, err
			}
			n.items = append(n.items, item)
		}
		_, err := dec.ReadToken()
		return n, err
	case jsontext.KindBeginObject:
		n := &node{kind: "object"}
		for dec.PeekKind() != jsontext.KindEndObject {
			name, err := dec.ReadToken()
			if err != nil {
				return nil, err
			}
			m := member{name: name.String()}
			if m.value, err = readNode(dec); err != nil {
				return nil, err
			}
			n.members = append(n.members, m)
		}
		_, err := dec.ReadToken()
		return n, err
	case jsontext.KindInvalid, jsontext.KindEndObject, jsontext.KindEndArray:
	}
	return nil, errors.New("unexpected token")
}

func (n *node) byName() map[string][]*node {
	out := map[string][]*node{}
	for _, m := range n.members {
		out[m.name] = append(out[m.name], m.value)
	}
	return out
}

func (n *node) size() *int {
	var size int
	switch n.kind {
	case "string":
		size = utf8.RuneCountInString(n.text)
	case "array":
		size = len(n.items)
	default:
		return nil
	}
	return &size
}

func sameNumber(a, b string) bool {
	if a == b {
		return true
	}
	aNeg, aDigits, aExp := decimal(a)
	bNeg, bDigits, bExp := decimal(b)
	return aNeg == bNeg && aDigits == bDigits && aExp.Cmp(bExp) == 0
}

func decimal(s string) (bool, string, *big.Int) {
	digits, negative := strings.CutPrefix(s, "-")
	exp := new(big.Int)
	if i := strings.IndexAny(digits, "eE"); i >= 0 {
		exp.SetString(strings.TrimPrefix(digits[i+1:], "+"), 10)
		digits = digits[:i]
	}
	whole, frac, _ := strings.Cut(digits, ".")
	exp.Sub(exp, big.NewInt(int64(len(frac))))
	digits = strings.TrimLeft(whole+frac, "0")
	trimmed := strings.TrimRight(digits, "0")
	if trimmed == "" {
		return false, "", new(big.Int)
	}
	exp.Add(exp, big.NewInt(int64(len(digits)-len(trimmed))))
	return negative, trimmed, exp
}

type namer struct {
	sampled map[string]bool
	aliases map[string]string
}

func newNamer() *namer {
	return &namer{sampled: map[string]bool{}, aliases: map[string]string{}}
}

func (n *namer) hide(values ...string) {
	for _, v := range values {
		n.sampled[v] = true
	}
}

func (n *namer) key(name string) string {
	if !n.sampled[name] && knownFields[name] {
		return name
	}
	alias, ok := n.aliases[name]
	if !ok {
		alias = fmt.Sprintf("<key#%d>", len(n.aliases)+1)
		n.aliases[name] = alias
	}
	return alias
}

type walker struct {
	names *namer
	found []difference
}

func (w *walker) add(d difference) {
	d.Count = 1
	for i := range w.found {
		if w.found[i].sig() == d.sig() {
			w.found[i].Count++
			return
		}
	}
	w.found = append(w.found, d)
}

func (w *walker) walk(path string, a, b *node) {
	if a.kind != b.kind {
		w.add(difference{Path: path, Kind: "type", RustType: a.kind, GoType: b.kind, RustLen: a.size(), GoLen: b.size()})
		return
	}
	switch a.kind {
	case "object":
		am, bm := a.byName(), b.byName()
		names := slices.Collect(maps.Keys(am))
		for name := range bm {
			if _, ok := am[name]; !ok {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			av, bv := am[name], bm[name]
			at := path + "." + w.names.key(name)
			switch {
			case len(bv) == 0:
				w.add(difference{Path: at, Kind: "missing_in_go", RustType: av[0].kind, RustLen: av[0].size()})
			case len(av) == 0:
				w.add(difference{Path: at, Kind: "extra_in_go", GoType: bv[0].kind, GoLen: bv[0].size()})
			case len(av) != len(bv):
				rust, goCount := len(av), len(bv)
				w.add(difference{Path: at, Kind: "duplicate_key", RustLen: &rust, GoLen: &goCount})
			default:
				for i := range av {
					w.walk(at, av[i], bv[i])
				}
			}
		}
	case "array":
		if len(a.items) != len(b.items) {
			w.add(difference{Path: path, Kind: "length", RustType: a.kind, GoType: b.kind, RustLen: a.size(), GoLen: b.size()})
			return
		}
		for i := range a.items {
			w.walk(path+"[]", a.items[i], b.items[i])
		}
	case "number":
		if !sameNumber(a.text, b.text) {
			w.add(difference{Path: path, Kind: "value", RustType: a.kind, GoType: b.kind})
		}
	default:
		if a.text == b.text {
			return
		}
		kind := "value"
		if a.size() != nil && *a.size() != *b.size() {
			kind = "length"
		}
		w.add(difference{Path: path, Kind: kind, RustType: a.kind, GoType: b.kind, RustLen: a.size(), GoLen: b.size()})
	}
}

func isJSON(contentType string) bool {
	media, _, err := mime.ParseMediaType(contentType)
	return err == nil && media == "application/json"
}

var plainMedia = regexp.MustCompile(`^[a-z0-9.+-]{1,40}/[a-z0-9.+-]{1,40}(; charset=[a-zA-Z0-9-]{1,20})?$`)

func showMedia(contentType string) string {
	switch {
	case contentType == "":
		return "none"
	case plainMedia.MatchString(contentType):
		return contentType
	}
	return "other"
}

func compare(rust, goReply reply, names *namer) (sameness, []difference) {
	w := &walker{names: names}
	if rust.status != goReply.status {
		w.add(difference{Path: "$status", Kind: "status", RustStatus: rust.status, GoStatus: goReply.status})
	}
	if rust.contentType != goReply.contentType {
		w.add(difference{Path: "$content_type", Kind: "content_type", RustType: showMedia(rust.contentType), GoType: showMedia(goReply.contentType)})
	}
	if bytes.Equal(rust.body, goReply.body) {
		if len(w.found) > 0 {
			return different, w.found
		}
		return sameBytes, nil
	}
	if isJSON(rust.contentType) && isJSON(goReply.contentType) {
		a, errA := parseJSON(rust.body)
		b, errB := parseJSON(goReply.body)
		if errA == nil && errB == nil {
			w.walk("$", a, b)
			if len(w.found) > 0 {
				return different, w.found
			}
			return sameMeaning, nil
		}
	}
	rustLen, goLen := len(rust.body), len(goReply.body)
	w.add(difference{Path: "$body", Kind: "bytes", RustLen: &rustLen, GoLen: &goLen})
	return different, w.found
}
