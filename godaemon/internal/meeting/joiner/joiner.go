package joiner

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	CodeBadLink        = "bad_link"
	CodeBadPassword    = "bad_password"
	CodeBadName        = "bad_name"
	CodeBusy           = "busy"
	CodeNoBrowser      = "no_browser"
	CodeBrowserFailed  = "browser_failed"
	CodeLeftover       = "leftover_browser"
	CodePageFailed     = "page_failed"
	CodeFormChanged    = "form_changed"
	CodeRefused        = "refused"
	CodeNoAudio        = "no_audio"
	CodeCancelled      = "cancelled"
	CodeInsecure       = "insecure_page"
	CodeCountUnread    = "count_unreadable"
	CodeAlone          = "participant_left"
	CodeOthers         = "other_joined"
	CodeReloaded       = "page_reloaded"
	CodeConnectionLost = "connection_lost"
	CodeBrowserGone    = "browser_gone"
	CodeWatchdog       = "watchdog"
	CodeLeft           = "left"
)

var messages = map[string]string{
	CodeBadLink:       "The meeting link must be a complete https address.",
	CodeBadPassword:   "The meeting password is missing or not usable.",
	CodeBadName:       "The guest name is missing or not usable.",
	CodeBusy:          "Another meeting is still open.",
	CodeNoBrowser:     "Chrome for Testing is not installed on the daemon's host (agent-browser install).",
	CodeBrowserFailed: "The meeting browser could not be started.",
	CodeLeftover:      "The browser of an earlier meeting could not be closed.",
	CodePageFailed:    "The meeting page did not load.",
	CodeFormChanged:   "The meeting page does not show the expected form.",
	CodeRefused:       "The meeting page stayed at its form; the password is probably wrong.",
	CodeNoAudio:       "The meeting page opened no audio connection.",
	CodeCancelled:     "Joining was cancelled.",
	CodeInsecure:      "The meeting page led to an address without https.",
	CodeCountUnread:   "The number of participants cannot be read.",
	CodeAlone:         "Nobody else is in the meeting.",
	CodeOthers:        "Somebody else is in the meeting.",
	CodeBrowserGone:   "The meeting browser ended.",
	CodeWatchdog:      "The page left because the daemon did not answer.",
}

type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return "meeting: " + e.Message }

func failure(code, detail string) *Error {
	m := messages[code]
	if detail != "" {
		m += " " + detail
	}
	return &Error{Code: code, Message: m}
}

type Config struct {
	Dir    string
	Chrome string
}

type timing struct {
	load, form, refused, joined time.Duration
	poll, answer, grace, relink time.Duration
	silence                     time.Duration
}

var defaultTiming = timing{
	load: 20 * time.Second, form: 15 * time.Second, refused: 8 * time.Second, joined: 25 * time.Second,
	poll: 500 * time.Millisecond, answer: 1500 * time.Millisecond, grace: 2 * time.Second, relink: 10 * time.Second,
	silence: 5 * time.Second,
}

type Joiner struct {
	cfg       Config
	profile   pageProfile
	timing    timing
	allowHTTP bool
	extra     []string
	slot      sync.Mutex
}

func New(cfg Config) (*Joiner, error) {
	p, err := loadProfile(profileJSON)
	if err != nil {
		return nil, err
	}
	return &Joiner{cfg: cfg, profile: p, timing: defaultTiming}, nil
}

func (j *Joiner) Cleanup() error {
	if !j.slot.TryLock() {
		return failure(CodeBusy, "")
	}
	defer j.slot.Unlock()
	if err := clearBrowser(j.cfg.Dir); err != nil {
		slog.Warn("meeting: the browser of an earlier meeting could not be closed", "error", err)
		return failure(CodeLeftover, "")
	}
	return nil
}

func (j *Joiner) checkLink(link string) bool {
	if len(link) > 2048 || !plain(link) {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "https" || j.allowHTTP && u.Scheme == "http")
}

func plain(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (j *Joiner) chrome() (string, bool) {
	if j.cfg.Chrome != "" {
		_, err := os.Stat(j.cfg.Chrome)
		return j.cfg.Chrome, err == nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	return findChrome(home)
}

func (j *Joiner) Join(ctx context.Context, link, password, name string) (*Session, error) {
	if !j.checkLink(link) {
		return nil, failure(CodeBadLink, "")
	}
	if password == "" || len(password) > 64 || !plain(password) {
		return nil, failure(CodeBadPassword, "")
	}
	if name == "" || len(name) > 64 || !plain(name) {
		return nil, failure(CodeBadName, "")
	}
	chrome, ok := j.chrome()
	if !ok {
		return nil, failure(CodeNoBrowser, "")
	}
	if !j.slot.TryLock() {
		return nil, failure(CodeBusy, "")
	}
	if err := os.MkdirAll(j.cfg.Dir, 0o700); err != nil {
		j.slot.Unlock()
		return nil, failure(CodeBrowserFailed, "")
	}
	if err := clearBrowser(j.cfg.Dir); err != nil {
		slog.Warn("meeting: the browser of an earlier meeting could not be closed", "error", err)
		j.slot.Unlock()
		return nil, failure(CodeLeftover, "")
	}
	s := newSession(j)
	b, err := startBrowser(ctx, j.cfg.Dir, chrome, j.profile.Language, j.extra)
	if err != nil {
		slog.Warn("meeting: the browser could not be started", "error", err)
		s.end(CodeBrowserFailed)
		<-s.done
		return nil, failure(CodeBrowserFailed, "")
	}
	s.watch(b)
	if fail := s.join(ctx, b, link, password, name); fail != nil {
		s.end(fail.Code)
		<-s.done
		if r := s.Reason(); r != fail.Code {
			fail = failure(r, "")
		}
		return nil, fail
	}
	slog.Info("meeting: joined", "pid", b.record.PID)
	return s, nil
}
