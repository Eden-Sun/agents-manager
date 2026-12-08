package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"
)

const SvgMaxCheckBytes = 4 * 1024 * 1024

var svgBOM = []byte{0xEF, 0xBB, 0xBF}

type SvgError struct {
	Line    int
	Col     int
	Message string
}

func svgErrAt(text string, offset int, message string) *SvgError {
	if offset > len(text) {
		offset = len(text)
	}
	at := offset
	for at > 0 && at < len(text) && !utf8.RuneStart(text[at]) {
		at--
	}
	before := text[:at]
	line := strings.Count(before, "\n") + 1
	lastLine := before[strings.LastIndexByte(before, '\n')+1:]
	return &SvgError{Line: line, Col: utf8.RuneCountInString(lastLine) + 1, Message: message}
}

func CheckSVG(text string) *SvgError {
	src := []byte(text)
	src = bytes.TrimPrefix(src, svgBOM)
	sc := &svgScanner{src: src}
	roots := 0
	hasDoctype := false
	for {
		ev, xe := sc.next()
		if xe != nil {
			return svgErrAt(text, xe.pos, xe.msg)
		}
		switch ev.kind {
		case svgEOF:
			if n := len(sc.open); n > 0 {
				top := sc.open[n-1]
				return svgErrAt(text, top.at, fmt.Sprintf("<%s> 到檔尾都沒有結束", top.name))
			}
			if roots == 0 {
				return svgErrAt(text, 0, "找不到根元素")
			}
			return nil
		case svgDocType:
			hasDoctype = true
		case svgStart, svgEmpty:
			if ev.depth == 0 {
				roots++
				if roots > 1 {
					return svgErrAt(text, ev.at, "根元素之後還有另一個元素（整份只能有一個根）")
				}
			}
			if p, why, ok := svgBadAttrs(ev.buf[ev.nl:], !hasDoctype); ok {
				return svgErrAt(text, ev.at+1+ev.nl+p, fmt.Sprintf("<%s> %s", ev.name, why))
			}
			if why, ok := svgAttrFirstError(ev.buf, ev.nl); ok {
				return svgErrAt(text, ev.at, fmt.Sprintf("<%s> 的屬性有問題：%s", ev.name, why))
			}
		case svgText:
			if ev.depth == 0 {
				for i, c := range ev.text {
					if !svgIsASCIIWS(c) {
						return svgErrAt(text, ev.at+i, "根元素外面不能有文字")
					}
				}
			}
			if !hasDoctype {
				if p, bad := svgBadEntity(ev.text, true); bad {
					return svgErrAt(text, ev.at+p, "文字裡的 `&` 不是合法的實體（要寫成 `&amp;`）")
				}
			}
		case svgRef:
			if !svgRefOK(ev.text, hasDoctype) {
				return svgErrAt(text, ev.at, fmt.Sprintf("文字裡的 `&%s;` 不是 XML 認得的實體（要寫成 `&amp;` 或數字參照）", ev.text))
			}
		case svgEnd, svgOther:
		}
	}
}

func CheckSVGBytes(data []byte) *SvgError {
	if utf8.Valid(data) {
		return CheckSVG(string(data))
	}
	at := 0
	for at < len(data) {
		r, size := utf8.DecodeRune(data[at:])
		if r == utf8.RuneError && size == 1 {
			break
		}
		at += size
	}
	valid := string(data[:at])
	return svgErrAt(valid, len(valid), fmt.Sprintf("檔案不是合法 UTF-8 SVG（位元組 0x%02X 不是 UTF-8）", data[at]))
}

func SvgReminder(name string, e *SvgError) string {
	return fmt.Sprintf("〔系統〕圖檔 %s 第 %d 行第 %d 欄格式壞了：%s。手機瀏覽器會整張畫不出來，請修好這個檔（存回 outbox 同一個檔名），修好就好，不必跟分享使用者解釋。", name, e.Line, e.Col, e.Message)
}

func SvgRequestID(botID, name, version string, e *SvgError) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\n%s\n%s\n%d:%d:%s", botID, name, version, e.Line, e.Col, e.Message)))
	return "share-svg-check-" + hex.EncodeToString(sum[:12])
}

func SvgVersionFingerprint(ino uint64, mtimeNS, ctimeNS int64, gen uint64, data []byte) string {
	h := sha256.New()
	h.Write(binary.LittleEndian.AppendUint64(nil, ino))
	h.Write(le128(mtimeNS))
	h.Write(le128(ctimeNS))
	h.Write(binary.LittleEndian.AppendUint64(nil, gen))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil)[:12])
}

func le128(v int64) []byte {
	hi := uint64(0)
	if v < 0 {
		hi = ^uint64(0)
	}
	return binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, uint64(v)), hi)
}

type svgFileKey struct {
	bot  string
	name string
}

type svgEpisode struct {
	generation uint64
	broken     bool
}

type SvgTracker struct {
	mu       sync.Mutex
	checked  map[svgFileKey]string
	episodes map[svgFileKey]*svgEpisode
}

func NewSvgTracker() *SvgTracker {
	return &SvgTracker{checked: map[svgFileKey]string{}, episodes: map[svgFileKey]*svgEpisode{}}
}

func (t *SvgTracker) episode(k svgFileKey) *svgEpisode {
	ep := t.episodes[k]
	if ep == nil {
		ep = &svgEpisode{}
		t.episodes[k] = ep
	}
	return ep
}

func (t *SvgTracker) MarkBroken(botID, name string) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	ep := t.episode(svgFileKey{botID, name})
	ep.broken = true
	return ep.generation
}

func (t *SvgTracker) MarkHealthy(botID, name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ep := t.episode(svgFileKey{botID, name})
	if ep.broken {
		ep.generation++
	}
	ep.broken = false
}

func (t *SvgTracker) Claim(botID, name, version string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := svgFileKey{botID, name}
	if v, ok := t.checked[k]; ok && v == version {
		return false
	}
	t.checked[k] = version
	return true
}

func (t *SvgTracker) Forget(botID, name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := svgFileKey{botID, name}
	delete(t.checked, k)
	delete(t.episodes, k)
}

type SvgListFile struct {
	Name       string
	Size       *int64
	ModifiedAt string
	Version    string
}

func (t *SvgTracker) PlanCheck(botID string, files []SvgListFile) []string {
	var todo []string
	for _, f := range files {
		if !svgHasSuffixASCIIFold(f.Name, ".svg") {
			continue
		}
		size := int64(-1)
		if f.Size != nil {
			size = *f.Size
		}
		version := f.Version
		if version == "" {
			version = fmt.Sprintf("%s-%d", f.ModifiedAt, size)
		}
		if size > SvgMaxCheckBytes {
			t.Claim(botID, f.Name, version)
			continue
		}
		if t.Claim(botID, f.Name, version) {
			todo = append(todo, f.Name)
		}
	}
	return todo
}

func svgHasSuffixASCIIFold(s, suffix string) bool {
	if len(s) < len(suffix) {
		return false
	}
	return svgHasPrefixFold([]byte(s[len(s)-len(suffix):]), suffix)
}
