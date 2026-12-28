package admin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

type ResolvedFolder struct {
	Physical     string
	HomePhysical string
	RootPhysical string
	OwnedByMe    bool
}

func utf8String(b []byte) (string, bool) {
	if !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

func ParseResolveFolder(out []byte) (ResolvedFolder, error) {
	frames, err := ParseRFSFrames(out, []string{"PHYSICAL", "HOME", "ROOT", "OWNED"})
	if err != nil {
		return ResolvedFolder{}, err
	}
	if f, ok := hasErrFrame(frames); ok {
		if bytes.Contains(f.Data, []byte("NOTFOUND")) {
			return ResolvedFolder{}, ErrNotFound
		}
		return ResolvedFolder{}, ErrUntrusted
	}
	var physical, home, root, owned *string
	for _, f := range frames {
		s, ok := utf8String(f.Data)
		switch f.Tag {
		case "PHYSICAL", "HOME", "ROOT", "OWNED":
			if !ok {
				return ResolvedFolder{}, ErrUnavailable
			}
		}
		v := s
		switch f.Tag {
		case "PHYSICAL":
			physical = &v
		case "HOME":
			home = &v
		case "ROOT":
			root = &v
		case "OWNED":
			owned = &v
		}
	}
	if physical == nil || home == nil || root == nil || owned == nil {
		return ResolvedFolder{}, ErrUnavailable
	}
	return ResolvedFolder{Physical: *physical, HomePhysical: *home, RootPhysical: *root, OwnedByMe: strings.TrimSpace(*owned) == "1"}, nil
}

func ParseCreateFolder(out []byte) (string, error) {
	frames, err := ParseRFSFrames(out, []string{"PATH"})
	if err != nil {
		return "", err
	}
	if f, ok := hasErrFrame(frames); ok {
		if bytes.Contains(f.Data, []byte("EXISTS")) {
			return "", ErrExists
		}
		return "", ErrUntrusted
	}
	for _, f := range frames {
		if f.Tag == "PATH" {
			s, ok := utf8String(f.Data)
			if !ok {
				return "", ErrUnavailable
			}
			return s, nil
		}
	}
	return "", ErrUnavailable
}

func parseOK(out []byte) error {
	frames, err := ParseRFSFrames(out, []string{"OK"})
	if err != nil {
		return err
	}
	if hasTag(frames, "OK") {
		return nil
	}
	return ErrUnavailable
}

func parseEnsureInbox(out []byte) error {
	frames, err := ParseRFSFrames(out, []string{"OK"})
	if err != nil {
		return err
	}
	if f, ok := hasErrFrame(frames); ok {
		if bytes.Contains(f.Data, []byte("NOTFOUND")) {
			return ErrNotFound
		}
		return ErrUntrusted
	}
	if hasTag(frames, "OK") {
		return nil
	}
	return ErrUnavailable
}

const instructionsTotalMax = 96 * 1024

func isRustWhitespace(r rune) bool { return unicode.Is(unicode.White_Space, r) }

func trimEndUnicode(s string) string {
	return strings.TrimRightFunc(s, isRustWhitespace)
}

func trimUnicode(s string) string {
	return strings.TrimFunc(s, isRustWhitespace)
}

func ParseInstructions(out []byte) (string, error) {
	frames, err := ParseRFSFrames(out, []string{"FILE"})
	if err != nil {
		return "", err
	}
	if _, ok := hasErrFrame(frames); ok {
		return "", ErrUntrusted
	}
	var b strings.Builder
	for _, f := range frames {
		if f.Tag != "FILE" {
			continue
		}
		data := f.Data
		if valid := validPrefixIfTruncated(data); valid >= 0 {
			data = data[:valid]
		}
		line := utf8lossy.String(data)
		label, content, _ := strings.Cut(line, "\t")
		label = trimUnicode(label)
		content = trimEndUnicode(content)
		if content == "" {
			continue
		}
		if b.Len()+len(content) > instructionsTotalMax {
			b.WriteString("\n（" + label + " 太大，沒有載入）\n")
			continue
		}
		b.WriteString("\n\n## " + label + "\n\n" + content + "\n")
	}
	return b.String(), nil
}

func validPrefixIfTruncated(b []byte) int {
	i := 0
	for i < len(b) {
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size <= 1 {
			if !utf8.FullRune(b[i:]) && incompletePrefix(b[i:]) {
				return i
			}
			return -1
		}
		i += size
	}
	return -1
}

func incompletePrefix(b []byte) bool {
	if len(b) == 0 || len(b) >= 4 {
		return false
	}
	need := 0
	switch c := b[0]; {
	case c >= 0xC2 && c <= 0xDF:
		need = 2
	case c >= 0xE0 && c <= 0xEF:
		need = 3
	case c >= 0xF0 && c <= 0xF4:
		need = 4
	default:
		return false
	}
	if len(b) >= need {
		return false
	}
	for k := 1; k < len(b); k++ {
		lo, hi := byte(0x80), byte(0xBF)
		if k == 1 {
			switch b[0] {
			case 0xE0:
				lo = 0xA0
			case 0xED:
				hi = 0x9F
			case 0xF0:
				lo = 0x90
			case 0xF4:
				hi = 0x8F
			}
		}
		if b[k] < lo || b[k] > hi {
			return false
		}
	}
	return true
}

func ParseWritePrivateFiles(out []byte, files []PrivateFile) error {
	frames, err := ParseRFSFrames(out, []string{"HASH"})
	if err != nil {
		return err
	}
	if _, ok := hasErrFrame(frames); ok {
		return ErrUntrusted
	}
	returned := map[string]string{}
	for _, f := range frames {
		if f.Tag != "HASH" {
			continue
		}
		line, ok := utf8String(f.Data)
		if !ok {
			return ErrUnavailable
		}
		if name, h, found := strings.Cut(line, "\t"); found {
			returned[name] = trimUnicode(h)
		}
	}
	for _, f := range files {
		sum := sha256.Sum256(f.Data)
		got, ok := returned[f.Name]
		if !ok || got != hex.EncodeToString(sum[:]) {
			return ErrUntrusted
		}
	}
	return nil
}

func ParseInboxWrite(out []byte) error {
	frames, err := ParseRFSFrames(out, []string{"OK"})
	if err != nil {
		return ErrInboxUnavailable
	}
	if f, ok := hasErrFrame(frames); ok {
		if bytes.Contains(f.Data, []byte("FULL")) {
			return ErrInboxFull
		}
		return ErrInboxUnavailable
	}
	if hasTag(frames, "OK") {
		return nil
	}
	return ErrInboxUnavailable
}

func ParseInboxHas(out []byte, count int) ([]bool, error) {
	frames, err := ParseRFSFrames(out, []string{"HAS"})
	if err != nil {
		return nil, err
	}
	if _, ok := hasErrFrame(frames); ok {
		return nil, ErrUntrusted
	}
	for _, f := range frames {
		if f.Tag != "HAS" {
			continue
		}
		s, ok := utf8String(f.Data)
		if !ok {
			return nil, ErrUnavailable
		}
		bits := []bool{}
		for _, r := range trimUnicode(s) {
			bits = append(bits, r == '1')
		}
		if len(bits) == count {
			return bits, nil
		}
	}
	return nil, ErrUnavailable
}

type OutboxEntry struct {
	Name     string
	Size     uint64
	Modified uint64
	Changed  uint64
	Version  string
}

func (e OutboxEntry) JSON() map[string]any {
	return map[string]any{
		"name":      e.Name,
		"size":      e.Size,
		"modified":  e.Modified,
		"changed":   e.Changed,
		"version":   e.Version,
		"kept":      true,
		"keep_days": 14,
		"ttl_secs":  nil,
	}
}

func ParseOutboxList(out []byte, _ uint64) ([]OutboxEntry, error) {
	frames, err := ParseRFSFrames(out, []string{"ENTRY"})
	if err != nil {
		return nil, err
	}
	if _, ok := hasErrFrame(frames); ok {
		return nil, ErrUntrusted
	}
	files := []OutboxEntry{}
	for _, f := range frames {
		if f.Tag != "ENTRY" {
			continue
		}
		line, ok := utf8String(f.Data)
		if !ok {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		meta, hx, name := parts[0], parts[1], parts[2]
		tokens := strings.Fields(meta)
		if len(tokens) < 2 {
			continue
		}
		size, ok1 := parseU64(tokens[0])
		modified, ok2 := parseU64(tokens[1])
		if !ok1 || !ok2 {
			continue
		}
		var changed uint64
		if len(tokens) > 2 {
			if c, ok := parseU64(tokens[2]); ok {
				changed = c
			}
		}
		version := ""
		if len(tokens) > 3 {
			version = tokens[3] + "-" + strconv.FormatUint(size, 10)
			for _, t := range tokens[4:] {
				version += "-" + t
			}
		}
		if name == "" || strings.Contains(name, "/") || hasControl(name) {
			continue
		}
		if outbox.WithheldName(name) {
			continue
		}
		if outbox.ContentIsWithheld(hexBytes(hx)) {
			continue
		}
		files = append(files, OutboxEntry{Name: name, Size: size, Modified: modified, Changed: changed, Version: version})
	}
	sort.SliceStable(files, func(i, j int) bool {
		a, b := files[i], files[j]
		return outbox.ListOrderLess(int64(max(a.Modified, a.Changed)), int64(a.Modified), int64(max(b.Modified, b.Changed)), int64(b.Modified), a.Name, b.Name)
	})
	if len(files) > outbox.MaxEntries {
		files = files[:outbox.MaxEntries]
	}
	return files, nil
}

type ReadWithStat struct {
	Name    string
	Data    []byte
	Ino     uint64
	MtimeNS int64
	CtimeNS int64
}

func ParseOutboxRead(out []byte, name string) (ReadWithStat, error) {
	frames, err := ParseRFSFrames(out, []string{"STAT", "DATA"})
	if err != nil {
		return ReadWithStat{}, ErrFileUnavailable
	}
	if f, ok := hasErrFrame(frames); ok {
		switch {
		case bytes.Contains(f.Data, []byte("NOTFOUND")):
			return ReadWithStat{}, ErrFileNotFound
		case bytes.Contains(f.Data, []byte("TOOLARGE")):
			return ReadWithStat{}, ErrFileTooLarge
		}
		return ReadWithStat{}, ErrFileUnavailable
	}
	var stat *ReadWithStat
	var data []byte
	haveData := false
	for _, f := range frames {
		switch f.Tag {
		case "STAT":
			s, ok := utf8String(f.Data)
			if !ok {
				return ReadWithStat{}, ErrFileUnavailable
			}
			it := strings.Fields(s)
			if len(it) < 4 {
				return ReadWithStat{}, ErrFileUnavailable
			}
			ino, ok1 := parseU64(it[0])
			_, ok2 := parseU64(it[1])
			mt, ok3 := parseI128ish(it[2])
			ct, ok4 := parseI128ish(it[3])
			if !ok1 || !ok2 || !ok3 || !ok4 {
				return ReadWithStat{}, ErrFileUnavailable
			}
			stat = &ReadWithStat{Ino: ino, MtimeNS: mt, CtimeNS: ct}
		case "DATA":
			data = f.Data
			haveData = true
		}
	}
	if stat == nil || !haveData {
		return ReadWithStat{}, ErrFileUnavailable
	}
	stat.Name = name
	stat.Data = data
	return *stat, nil
}

type PhotoStat struct {
	Ino     uint64
	Size    uint64
	MtimeNS int64
}

func parseMtimeNS(s string) (int64, bool) {
	if v, ok := parseI128ish(s); ok {
		return v, true
	}
	sec, frac, found := strings.Cut(s, ".")
	if !found {
		return 0, false
	}
	secV, ok := parseI128ish(sec)
	if !ok {
		return 0, false
	}
	if len(frac) > 9 {
		frac = frac[:9]
	}
	for len(frac) < 9 {
		frac += "0"
	}
	nsec, ok := parseI128ish(frac)
	if !ok {
		return 0, false
	}
	return satAdd(satMul(secV, 1_000_000_000), nsec), true
}

func satMul(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	c := a * b
	if c/b != a {
		if (a < 0) != (b < 0) {
			return -1 << 63
		}
		return 1<<63 - 1
	}
	return c
}

func satAdd(a, b int64) int64 {
	c := a + b
	if a > 0 && b > 0 && c < 0 {
		return 1<<63 - 1
	}
	if a < 0 && b < 0 && c >= 0 {
		return -1 << 63
	}
	return c
}

func ParsePhotoStats(out []byte, count int) ([]*PhotoStat, error) {
	frames, err := ParseRFSFrames(out, []string{"STAT"})
	if err != nil {
		return nil, err
	}
	if _, ok := hasErrFrame(frames); ok {
		return nil, ErrUntrusted
	}
	stats := make([]*PhotoStat, count)
	for _, f := range frames {
		if f.Tag != "STAT" {
			continue
		}
		line, ok := utf8String(f.Data)
		if !ok {
			return nil, ErrUnavailable
		}
		it := strings.Fields(line)
		if len(it) < 1 {
			continue
		}
		idx, ok := parseUsize(it[0])
		if !ok || idx >= uint64(count) {
			continue
		}
		if len(it) < 2 {
			continue
		}
		ino, ok := parseU64(it[1])
		if !ok || len(it) < 3 {
			continue
		}
		size, ok := parseU64(it[2])
		if !ok || len(it) < 4 {
			continue
		}
		mt, ok := parseMtimeNS(it[3])
		if !ok {
			continue
		}
		stats[idx] = &PhotoStat{Ino: ino, Size: size, MtimeNS: mt}
	}
	return stats, nil
}

type PhotoResult struct {
	Data []byte
	Err  string
}

func ParsePhotoFetch(out []byte, rels [][]string, _ uint64, totalMax uint64) ([]PhotoResult, error) {
	count := len(rels)
	frames, err := ParseRFSFrames(out, []string{"PHOTO"})
	if err != nil {
		return nil, err
	}
	if _, ok := hasErrFrame(frames); ok {
		return nil, ErrUntrusted
	}
	results := make([]PhotoResult, count)
	for i := range results {
		results[i] = PhotoResult{Err: "not_found"}
	}
	var total uint64
	for _, f := range frames {
		if f.Tag != "PHOTO" {
			continue
		}
		data := f.Data
		lineEnd := bytes.IndexByte(data, '\n')
		if lineEnd < 0 {
			lineEnd = len(data)
		}
		meta, ok := utf8String(data[:lineEnd])
		if !ok {
			return nil, ErrUnavailable
		}
		it := strings.SplitN(meta, "\t", 3)
		idx, ok := parseUsize(it[0])
		if !ok || idx >= uint64(count) {
			continue
		}
		status := "ERR"
		if len(it) > 1 {
			status = it[1]
		}
		if status == "OK" {
			body := []byte{}
			if lineEnd < len(data) {
				body = data[lineEnd+1:]
			}
			if total+uint64(len(body)) > totalMax {
				results[idx] = PhotoResult{Err: "source_too_large"}
			} else {
				total += uint64(len(body))
				results[idx] = PhotoResult{Data: bytes.Clone(body)}
			}
			continue
		}
		reason := "not_found"
		if len(it) > 2 {
			reason = it[2]
		}
		switch reason {
		case "source_too_large":
			results[idx] = PhotoResult{Err: "source_too_large"}
		case "changed":
			results[idx] = PhotoResult{Err: "read_failed"}
		default:
			results[idx] = PhotoResult{Err: "not_found"}
		}
	}
	return results, nil
}

func ParseMeasure(out []byte) (core.Measured, error) {
	frames, err := ParseRFSFrames(out, []string{"MEASURE"})
	if err != nil {
		return core.Measured{}, err
	}
	if _, ok := hasErrFrame(frames); ok {
		return core.Measured{}, ErrUntrusted
	}
	for _, f := range frames {
		if f.Tag != "MEASURE" {
			continue
		}
		s, ok := utf8String(f.Data)
		if !ok {
			return core.Measured{}, ErrUnavailable
		}
		it := strings.Fields(s)
		if len(it) < 4 {
			return core.Measured{}, ErrUnavailable
		}
		ws, ok1 := parseU64(it[0])
		ob, ok2 := parseU64(it[1])
		files, ok3 := parseU64(it[2])
		if !ok1 || !ok2 || !ok3 {
			return core.Measured{}, ErrUnavailable
		}
		return core.Measured{WorkspaceBytes: ws, OutboxBytes: ob, Files: files, Truncated: it[3] == "1"}, nil
	}
	return core.Measured{}, ErrUnavailable
}

func ParsePruneOutbox(out []byte) (uint64, error) {
	frames, err := ParseRFSFrames(out, []string{"PRUNED"})
	if err != nil {
		return 0, err
	}
	if _, ok := hasErrFrame(frames); ok {
		return 0, ErrUntrusted
	}
	for _, f := range frames {
		if f.Tag != "PRUNED" {
			continue
		}
		s, ok := utf8String(f.Data)
		if !ok {
			return 0, ErrUnavailable
		}
		v, ok := parseU64(trimUnicode(s))
		if !ok {
			return 0, ErrUnavailable
		}
		return v, nil
	}
	return 0, ErrUnavailable
}
