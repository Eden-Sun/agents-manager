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
	CodeBadLink:        "會議連結必須是完整的 https 網址 / The meeting link must be a complete https address",
	CodeBadPassword:    "沒有會議密碼，或密碼無法使用 / The meeting password is missing or not usable",
	CodeBusy:           "另一場會議還沒結束 / Another meeting is still open",
	CodeNoBrowser:      "daemon 主機沒有安裝 Chrome for Testing（agent-browser install） / Chrome for Testing is not installed on the daemon's host (agent-browser install)",
	CodeBrowserFailed:  "會議瀏覽器無法啟動 / The meeting browser could not be started",
	CodeLeftover:       "上一場會議的瀏覽器關不掉 / The browser of an earlier meeting could not be closed",
	CodePageFailed:     "會議頁面無法載入 / The meeting page did not load",
	CodeFormChanged:    "會議頁面沒有預期的表單 / The meeting page does not show the expected form",
	CodeRefused:        "會議頁面停在表單，密碼可能錯誤 / The meeting page stayed at its form; the password is probably wrong",
	CodeNoAudio:        "會議頁面沒有建立語音連線 / The meeting page opened no audio connection",
	CodeCancelled:      "已取消加入 / Joining was cancelled",
	CodeInsecure:       "會議頁面轉到非 https 的網址 / The meeting page led to an address without https",
	CodeCountUnread:    "讀不到參與人數 / The number of participants cannot be read",
	CodeAlone:          "會議裡沒有其他人 / Nobody else is in the meeting",
	CodeOthers:         "會議裡有其他人 / Somebody else is in the meeting",
	CodeReloaded:       "會議頁面重新載入 / The meeting page was reloaded",
	CodeConnectionLost: "會議連線中斷 / Meeting connection lost",
	CodeBrowserGone:    "會議瀏覽器已結束 / The meeting browser ended",
	CodeWatchdog:       "daemon 沒有回應，頁面已離開 / The page left because the daemon did not answer",
	CodeLeft:           "已離開會議 / Left the meeting",
}

type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return "meeting: " + e.Message }

func (e *Error) Problem() (code, message string) { return e.Code, e.Message }

func failure(code, detail string) *Error {
	m := messages[code]
	if detail != "" {
		m += ": " + detail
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
	silence, alone              time.Duration
}

var defaultTiming = timing{
	load: 20 * time.Second, form: 15 * time.Second, refused: 8 * time.Second, joined: 25 * time.Second,
	poll: 500 * time.Millisecond, answer: 1500 * time.Millisecond, grace: 2 * time.Second, relink: 10 * time.Second,
	silence: 5 * time.Second, alone: 10 * time.Minute,
}

type Joiner struct {
	cfg     Config
	profile pageProfile
	timing  timing
	extra   []string
	slot    sync.Mutex

	mu  sync.Mutex
	id  string
	now *session
}

func New(cfg Config) (*Joiner, error) {
	p, err := loadProfile(profileJSON)
	if err != nil {
		return nil, err
	}
	return &Joiner{cfg: cfg, profile: p, timing: defaultTiming}, nil
}

func (j *Joiner) cleanup() error {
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

func checkLink(link string) bool {
	if len(link) > 2048 || !plain(link) {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && u.Hostname() != "" && u.User == nil && u.Scheme == "https"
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

func (j *Joiner) open(ctx context.Context, link, password string) (*session, error) {
	if !checkLink(link) {
		return nil, failure(CodeBadLink, "")
	}
	if password == "" || len(password) > 64 || !plain(password) {
		return nil, failure(CodeBadPassword, "")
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
	b, err := startBrowser(ctx, j.cfg.Dir, chrome, j.profile.Language, j.extra, s.event)
	if err != nil {
		slog.Warn("meeting: the browser could not be started", "error", err)
		code := CodeBrowserFailed
		if ctx.Err() != nil {
			code = CodeCancelled
		}
		s.end(code)
		<-s.done
		return nil, failure(code, "")
	}
	s.watch(b)
	if fail := s.join(ctx, link, password, guestName); fail != nil {
		if ctx.Err() != nil {
			fail = failure(CodeCancelled, "")
		}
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
