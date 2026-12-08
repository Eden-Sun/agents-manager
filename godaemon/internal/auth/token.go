package auth

import (
	"crypto/subtle"
	"errors"
	"os"
	"strings"
	"sync"
)

type Token interface {
	Current() (string, error)
}

type fixedToken string

func Fixed(s string) Token {
	return fixedToken(s)
}

func (f fixedToken) Current() (string, error) {
	if f == "" {
		return "", errors.New("token 是空的")
	}
	return string(f), nil
}

type FileToken struct {
	path string
	mu   sync.Mutex
	info os.FileInfo
	tok  string
}

func NewFileToken(path string) (*FileToken, error) {
	t := &FileToken{path: path}
	if _, err := t.Current(); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *FileToken) Current() (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	fi, err := os.Stat(t.path)
	if err != nil {
		t.forget()
		return "", err
	}
	if t.info != nil && os.SameFile(fi, t.info) && fi.Size() == t.info.Size() && fi.ModTime().Equal(t.info.ModTime()) {
		return t.tok, nil
	}
	raw, err := os.ReadFile(t.path)
	if err != nil {
		t.forget()
		return "", err
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		t.forget()
		return "", errors.New(t.path + " 是空的")
	}
	t.info, t.tok = fi, tok
	return tok, nil
}

func (t *FileToken) forget() {
	t.info, t.tok = nil, ""
}

func tokenMatches(src Token, presented string) bool {
	if src == nil || presented == "" {
		return false
	}
	want, err := src.Current()
	if err != nil || want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented), []byte(want)) == 1
}
