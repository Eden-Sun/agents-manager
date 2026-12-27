package meetingguest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	Label    = "am-meeting-guest"
	IDPrefix = "meeting-guest:"

	recordFile = "meeting-guest.json"
	folderName = "meeting-guest"
	outputMax  = 4 << 20
)

const (
	CodeBusy          = "guest_busy"
	CodeOffline       = "guest_host_offline"
	CodeCLI           = "guest_cli_unsupported"
	CodeNotRestricted = "guest_not_restricted"
	CodeLogin         = "guest_not_logged_in"
	CodeDialog        = "guest_dialog"
	CodeStart         = "guest_start_failed"
	CodeBriefingEmpty = "briefing_empty"
	CodeBriefingLong  = "briefing_too_long"
	CodeGone          = "guest_gone"
	CodeWishes        = "wishes_failed"
)

type Error struct {
	Code  string
	Cause error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return "meetingguest: " + e.Code + ": " + e.Cause.Error()
	}
	return "meetingguest: " + e.Code
}

func (e *Error) Problem() (string, string) { return e.Code, "" }

func (e *Error) Unwrap() error { return e.Cause }

func fail(code string, cause error) *Error { return &Error{Code: code, Cause: cause} }

type Host interface {
	Known(host string) (connected, configured bool)
	Exec(ctx context.Context, host, script string, stdin []byte) (code int, stdout string, err error)
	OpenPane(ctx context.Context, host, label string) (workspace, pane string, err error)
	ClosePane(ctx context.Context, host, workspace, label string) error
	SweepPanes(ctx context.Context, host, label string) error
	Type(ctx context.Context, host, pane, line string) error
	Screen(ctx context.Context, host, pane string, styled bool) (string, error)
	SendText(ctx context.Context, host, pane, text string) error
	SendKeys(ctx context.Context, host, pane string, keys []string) error
	Claude(ctx context.Context, host, pane string) (pid int, err error)
}

type Timing struct {
	Settle   time.Duration
	Began    time.Duration
	Poll     time.Duration
	Follow   time.Duration
	Ready    time.Duration
	Probe    time.Duration
	Briefing time.Duration
	Wishes   time.Duration
	Cleanup  time.Duration
}

func DefaultTiming() Timing {
	return Timing{
		Settle: 500 * time.Millisecond, Began: 5 * time.Second, Poll: 200 * time.Millisecond, Follow: 8 * time.Second,
		Ready: time.Minute, Probe: time.Minute, Briefing: 5 * time.Minute, Wishes: 45 * time.Second,
		Cleanup: 20 * time.Second,
	}
}

type Service struct {
	Dir    string
	Host   Host
	NewID  func() string
	Timing Timing

	mu     sync.Mutex
	busy   bool
	guest  *Guest
	proven map[string]string
	chosen map[string]choice
}

type choice struct{ model, effort string }

var choices = []choice{{DefaultModel, DefaultEffort}, {FallbackModel, ""}}

type Source struct {
	Host      string
	ConfigDir string
	Folder    string
	Session   string
	Model     string
}

type Params struct {
	Host      string
	ConfigDir string
	Model     string
	Effort    string
	Name      string
	Briefing  string
}

type record struct {
	Host      string `json:"host"`
	Dir       string `json:"dir"`
	Workspace string `json:"workspace,omitempty"`
	ConfigDir string `json:"config_dir,omitempty"`
	Session   string `json:"session,omitempty"`
}

func IsGuest(id string) bool { return strings.HasPrefix(id, IDPrefix) }

func (s *Service) Current() *Guest {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.guest
}

func (s *Service) Get(id string) *Guest {
	if g := s.Current(); g != nil && g.id == id {
		return g
	}
	return nil
}

func (s *Service) take() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy {
		return false
	}
	s.busy = true
	return true
}

func (s *Service) free() {
	s.mu.Lock()
	s.busy, s.guest = false, nil
	s.mu.Unlock()
}

func (s *Service) begin(ctx context.Context, host string) error {
	if up, _ := s.Host.Known(host); !up {
		return fail(CodeOffline, nil)
	}
	if !s.take() {
		return fail(CodeBusy, nil)
	}
	if !s.recover(ctx) {
		s.free()
		return fail(CodeBusy, errors.New("the previous guest is not cleaned up yet"))
	}
	return nil
}

func (s *Service) Briefing(ctx context.Context, from Source) (string, error) {
	if from.Session == "" || from.Folder == "" {
		return "", fail(CodeStart, errors.New("the bot's session or folder is not known"))
	}
	if err := s.begin(ctx, from.Host); err != nil {
		return "", err
	}
	defer s.free()
	ctx, cancel := context.WithTimeout(ctx, s.Timing.Briefing)
	defer cancel()
	got, err := s.oneOff(ctx, from.Host, launch{configDir: from.ConfigDir, cwd: from.Folder, model: from.Model, resume: from.Session}, briefingPrompt)
	if err != nil {
		return "", err
	}
	if got.text == "" {
		return "", fail(CodeBriefingEmpty, nil)
	}
	if r := []rune(got.text); len(r) > MaxBriefingRunes {
		return string(r[:MaxBriefingRunes]), nil
	}
	return got.text, nil
}

func (s *Service) Start(ctx context.Context, p Params) (*Guest, error) {
	with, err := newOpening(p.Name, p.Briefing)
	if err != nil {
		return nil, err
	}
	if err := s.begin(ctx, p.Host); err != nil {
		return nil, err
	}
	g, err := s.start(ctx, p, with)
	if err != nil {
		s.free()
		return nil, err
	}
	s.mu.Lock()
	g.meeting = ctx
	s.guest = g
	s.mu.Unlock()
	return g, nil
}

var errVersion = errors.New("the Claude Code version changed")

func (s *Service) start(ctx context.Context, p Params, with opening) (*Guest, error) {
	if p.Model == "" {
		c, err := s.choose(ctx, p)
		if err != nil {
			return nil, err
		}
		p.Model, p.Effort = c.model, c.effort
	}
	for try := 0; ; try++ {
		version, err := s.prove(ctx, p)
		if err != nil {
			return nil, err
		}
		g, err := s.launch(ctx, p, with, version)
		if !errors.Is(err, errVersion) || try > 0 {
			return g, err
		}
		s.forgetProof(p)
	}
}

func proofKey(host, configDir string) string { return host + "\x00" + configDir }

func (s *Service) forgetProof(p Params) {
	s.mu.Lock()
	delete(s.proven, proofKey(p.Host, p.ConfigDir))
	s.mu.Unlock()
}

func (s *Service) choose(ctx context.Context, p Params) (choice, error) {
	key := proofKey(p.Host, p.ConfigDir)
	s.mu.Lock()
	c, known := s.chosen[key]
	s.mu.Unlock()
	if known {
		return c, nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timing.Probe)
	defer cancel()
	var err error
	for _, c := range choices {
		if _, err = s.oneOff(ctx, p.Host, launch{configDir: p.ConfigDir, model: c.model, effort: c.effort}, probePrompt); err == nil {
			s.mu.Lock()
			if s.chosen == nil {
				s.chosen = map[string]choice{}
			}
			s.chosen[key] = c
			s.mu.Unlock()
			return c, nil
		}
		if !errors.Is(err, errNoModel) {
			break
		}
		slog.Warn("meeting guest: the login does not offer the model", "host", p.Host, "model", c.model)
	}
	return choice{}, err
}

func (s *Service) prove(ctx context.Context, p Params) (string, error) {
	s.mu.Lock()
	version := s.proven[proofKey(p.Host, p.ConfigDir)]
	s.mu.Unlock()
	if version != "" {
		return version, nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timing.Probe)
	defer cancel()
	if _, err := s.oneOff(ctx, p.Host, launch{configDir: p.ConfigDir, model: p.Model, effort: p.Effort}, probePrompt); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proven[proofKey(p.Host, p.ConfigDir)], nil
}

func (s *Service) oneOff(ctx context.Context, host string, l launch, prompt string) (oneOffAnswer, error) {
	rec, pane, err := s.open(ctx, host, &l, launch.oneOffScript, prompt, "")
	if rec != nil {
		defer s.finish(rec)
	}
	if err != nil {
		return oneOffAnswer{}, err
	}
	d := hosts.SHQuote(rec.Dir)
	for {
		code, out, err := s.Host.Exec(ctx, host, waiting(s.Timing, "[ -f "+d+"/code ]", "cat "+d+"/code"), nil)
		if err == nil && code == 0 {
			exit := strings.TrimSpace(out)
			_, version, _ := s.Host.Exec(ctx, host, "cat "+d+"/version", nil)
			_, body, err := s.Host.Exec(ctx, host, "head -c "+strconv.Itoa(outputMax)+" "+d+"/out; echo; head -c 2000 "+d+"/err", nil)
			if err != nil {
				return oneOffAnswer{}, s.lost(host, err)
			}
			if exit != "0" && strings.Contains(body, "unknown option") {
				return oneOffAnswer{}, fail(CodeCLI, errors.New("this Claude Code does not know a needed flag"))
			}
			got, err := readOneOff(body)
			if err != nil {
				return got, err
			}
			if version = strings.TrimSpace(version); !strings.HasPrefix(version, got.version) {
				return got, fail(CodeCLI, errors.New("the Claude Code version is not clear"))
			}
			s.mu.Lock()
			if s.proven == nil {
				s.proven = map[string]string{}
			}
			s.proven[proofKey(host, l.configDir)] = version
			s.mu.Unlock()
			return got, nil
		}
		if ctx.Err() != nil {
			return oneOffAnswer{}, fail(CodeStart, ctx.Err())
		}
		if err != nil {
			return oneOffAnswer{}, s.lost(host, err)
		}
		if pid, err := s.Host.Claude(ctx, host, pane); err == nil && pid == 0 {
			if code, _, err := s.Host.Exec(ctx, host, "[ -f "+d+"/code ]", nil); err == nil && code != 0 {
				return oneOffAnswer{}, fail(CodeStart, errors.New("the one-off session ended without a result"))
			}
		}
	}
}

func (s *Service) lost(host string, err error) *Error {
	if up, _ := s.Host.Known(host); !up {
		return fail(CodeOffline, nil)
	}
	return fail(CodeStart, err)
}

func waiting(t Timing, test, then string) string {
	return fmt.Sprintf("i=0\nwhile [ $i -lt %d ]; do\nif %s; then %s; exit 0; fi\nsleep %.2f\ni=$((i+1))\ndone\nexit 1\n",
		max(1, int(t.Follow/t.Poll)), test, then, t.Poll.Seconds())
}

const scriptHead = `set -eu
umask 077
d="$HOME/.config/agents-manager/` + folderName + `"
`

const beginScript = scriptHead + `mkdir -p "$d"
chmod 700 "$d"
for o in "$d"/g.*; do if [ -d "$o" ]; then rm -rf "$o"; fi; done
rm -rf "$d/empty"
mkdir "$d/empty"
mktemp -d "$d/g.XXXXXXXX"
`

func (s *Service) exec(ctx context.Context, host, script string, stdin []byte) (string, error) {
	code, out, err := s.Host.Exec(ctx, host, script, stdin)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit code %d", code)
	}
	if err != nil {
		return "", s.lost(host, err)
	}
	return strings.TrimSpace(out), nil
}

func (s *Service) open(ctx context.Context, host string, l *launch, script func(launch) string, input, session string) (rec *record, pane string, err error) {
	dir, err := s.exec(ctx, host, beginScript, nil)
	if err != nil {
		return nil, "", err
	}
	rec = &record{Host: host, Dir: dir, ConfigDir: l.configDir, Session: session}
	if !rec.ours() {
		return nil, "", fail(CodeStart, errors.New("the guest's folder on the host is not where it belongs"))
	}
	if err := s.write(rec); err != nil {
		return rec, "", fail(CodeStart, err)
	}
	l.dir, l.session = dir, session
	if l.cwd == "" {
		l.cwd = rec.folder()
	}
	for name, data := range map[string]string{"input": input, "run.sh": script(*l)} {
		if _, err := s.exec(ctx, host, "umask 077\ncat > "+hosts.SHQuote(dir+"/"+name), []byte(data)); err != nil {
			return rec, "", err
		}
	}
	rec.Workspace, pane, err = s.Host.OpenPane(ctx, host, Label)
	if err != nil {
		return rec, "", s.lost(host, err)
	}
	if err := s.write(rec); err != nil {
		return rec, "", fail(CodeStart, err)
	}
	line := "exec /bin/sh " + hosts.SHQuote(dir+"/run.sh")
	for try := 0; ; try++ {
		sleep(ctx, s.Timing.Settle)
		if err := s.Host.Type(ctx, host, pane, line); err != nil && try == 0 {
			return rec, "", s.lost(host, err)
		}
		t := s.Timing
		t.Follow = t.Began
		code, _, err := s.Host.Exec(ctx, host, waiting(t, "[ -f "+hosts.SHQuote(dir+"/began")+" ]", ":"), nil)
		if err == nil && code == 0 {
			return rec, pane, nil
		}
		if err != nil {
			return rec, "", s.lost(host, err)
		}
		if try > 0 {
			return rec, "", fail(CodeStart, errors.New("the pane's shell did not run the guest's script"))
		}
	}
}

func (s *Service) launch(ctx context.Context, p Params, with opening, version string) (*Guest, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Timing.Ready)
	defer cancel()
	session, err := newSession()
	if err != nil {
		return nil, fail(CodeStart, err)
	}
	l := launch{configDir: p.ConfigDir, model: p.Model, effort: p.Effort, version: version, prompt: with.prompt}
	rec, pane, err := s.open(ctx, p.Host, &l, launch.guestScript, with.file, session)
	if err != nil {
		if rec != nil {
			s.finish(rec)
		}
		return nil, err
	}
	g := &Guest{s: s, rec: rec, id: IDPrefix + s.NewID(), pane: pane, lock: make(chan struct{}, 1)}
	if err = g.ready(ctx); err == nil {
		err = g.briefed(ctx, with.first)
	}
	if err != nil {
		s.finish(rec)
		return nil, err
	}
	return g, nil
}

var (
	folderPart  = regexp.MustCompile(`^g\.[A-Za-z0-9]{8}$`)
	sessionPart = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

func (r record) ours() bool {
	return path.IsAbs(r.Dir) && path.Clean(r.Dir) == r.Dir && folderPart.MatchString(path.Base(r.Dir)) && path.Base(path.Dir(r.Dir)) == folderName
}

func (r record) folder() string { return path.Join(path.Dir(r.Dir), "empty") }

func (r record) note() string { return hosts.SHQuote(r.folder() + "/" + briefingFile) }

func (r record) unbrief() string { return "rm -f " + r.note() + "\n" }

func (r record) config() string {
	if r.ConfigDir != "" {
		return "c=" + hosts.SHQuote(r.ConfigDir) + "\n"
	}
	return "c=\"$HOME/.claude\"\n"
}

func (s *Service) path() string { return filepath.Join(s.Dir, recordFile) }

func (s *Service) write(rec *record) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	tmp := s.path() + ".new"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path())
}

func (s *Service) forget() bool {
	if err := os.Remove(s.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("meeting guest: the record could not be removed", "error", err)
		return false
	}
	return true
}

func (s *Service) finish(rec *record) bool {
	ctx, cancel := context.WithTimeout(context.Background(), s.Timing.Cleanup)
	defer cancel()
	if err := s.clear(ctx, rec); err != nil {
		slog.Warn("meeting guest: something is still there on the host; removed later", "host", rec.Host, "error", err)
		return false
	}
	return s.forget()
}

func (s *Service) clear(ctx context.Context, rec *record) error {
	if rec.Workspace != "" {
		if err := s.Host.ClosePane(ctx, rec.Host, rec.Workspace, Label); err != nil {
			return err
		}
	}
	if err := s.Host.SweepPanes(ctx, rec.Host, Label); err != nil {
		return err
	}
	if _, err := s.exec(ctx, rec.Host, rec.clearScript(), nil); err != nil {
		return err
	}
	return nil
}

func (r record) clearScript() string {
	script := "set -u\nleft=0\ngone() { if [ -e \"$1\" ] || [ -L \"$1\" ]; then left=1; fi; }\n"
	if r.ours() {
		script += "rm -rf " + hosts.SHQuote(r.Dir) + "\n" + r.unbrief() +
			"gone " + hosts.SHQuote(r.Dir) + "\ngone " + r.note() + "\n"
	}
	if sessionPart.MatchString(r.Session) {
		script += r.config() + "s=" + r.Session + "\n" +
			"i=0\nwhile ps -axo command= | grep -v grep | grep -q -- \"--session-id $s\"; do [ $i -lt 25 ] || exit 1; sleep 0.2; i=$((i+1)); done\n" +
			"for f in \"$c\"/projects/*/\"$s\".jsonl; do if [ -f \"$f\" ]; then rm -f \"$f\"; gone \"$f\"; fi; done\n"
	}
	return script + "exit $left\n"
}

func (s *Service) Recover(ctx context.Context) bool {
	if s == nil {
		return true
	}
	if _, err := os.Stat(s.path()); errors.Is(err, os.ErrNotExist) {
		return true
	}
	if !s.take() {
		return false
	}
	defer s.free()
	return s.recover(ctx)
}

func (s *Service) recover(ctx context.Context) bool {
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	var rec record
	if err == nil {
		err = json.Unmarshal(raw, &rec)
	}
	if err != nil || rec.Host == "" {
		slog.Warn("meeting guest: the record is unreadable", "error", err)
		return s.forget()
	}
	up, configured := s.Host.Known(rec.Host)
	if !configured {
		return s.forget()
	}
	if !up || ctx.Err() != nil {
		return false
	}
	slog.Info("meeting guest: closing a guest left by an earlier run", "host", rec.Host)
	return s.finish(&rec)
}

func newSession() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
