package meeting

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	maxSlideBytes = 50 << 20
	slideLife     = 24 * time.Hour
	maxSlideName  = 200
	slideFolder   = "staged"
	slideMeta     = "meta.json"
)

var (
	errSlideType     = errors.New("unsupported_type")
	errSlideDecode   = errors.New("decode_failed")
	errSlidePassword = errors.New("pdf_password")
	errSlidePDF      = errors.New("pdf_broken")
	errSlidePages    = errors.New("too_many_pages")
	errSlideLarge    = errors.New("file_too_large")
	errSlideOther    = errors.New("slides_staged_by_other")
	errSlideNone     = errors.New("slides_none")
	errSlideProject  = errors.New("slides_other_project")
)

type StagedSlides struct {
	ID          string    `json:"id"`
	BotID       string    `json:"bot_id"`
	BotName     string    `json:"bot_name"`
	ProjectID   string    `json:"project_id"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	SizeBytes   int       `json:"size_bytes"`
	Pages       int       `json:"pages"`
	StagedAt    time.Time `json:"staged_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

var slideKinds = map[string]struct {
	ext    string
	config func(io.Reader) (image.Config, error)
}{
	"application/pdf": {ext: ".pdf"},
	"image/png":       {".png", png.DecodeConfig},
	"image/jpeg":      {".jpg", jpeg.DecodeConfig},
}

func checkSlides(contentType string, data []byte) (int, error) {
	kind, ok := slideKinds[contentType]
	switch {
	case len(data) > maxSlideBytes:
		return 0, errSlideLarge
	case !ok:
		return 0, errSlideType
	case kind.config == nil:
		return pdfPageCount(data)
	}
	magic := "\x89PNG\r\n\x1a\n"
	if contentType == "image/jpeg" {
		magic = "\xff\xd8\xff"
	}
	if !bytes.HasPrefix(data, []byte(magic)) {
		return 0, errSlideType
	}
	if c, err := kind.config(bytes.NewReader(data)); err != nil || c.Width < 1 || c.Height < 1 {
		return 0, errSlideDecode
	}
	return 1, nil
}

func slideName(raw, contentType string) string {
	if decoded, err := url.PathUnescape(raw); err == nil {
		raw = decoded
	}
	raw = raw[strings.LastIndexAny(raw, `/\`)+1:]
	raw = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(raw, "")))
	for len(raw) > maxSlideName {
		_, size := utf8.DecodeLastRuneInString(raw)
		raw = raw[:len(raw)-size]
	}
	if raw == "" || raw == "." || raw == ".." {
		return "slides" + slideKinds[contentType].ext
	}
	return raw
}

func (s *Service) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now()
	}
	return time.Now().UTC()
}

func (s *Service) chosenProject() string {
	if s.cfg.Project == nil {
		return ""
	}
	return s.cfg.Project()
}

func (s *Service) member(ctx context.Context, bot string) (project, name string) {
	if s.cfg.Member == nil {
		return "", ""
	}
	project, name, err := s.cfg.Member(ctx, bot)
	if err != nil {
		slog.Warn("meeting: the bot of a slide deck could not be read", "bot_id", bot, "error", err)
		return "", ""
	}
	return project, name
}

func (s *Service) slidePath(name string) string { return filepath.Join(s.cfg.Dir, slideFolder, name) }

func (s *Service) deckLocked() *StagedSlides {
	raw, err := os.ReadFile(s.slidePath(slideMeta))
	if err != nil {
		return nil
	}
	var v StagedSlides
	if json.Unmarshal(raw, &v) != nil || !recordID.MatchString(v.ID) || !s.now().Before(v.ExpiresAt) {
		s.dropLocked()
		return nil
	}
	if _, err := os.Stat(s.slidePath(v.ID)); err != nil {
		s.dropLocked()
		return nil
	}
	return &v
}

func (s *Service) dropLocked() bool {
	found, err := os.ReadDir(s.slidePath(""))
	if err != nil {
		return false
	}
	removed := false
	for _, f := range found {
		if err := os.Remove(s.slidePath(f.Name())); err != nil {
			slog.Warn("meeting: a staged slide file could not be removed", "error", err)
			continue
		}
		removed = true
	}
	return removed
}

func (s *Service) sweepSlides() {
	s.deckMu.Lock()
	defer s.deckMu.Unlock()
	v := s.deckLocked()
	found, err := os.ReadDir(s.slidePath(""))
	if err != nil {
		return
	}
	for _, f := range found {
		if v == nil || f.Name() != slideMeta && f.Name() != v.ID {
			_ = os.Remove(s.slidePath(f.Name()))
		}
	}
}

func (s *Service) writeSlide(name string, data []byte) error {
	f, err := os.CreateTemp(s.slidePath(""), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(0o600), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.slidePath(name))
}

func (s *Service) stageSlides(ctx context.Context, bot, filename, contentType string, data []byte) (StagedSlides, error) {
	project, botName := s.member(ctx, bot)
	if project == "" || project != s.chosenProject() || !s.cfg.Entry(ctx, bot) {
		return StagedSlides{}, ErrNotEntry
	}
	pages, err := checkSlides(contentType, data)
	if err != nil {
		return StagedSlides{}, err
	}
	s.deckMu.Lock()
	defer s.deckMu.Unlock()
	old := s.deckLocked()
	if old != nil && old.ProjectID == project && old.BotID != bot {
		return StagedSlides{}, errSlideOther
	}
	if err := errors.Join(os.MkdirAll(s.slidePath(""), 0o700), os.Chmod(s.slidePath(""), 0o700)); err != nil {
		return StagedSlides{}, err
	}
	now := s.now()
	v := StagedSlides{db.NewULID(), bot, botName, project, slideName(filename, contentType), contentType, len(data), pages, now, now.Add(slideLife)}
	meta, err := json.Marshal(v)
	if err != nil {
		return StagedSlides{}, err
	}
	if err := s.writeSlide(v.ID, data); err != nil {
		return StagedSlides{}, err
	}
	if err := s.writeSlide(slideMeta, meta); err != nil {
		_ = os.Remove(s.slidePath(v.ID))
		return StagedSlides{}, err
	}
	if old != nil {
		_ = os.Remove(s.slidePath(old.ID))
	}
	sum := sha256.Sum256([]byte(v.Filename))
	slog.Info("meeting: slides staged", "bot_id", bot, "filename_sha256", hex.EncodeToString(sum[:])[:12], "filename_len", len(v.Filename), "size_bytes", v.SizeBytes, "pages", v.Pages)
	return v, nil
}

func (s *Service) stagedSlides() *StagedSlides {
	s.deckMu.Lock()
	defer s.deckMu.Unlock()
	v := s.deckLocked()
	if v == nil || v.ProjectID != s.chosenProject() {
		return nil
	}
	return v
}

func (s *Service) openSlides(ctx context.Context) (*StagedSlides, *os.File, error) {
	live := ""
	if m := s.Current(); m != nil && m.State != Ended && m.State != Failed {
		live, _ = s.member(ctx, m.BotID)
		if live == "" {
			return nil, nil, errSlideProject
		}
	}
	s.deckMu.Lock()
	defer s.deckMu.Unlock()
	v := s.deckLocked()
	switch {
	case v == nil:
		return nil, nil, errSlideNone
	case v.ProjectID != s.chosenProject() || live != "" && v.ProjectID != live:
		return nil, nil, errSlideProject
	}
	f, err := os.Open(s.slidePath(v.ID))
	if err != nil {
		return nil, nil, errSlideNone
	}
	return v, f, nil
}

func (s *Service) removeSlides() bool {
	s.deckMu.Lock()
	defer s.deckMu.Unlock()
	return s.dropLocked()
}

func (s *Service) meetingOver(ctx context.Context, bot string) {
	project, _ := s.member(ctx, bot)
	s.deckMu.Lock()
	defer s.deckMu.Unlock()
	if v := s.deckLocked(); v != nil && v.ProjectID == project {
		s.dropLocked()
	}
}
