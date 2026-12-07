package releasetriagecheck

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"
)

type Bucket string

const (
	BucketKept      Bucket = "kept"
	BucketDropped   Bucket = "dropped"
	BucketUnmatched Bucket = "unmatched"
)

type Entry struct {
	ID         string   `json:"id"`
	Text       string   `json:"text"`
	Bucket     Bucket   `json:"bucket"`
	Categories []string `json:"categories"`
	Rules      []string `json:"rules"`
}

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
	for _, line := range rustLines(body) {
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

func buildEntries(kind string, sec Section) ([]Entry, error) {
	texts := splitEntryTexts(sec.Body)
	entries := make([]Entry, 0, len(texts))
	for _, text := range texts {
		c, ok := classify(kind, text)
		if !ok {
			return nil, fmt.Errorf("%s 沒有分診規則", kind)
		}
		entries = append(entries, Entry{
			ID:         entryID(kind, sec.Version, text),
			Text:       text,
			Bucket:     c.Bucket,
			Categories: c.Categories,
			Rules:      c.Rules,
		})
	}
	return entries, nil
}
