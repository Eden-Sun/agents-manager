package agyimages

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

var ImageTools = []string{"generate_image"}

type Snapshot map[string]struct{}

func (s Snapshot) Sorted() []string {
	out := make([]string, 0, len(s))
	for k := range s {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return pathLess(out[i], out[j]) })
	return out
}

func (s Snapshot) Difference(base Snapshot) Snapshot {
	out := Snapshot{}
	for k := range s {
		if _, ok := base[k]; !ok {
			out[k] = struct{}{}
		}
	}
	return out
}

func lines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	out := strings.Split(s, "\n")
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

func pathLess(a, b string) bool {
	ac, bc := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(ac) && i < len(bc); i++ {
		if ac[i] != bc[i] {
			return ac[i] < bc[i]
		}
	}
	return len(ac) < len(bc)
}

type Found struct {
	Rel    string
	Kind   string
	SHA256 string
	Bytes  []byte
}

type Source interface {
	Size(rel string) (int64, bool)
	Read(rel string) ([]byte, bool)
}

type Prefetched struct {
	Sizes map[string]int64
	Bytes map[string][]byte
}

func (p Prefetched) Size(rel string) (int64, bool)  { v, ok := p.Sizes[rel]; return v, ok }
func (p Prefetched) Read(rel string) ([]byte, bool) { v, ok := p.Bytes[rel]; return v, ok }

type LocalSource struct{ Root string }

func (l LocalSource) Size(rel string) (int64, bool) {
	fi, err := os.Lstat(filepath.Join(l.Root, rel))
	if err != nil || !fi.Mode().IsRegular() {
		return 0, false
	}
	return fi.Size(), true
}

func (l LocalSource) Read(rel string) ([]byte, bool) {
	root, err := os.OpenRoot(l.Root)
	if err != nil {
		return nil, false
	}
	defer root.Close()
	link, err := root.Lstat(rel)
	if err != nil || !link.Mode().IsRegular() {
		return nil, false
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !os.SameFile(link, st) {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	return b, err == nil && len(b) <= MaxBytes
}

func Sniff(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return "jpg"
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case bytes.HasPrefix(head, []byte("GIF87a")) || bytes.HasPrefix(head, []byte("GIF89a")):
		return "gif"
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return "webp"
	}
	return ""
}

func MimeOf(kind string) string {
	switch kind {
	case "jpg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	}
	return "image/webp"
}

func LooksLikeImage(rel string) bool {
	switch strings.ToLower(strings.TrimPrefix(path.Ext(rel), ".")) {
	case "png", "jpg", "jpeg", "gif", "webp":
		return true
	}
	return false
}

func Excluded(rel string) bool {
	for _, c := range strings.Split(rel, "/") {
		if strings.HasPrefix(c, ".") || c == "scratch" {
			return true
		}
	}
	return false
}

func TakeSnapshot(convDir string) (Snapshot, error) {
	out := Snapshot{}
	fi, err := os.Stat(convDir)
	if err != nil || !fi.IsDir() {
		return out, nil
	}
	return out, walk(convDir, "", out)
}

func walk(root, rel string, out Snapshot) error {
	entries, err := os.ReadDir(filepath.Join(root, rel))
	if err != nil {
		return err
	}
	for _, e := range entries {
		child := e.Name()
		if rel != "" {
			child = rel + "/" + e.Name()
		}
		if Excluded(child) {
			continue
		}
		fi, err := os.Lstat(filepath.Join(root, child))
		if err != nil {
			return err
		}
		switch {
		case fi.IsDir():
			if err := walk(root, child, out); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			out[child] = struct{}{}
		}
	}
	return nil
}

func ParseListing(out string) Snapshot {
	s := Snapshot{}
	for _, l := range lines(out) {
		l = strings.TrimPrefix(l, "./")
		if l == "" || Excluded(l) {
			continue
		}
		s[l] = struct{}{}
	}
	return s
}

func RemoteListScript(brain string) string {
	return fmt.Sprintf("cd %s 2>/dev/null && find . \\( -name '.?*' -o -name scratch \\) -prune -o -type f -print; :", herdr.ShQuote(brain))
}

func RemoteFetchScript(brain string, rels []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "cd %s 2>/dev/null || exit 0; ", herdr.ShQuote(brain))
	for i, rel := range rels {
		f := herdr.ShQuote("./" + rel)
		fmt.Fprintf(&b, "if [ -f %s ] && [ ! -L %s ]; then n=$(wc -c < %s | tr -d ' '); echo \"@@%d $n\"; if [ \"$n\" -le %d ]; then base64 < %s | tr -d '\\n'; echo; fi; fi; ", f, f, f, i, MaxBytes, f)
	}
	b.WriteString(":")
	return b.String()
}

func ParseFetch(out string, rels []string) Prefetched {
	p := Prefetched{Sizes: map[string]int64{}, Bytes: map[string][]byte{}}
	cur := -1
	for _, line := range lines(out) {
		if rest, ok := strings.CutPrefix(line, "@@"); ok {
			cur = -1
			parts := strings.Split(rest, " ")
			if len(parts) < 2 {
				continue
			}
			i, err1 := strconv.Atoi(parts[0])
			sz, err2 := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 64)
			if err1 == nil && err2 == nil && i >= 0 && i < len(rels) {
				p.Sizes[rels[i]] = int64(sz)
				cur = i
			}
			continue
		}
		if cur >= 0 {
			i := cur
			cur = -1
			if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line)); err == nil {
				p.Bytes[rels[i]] = b
			}
		}
	}
	return p
}

func Select(newSet Snapshot, src Source, known map[string]struct{}) Collected {
	var out Collected
	seen := map[string]struct{}{}
	for k := range known {
		seen[k] = struct{}{}
	}
	for _, rel := range newSet.Sorted() {
		size, ok := src.Size(rel)
		if !ok {
			out.Unreadable++
			continue
		}
		if size > MaxBytes {
			if LooksLikeImage(rel) {
				out.TooLarge++
			}
			continue
		}
		b, ok := src.Read(rel)
		if !ok {
			out.Unreadable++
			continue
		}
		kind := Sniff(b)
		if kind == "" {
			continue
		}
		sum := sha256.Sum256(b)
		h := hex.EncodeToString(sum[:])
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		if len(out.Images) >= MaxPerTurn {
			out.OverLimit++
			continue
		}
		out.Images = append(out.Images, Found{Rel: rel, Kind: kind, SHA256: h, Bytes: b})
	}
	return out
}

func ImageQuotaSince(jsonl, since string) *string {
	sinceT, err := time.Parse(time.RFC3339Nano, since)
	if err != nil {
		return nil
	}
	imageCall := false
	for _, l := range lines(jsonl) {
		var v map[string]any
		if json.Unmarshal([]byte(l), &v) != nil {
			continue
		}
		t, _ := v["type"].(string)
		switch {
		case t == "PLANNER_RESPONSE":
			imageCall = false
			if calls, ok := v["tool_calls"].([]any); ok {
				for _, c := range calls {
					if m, ok := c.(map[string]any); ok {
						if n, ok := m["name"].(string); ok && isImageTool(n) {
							imageCall = true
						}
					}
				}
			}
		case t == "GENERIC" && imageCall:
			if h := imageFailureHint(v, sinceT); h != nil {
				return h
			}
		}
	}
	return nil
}

func isImageTool(n string) bool {
	for _, t := range ImageTools {
		if t == n {
			return true
		}
	}
	return false
}

func imageFailureHint(v map[string]any, since time.Time) *string {
	if s, _ := v["status"].(string); s != "ERROR" {
		return nil
	}
	e, ok := v["error"].(string)
	if !ok {
		return nil
	}
	e = strings.TrimLeft(e, " \t\r\n")
	if !strings.HasPrefix(strings.ToLower(e), QuotaBanner) {
		return nil
	}
	ca, ok := v["created_at"].(string)
	if !ok {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, ca)
	if err != nil || at.Before(since) {
		return nil
	}
	hint := ""
	if i := strings.Index(e, "reset after "); i >= 0 {
		tail := e[i:]
		end := strings.IndexFunc(tail, func(r rune) bool {
			return !(r < 128 && (r == ' ' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'))
		})
		if end < 0 {
			end = len(tail)
		}
		hint = strings.TrimSpace(tail[:end])
	}
	return &hint
}
