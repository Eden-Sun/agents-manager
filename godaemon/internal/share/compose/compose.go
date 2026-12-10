package compose

import (
	"container/list"
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	LongSide       = 1600
	JPEGQuality    = 85
	sourceMax      = 40 * 1024 * 1024
	decodeSideMax  = 16384
	decodeAllocMax = 256 * 1024 * 1024
	embedMax       = 4 * 1024 * 1024
	outMax         = 24 * 1024 * 1024
	maxImages      = 16
	maxAttempts    = 2 * maxImages
	pixelMax       = 8192 * 6144
	cacheMax       = 64 * 1024 * 1024
	PhotoSourceMax = sourceMax
	ComposeWait    = 10 * time.Second
)

type PhotoMeta struct {
	Ino     uint64
	Len     uint64
	MtimeNS int64
}

type PhotoSource interface {
	Scope() string
	Stat(parts []string) (PhotoMeta, string)
	Read(parts []string, max uint64) ([]byte, string)
}

type key struct {
	scope   string
	rel     string
	ino     uint64
	len     uint64
	mtimeNS int64
}

type embedded struct {
	uri string
	why string
}

func keyOf(scope, rel string, m PhotoMeta) key {
	return key{scope: scope, rel: rel, ino: m.Ino, len: m.Len, mtimeNS: m.MtimeNS}
}

type cacheEntry struct {
	k key
	v embedded
}

type photoCache struct {
	mu    sync.Mutex
	m     map[key]*list.Element
	order *list.List
	bytes int
}

var cache = &photoCache{m: map[key]*list.Element{}, order: list.New()}

func cost(e embedded) int {
	return len(e.uri) + 256
}

func cacheGet(k key) (embedded, bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	el, ok := cache.m[k]
	if !ok {
		return embedded{}, false
	}
	return el.Value.(*cacheEntry).v, true
}

func cachePut(k key, v embedded) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.bytes += cost(v)
	if el, ok := cache.m[k]; ok {
		ent := el.Value.(*cacheEntry)
		cache.bytes -= cost(ent.v)
		ent.v = v
	} else {
		cache.m[k] = cache.order.PushBack(&cacheEntry{k: k, v: v})
	}
	for cache.bytes > cacheMax {
		front := cache.order.Front()
		if front == nil {
			break
		}
		ent := cache.order.Remove(front).(*cacheEntry)
		delete(cache.m, ent.k)
		cache.bytes -= cost(ent.v)
	}
}

func IsCached(scope string, rel []string, meta PhotoMeta) bool {
	_, ok := cacheGet(keyOf(scope, strings.Join(rel, "/"), meta))
	return ok
}

type Slots struct {
	ch chan struct{}
}

func NewSlots() *Slots {
	return &Slots{ch: make(chan struct{}, 1)}
}

var DefaultSlots = NewSlots()

func (s *Slots) Acquire(ctx context.Context, wait time.Duration) (func(), bool) {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case s.ch <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-s.ch }) }, true
	case <-t.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

var decodes atomic.Int64

func WantsEmbed(svg []byte) bool {
	return strings.Contains(string(svg), "<image")
}

func EmbedWith(svg []byte, src PhotoSource) ([]byte, bool) {
	if !WantsEmbed(svg) || !utf8.Valid(svg) {
		return nil, false
	}
	text := string(svg)
	var out strings.Builder
	out.Grow(len(text))
	changed := false
	embeddedN, attempts := 0, 0
	skips := [][2]string{{"<!--", "-->"}, {"<![CDATA[", "]]>"}, {"<?", "?>"}, {"<!", ">"}}
	i := 0
	for i < len(text) {
		rest := text[i:]
		lt := strings.IndexByte(rest, '<')
		if lt < 0 {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:lt])
		at := rest[lt:]
		skipped := false
		for _, sk := range skips {
			if !strings.HasPrefix(at, sk[0]) {
				continue
			}
			end := len(at)
			if e := strings.Index(at[len(sk[0]):], sk[1]); e >= 0 {
				end = len(sk[0]) + e + len(sk[1])
			}
			out.WriteString(at[:end])
			i += lt + end
			skipped = true
			break
		}
		if skipped {
			continue
		}
		isImage := strings.HasPrefix(at, "<image") && len(at) > 6 && (isASCIISpace(at[6]) || at[6] == '/' || at[6] == '>')
		tagLen, ok := tagEnd(at)
		if !ok {
			out.WriteString(at)
			break
		}
		tag := at[:tagLen]
		if isImage {
			if rewritten, ok := rewriteImageTag(tag, src, &embeddedN, &attempts, len(text)+out.Len()); ok {
				changed = true
				out.WriteString(rewritten)
			} else {
				out.WriteString(tag)
			}
		} else {
			out.WriteString(tag)
		}
		i += lt + tagLen
	}
	if !changed {
		return nil, false
	}
	return []byte(out.String()), true
}

func isASCIISpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\x0c' || b == '\r'
}

func tagEnd(at string) (int, bool) {
	var quote byte
	for idx := 0; idx < len(at); idx++ {
		c := at[idx]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return idx + 1, true
		}
	}
	return 0, false
}

func isHrefName(name string) bool {
	if name == "href" {
		return true
	}
	if i := strings.LastIndexByte(name, ':'); i >= 0 {
		return name[i+1:] == "href"
	}
	return false
}

func hasDataPrefix(v string) bool {
	if len(v) < 5 {
		return false
	}
	want := "data:"
	for i := 0; i < 5; i++ {
		c := v[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != want[i] {
			return false
		}
	}
	return true
}

func rewriteImageTag(tag string, src PhotoSource, embeddedN, attempts *int, sizeSoFar int) (string, bool) {
	var out strings.Builder
	out.Grow(len(tag))
	changed, handled := false, false
	b := tag
	i := len("<image")
	out.WriteString(tag[:i])
	for {
		wsStart := i
		for i < len(b) && isASCIISpace(b[i]) {
			i++
		}
		ws := tag[wsStart:i]
		nameStart := i
		for i < len(b) && !isASCIISpace(b[i]) && b[i] != '=' && b[i] != '>' && b[i] != '/' {
			i++
		}
		name := tag[nameStart:i]
		if name == "" {
			out.WriteString(tag[wsStart:])
			break
		}
		j := i
		for j < len(b) && isASCIISpace(b[j]) {
			j++
		}
		if j >= len(b) || b[j] != '=' {
			out.WriteString(tag[wsStart:i])
			continue
		}
		j++
		for j < len(b) && isASCIISpace(b[j]) {
			j++
		}
		if j >= len(b) || (b[j] != '"' && b[j] != '\'') {
			out.WriteString(tag[wsStart:])
			break
		}
		q := b[j]
		vlen := strings.IndexByte(tag[j+1:], q)
		if vlen < 0 {
			out.WriteString(tag[wsStart:])
			break
		}
		value := tag[j+1 : j+1+vlen]
		end := j + 1 + vlen + 1
		if !isHrefName(name) {
			out.WriteString(tag[wsStart:end])
			i = end
			continue
		}
		v := unescape(strings.TrimSpace(value))
		switch {
		case strings.HasPrefix(v, "#") || hasDataPrefix(v):
			out.WriteString(tag[wsStart:end])
		case handled:
			changed = true
		default:
			handled = true
			changed = true
			*attempts++
			var res embedded
			if *embeddedN >= maxImages || *attempts > maxAttempts {
				res = embedded{why: "too_many_images"}
			} else {
				res = resolve(src, v)
			}
			if res.why == "" && sizeSoFar+out.Len()+len(res.uri) <= outMax {
				*embeddedN++
				out.WriteString(ws)
				out.WriteString(name)
				out.WriteString(`="`)
				out.WriteString(res.uri)
				out.WriteByte('"')
			} else {
				why := res.why
				if why == "" {
					why = "svg_too_large"
				}
				slog.Info("share svg: image not embedded", "href", v, "reason", why)
				out.WriteString(ws)
				out.WriteString(`data-am-embed="`)
				out.WriteString(why)
				out.WriteByte('"')
			}
		}
		i = end
	}
	if !changed {
		return "", false
	}
	return out.String(), true
}

func parseUnsigned(s string, base int, bits int) (uint64, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" || s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, base, bits)
	if err != nil {
		return 0, false
	}
	return v, true
}

func charFromU32(v uint64) (rune, bool) {
	if v > unicode.MaxRune || (v >= 0xD800 && v <= 0xDFFF) {
		return 0, false
	}
	return rune(v), true
}

func unescape(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	rest := s
	for {
		p := strings.IndexByte(rest, '&')
		if p < 0 {
			break
		}
		out.WriteString(rest[:p])
		after := rest[p:]
		semi := strings.IndexByte(after, ';')
		if semi < 0 || semi > 10 {
			out.WriteByte('&')
			rest = after[1:]
			continue
		}
		ent := after[1:semi]
		var ch rune
		ok := true
		switch ent {
		case "amp":
			ch = '&'
		case "lt":
			ch = '<'
		case "gt":
			ch = '>'
		case "quot":
			ch = '"'
		case "apos":
			ch = '\''
		default:
			ok = false
			var v uint64
			parsed := false
			if h, found := strings.CutPrefix(ent, "#x"); found {
				v, parsed = parseUnsigned(h, 16, 32)
			} else if h, found := strings.CutPrefix(ent, "#X"); found {
				v, parsed = parseUnsigned(h, 16, 32)
			}
			if !parsed {
				if d, found := strings.CutPrefix(ent, "#"); found {
					v, parsed = parseUnsigned(d, 10, 32)
				}
			}
			if parsed {
				ch, ok = charFromU32(v)
			}
		}
		if ok {
			out.WriteRune(ch)
			rest = after[semi+1:]
		} else {
			out.WriteByte('&')
			rest = after[1:]
		}
	}
	out.WriteString(rest)
	return out.String()
}

func percentDecode(s string) (string, bool) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] != '%' {
			out = append(out, s[i])
			i++
			continue
		}
		if i+3 > len(s) {
			return "", false
		}
		h := s[i+1 : i+3]
		if !utf8.ValidString(h) {
			return "", false
		}
		v, ok := parseUnsigned(h, 16, 8)
		if !ok {
			return "", false
		}
		out = append(out, byte(v))
		i += 3
	}
	if !utf8.Valid(out) {
		return "", false
	}
	return string(out), true
}

func SafeRel(href string) ([]string, bool) {
	href = strings.TrimPrefix(href, "./")
	if href == "" || strings.HasPrefix(href, "/") || strings.ContainsAny(href, `\?#`) {
		return nil, false
	}
	for _, r := range href {
		if unicode.IsControl(r) {
			return nil, false
		}
	}
	parts := strings.Split(href, "/")
	if strings.Contains(parts[0], ":") {
		return nil, false
	}
	for _, p := range parts {
		if p == "" || strings.HasPrefix(p, ".") {
			return nil, false
		}
	}
	return parts, true
}

func resolve(src PhotoSource, href string) embedded {
	candidates := []string{href}
	if strings.Contains(href, "%") {
		if d, ok := percentDecode(href); ok {
			candidates = append(candidates, d)
		}
	}
	why := "not_relative"
	for _, c := range candidates {
		parts, ok := SafeRel(c)
		if !ok {
			continue
		}
		res := load(src, parts)
		if res.why == "not_found" {
			why = "not_found"
			continue
		}
		return res
	}
	return embedded{why: why}
}

func load(src PhotoSource, parts []string) embedded {
	meta, why := src.Stat(parts)
	if why != "" {
		return embedded{why: why}
	}
	k := keyOf(src.Scope(), strings.Join(parts, "/"), meta)
	if hit, ok := cacheGet(k); ok {
		return hit
	}
	if meta.Len > sourceMax {
		res := embedded{why: "source_too_large"}
		cachePut(k, res)
		return res
	}
	data, why := src.Read(parts, sourceMax)
	switch why {
	case "":
	case "not_found":
		res := embedded{why: "not_found"}
		cachePut(k, res)
		return res
	default:
		return embedded{why: why}
	}
	res := toDataURI(data)
	cachePut(k, res)
	return res
}

type recordingSource struct {
	wanted [][]string
}

func (r *recordingSource) Scope() string { return "" }

func (r *recordingSource) Stat(parts []string) (PhotoMeta, string) {
	rel := append([]string(nil), parts...)
	if len(r.wanted) < maxImages*2 {
		dup := false
		for _, w := range r.wanted {
			if equalParts(w, rel) {
				dup = true
				break
			}
		}
		if !dup {
			r.wanted = append(r.wanted, rel)
		}
	}
	return PhotoMeta{}, "not_found"
}

func (r *recordingSource) Read([]string, uint64) ([]byte, string) { return nil, "not_found" }

func equalParts(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func ReferencedRels(svg []byte) [][]string {
	rec := &recordingSource{}
	EmbedWith(svg, rec)
	return rec.wanted
}

type PhotoData struct {
	Data []byte
	Err  string
}

type PrefetchedSource struct {
	scope string
	items map[string]prefetched
}

type prefetched struct {
	meta PhotoMeta
	data *PhotoData
}

func ScopeOf(authority, workspace string) string {
	return authority + "\x00" + workspace
}

func NewPrefetchedSource(authority, workspace string, rels [][]string, metas []*PhotoMeta, data []*PhotoData) *PrefetchedSource {
	items := map[string]prefetched{}
	for i := 0; i < len(rels) && i < len(metas) && i < len(data); i++ {
		if metas[i] != nil {
			items[strings.Join(rels[i], "/")] = prefetched{meta: *metas[i], data: data[i]}
		}
	}
	return &PrefetchedSource{scope: ScopeOf(authority, workspace), items: items}
}

func (p *PrefetchedSource) Scope() string { return p.scope }

func (p *PrefetchedSource) Stat(parts []string) (PhotoMeta, string) {
	it, ok := p.items[strings.Join(parts, "/")]
	if !ok {
		return PhotoMeta{}, "not_found"
	}
	return it.meta, ""
}

func (p *PrefetchedSource) Read(parts []string, max uint64) ([]byte, string) {
	it, ok := p.items[strings.Join(parts, "/")]
	switch {
	case !ok:
		return nil, "not_found"
	case it.data == nil:
		return nil, "read_failed"
	case it.data.Err != "":
		return nil, it.data.Err
	case uint64(len(it.data.Data)) <= max:
		return append([]byte(nil), it.data.Data...), ""
	default:
		return nil, "source_too_large"
	}
}
