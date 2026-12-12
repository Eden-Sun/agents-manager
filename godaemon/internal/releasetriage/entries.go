package releasetriage

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const bucketUnmatched = "unmatched"

func normalize(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func entryID(kind, version, text string) string {
	sum := sha1.Sum([]byte(kind + "|" + version + "|" + normalize(text)))
	return hex.EncodeToString(sum[:])[:10]
}

func splitEntryTexts(body string) []string {
	var out []string
	open := false
	for line := range strings.Lines(body) {
		if cut, ok := strings.CutSuffix(line, "\n"); ok {
			line = strings.TrimSuffix(cut, "\r")
		}
		if rest, ok := strings.CutPrefix(line, "- "); ok {
			out = append(out, rest)
			open = true
		} else if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			open = false
		} else if open && len(out) > 0 {
			out[len(out)-1] += " " + line
		}
	}
	texts := make([]string, 0, len(out))
	for _, t := range out {
		if n := normalize(t); n != "" {
			texts = append(texts, n)
		}
	}
	return texts
}

func BuildEntries(kind string, sec changelog.Section) ([]triageledger.Entry, error) {
	texts := splitEntryTexts(sec.Body)
	entries := make([]triageledger.Entry, 0, len(texts))
	for _, text := range texts {
		c, ok := classify(kind, text)
		if !ok {
			return nil, fmt.Errorf("%s 沒有分診規則", kind)
		}
		entries = append(entries, triageledger.Entry{
			ID: entryID(kind, sec.Version, text), Text: text, Bucket: c.bucket, Categories: c.categories, Rules: c.rules,
		})
	}
	return entries, nil
}
