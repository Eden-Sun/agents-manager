package joiner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/entry"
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
	CodeAlone          = "participant_left"
	CodeReloaded       = "page_reloaded"
	CodeConnectionLost = "connection_lost"
	CodeBrowserGone    = "browser_gone"
	CodeWatchdog       = "watchdog"
	CodeLeft           = "left"
	CodeMeetingChanged = "meeting_changed"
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
	CodeRefused:        "加入遭拒，請確認會議是否開放訪客、密碼是否正確，或是否卡在等候室 / Join refused: check whether guest access is open, the password is correct, or a waiting room requires approval",
	CodeNoAudio:        "會議頁面沒有建立語音連線 / The meeting page opened no audio connection",
	CodeCancelled:      "已取消加入 / Joining was cancelled",
	CodeInsecure:       "會議頁面轉到非 https 的網址 / The meeting page led to an address without https",
	CodeAlone:          "會議裡沒有其他人 / Nobody else is in the meeting",
	CodeReloaded:       "會議頁面重新載入 / The meeting page was reloaded",
	CodeConnectionLost: "會議連線中斷 / Meeting connection lost",
	CodeBrowserGone:    "會議瀏覽器已結束 / The meeting browser ended",
	CodeWatchdog:       "daemon 沒有回應，頁面已離開 / The page left because the daemon did not answer",
	CodeLeft:           "已離開會議 / Left the meeting",
	CodeMeetingChanged: "會議已換成另一場 / The meeting was replaced by another one",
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

type JoinTiming struct {
	Prepared                                                               bool
	Browser, Tab, Load, Form, Consent, Join, FirstCount, AloneGrace, Total time.Duration
}

func (j *Joiner) Steps() []any {
	t := j.Timing()
	steps := []any{"prepared", t.Prepared}
	for _, one := range []struct {
		name string
		took time.Duration
	}{
		{"browser_ms", t.Browser}, {"tab_ms", t.Tab}, {"load_ms", t.Load}, {"form_ms", t.Form}, {"consent_ms", t.Consent},
		{"join_ms", t.Join}, {"first_count_ms", t.FirstCount}, {"alone_grace_ms", t.AloneGrace}, {"page_ms", t.Total},
	} {
		steps = append(steps, one.name, one.took.Milliseconds())
	}
	return steps
}

func (j *Joiner) Timing() JoinTiming {
	if s := j.current(); s != nil {
		return s.times
	}
	return JoinTiming{}
}

type Config struct {
	Dir         string
	Chrome      string
	Name        func() string
	Slides      bool
	SlidesEvent func(payload string)
}

type timing struct {
	load, form, refused, joined   time.Duration
	poll, answer, grace, relink   time.Duration
	silence, alone, initialWait   time.Duration
	speakerDebounce, speakerGrace time.Duration
}

var defaultTiming = timing{
	load: 20 * time.Second, form: 15 * time.Second, refused: 8 * time.Second, joined: 25 * time.Second,
	poll: 500 * time.Millisecond, answer: 1500 * time.Millisecond, grace: 2 * time.Second, relink: 10 * time.Second,
	silence: 5 * time.Second, alone: 3 * time.Minute, initialWait: 10 * time.Minute,
	speakerDebounce: 200 * time.Millisecond, speakerGrace: 2 * time.Second,
}

type Joiner struct {
	cfg     Config
	profile pageProfile
	timing  timing
	extra   []string
	slot    sync.Mutex
	warmMu  sync.Mutex
	warm    *session
	expiry  *time.Timer

	mu  sync.Mutex
	id  string
	now *session
}

func New(cfg Config) (*Joiner, error) {
	p, err := loadProfile(profileJSON)
	if err != nil {
		return nil, err
	}
	if cfg.Slides {
		token := make([]byte, 16)
		if _, err := rand.Read(token); err != nil {
			return nil, err
		}
		p.Slides = true
		p.SlidesToken = hex.EncodeToString(token)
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

func (j *Joiner) participant() string {
	return j.participantFor("")
}

func (j *Joiner) participantFor(override string) string {
	raw := override
	if raw == "" && j.cfg.Name != nil {
		raw = j.cfg.Name()
	}
	if raw == "" {
		return guestName
	}
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Quotation_Mark, unicode.Zl, unicode.Zp) || r == '`' {
			return -1
		}
		return r
	}, raw))
	if name == "" {
		return guestName
	}
	runes := []rune(name)
	return strings.TrimSpace(string(runes[:min(len(runes), 40-len(mark))])) + mark
}

func (j *Joiner) Prepare(ctx context.Context) error {
	return j.prepare(ctx, 5*time.Minute)
}

func (j *Joiner) prepare(ctx context.Context, ttl time.Duration) error {
	j.warmMu.Lock()
	defer j.warmMu.Unlock()
	if ctx.Err() != nil {
		return failure(CodeCancelled, "")
	}
	if j.warm != nil {
		return nil
	}
	s, err := j.start(ctx)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		s.Leave()
		return failure(CodeCancelled, "")
	}
	j.warm = s
	j.expiry = time.AfterFunc(ttl, func() { j.discard(s) })
	return nil
}

func (j *Joiner) Discard() { j.discard(nil) }

func (j *Joiner) discard(expected *session) {
	j.warmMu.Lock()
	defer j.warmMu.Unlock()
	if j.warm != nil && (expected == nil || j.warm == expected) {
		j.takeLocked().Leave()
	}
}

func (j *Joiner) takeLocked() *session {
	s := j.warm
	if s != nil {
		j.expiry.Stop()
		j.warm, j.expiry = nil, nil
	}
	return s
}

func (j *Joiner) start(ctx context.Context) (*session, error) {
	start := time.Now()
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
	s.times.Browser = time.Since(start)
	return s, nil
}

func (j *Joiner) open(ctx context.Context, link, password string) (*session, error) {
	return j.openAs(ctx, "", link, password, time.Time{})
}

func (j *Joiner) openAs(ctx context.Context, name, link, password string, startAt time.Time) (*session, error) {
	start := time.Now()
	if !entry.Link(link) {
		return nil, failure(CodeBadLink, "")
	}
	if !entry.Password(password) {
		return nil, failure(CodeBadPassword, "")
	}
	j.warmMu.Lock()
	if ctx.Err() != nil {
		j.warmMu.Unlock()
		return nil, failure(CodeCancelled, "")
	}
	s, err := j.takeLocked(), error(nil)
	if s == nil {
		s, err = j.start(ctx)
	} else {
		s.times.Prepared = true
	}
	j.warmMu.Unlock()
	if err != nil {
		return nil, err
	}
	s.startAt = startAt
	if fail := s.join(ctx, link, password, j.participantFor(name)); fail != nil {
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
	s.times.Total = time.Since(start)
	return s, nil
}
