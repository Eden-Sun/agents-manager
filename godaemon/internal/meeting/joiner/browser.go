package joiner

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

const (
	recordName    = "browser.json"
	profilePrefix = "agm-meet-"
	ownerName     = "agm-owner"
	browserStart  = 20 * time.Second
	browserTerm   = 2 * time.Second
	browserKill   = 2 * time.Second
)

var chromeVersion = regexp.MustCompile(`^chrome-(\d+)\.(\d+)\.(\d+)\.(\d+)$`)

func findChrome(home string) (string, bool) {
	root := filepath.Join(home, ".agent-browser", "browsers")
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", false
	}
	type found struct {
		version [4]int
		path    string
	}
	var all []found
	for _, e := range entries {
		m := chromeVersion.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		f := found{}
		for i := range f.version {
			f.version[i], _ = strconv.Atoi(m[i+1])
		}
		for _, p := range []string{"chrome", filepath.Join("Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing")} {
			p = filepath.Join(root, e.Name(), p)
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
				f.path = p
				all = append(all, f)
				break
			}
		}
	}
	if len(all) == 0 {
		return "", false
	}
	return slices.MaxFunc(all, func(a, b found) int { return slices.Compare(a.version[:], b.version[:]) }).path, true
}

type browserRecord struct {
	PID     int    `json:"pid"`
	Start   string `json:"start"`
	Profile string `json:"profile"`
}

func (r browserRecord) save(dir string) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, recordName+".new")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, recordName))
}

func (r browserRecord) ours() (bool, error) {
	if r.PID <= 1 {
		return false, nil
	}
	start, command, err := processOf(r.PID)
	if err != nil {
		return false, err
	}
	return start != "" && (r.Start == "" || start == r.Start) && strings.Contains(command+" ", "--user-data-dir="+r.Profile+" "), nil
}

func (r browserRecord) stop() error {
	if r.PID == 0 {
		link, err := os.Readlink(filepath.Join(r.Profile, "SingletonLock"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		r.PID, _ = strconv.Atoi(link[strings.LastIndexByte(link, '-')+1:])
	}
	for _, step := range []struct {
		sig  syscall.Signal
		wait time.Duration
	}{{syscall.SIGTERM, browserTerm}, {syscall.SIGKILL, browserKill}} {
		for end := time.Now().Add(step.wait); ; time.Sleep(50 * time.Millisecond) {
			ours, err := r.ours()
			if err != nil {
				return err
			}
			if !ours {
				return nil
			}
			if step.sig != 0 {
				p, err := os.FindProcess(r.PID)
				if err != nil {
					return err
				}
				_ = p.Signal(step.sig)
				step.sig = 0
			}
			if time.Now().After(end) {
				break
			}
		}
	}
	return errors.New("the meeting browser does not stop")
}

func clearBrowser(dir string) error {
	path := filepath.Join(dir, recordName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var r browserRecord
	if err != nil || json.Unmarshal(raw, &r) != nil || !filepath.IsAbs(r.Profile) || !strings.HasPrefix(filepath.Base(r.Profile), profilePrefix) {
		return clearUnrecorded(dir, path)
	}
	owner, err := ownerOf(dir)
	if err != nil {
		return err
	}
	if !ownedProfile(r.Profile, owner) {
		slog.Warn("meeting: leaving the browser and profile alone because ownership could not be verified", "pid", r.PID)
		return os.Remove(path)
	}
	if err := r.clear(); err != nil {
		return err
	}
	return os.Remove(path)
}

func ownerOf(dir string) (string, error) { return filepath.Abs(dir) }

func ownedProfile(profile, owner string) bool {
	at, err := os.ReadFile(filepath.Join(profile, ownerName))
	return err == nil && string(at) == owner
}

func clearUnrecorded(dir, path string) error {
	owner, err := ownerOf(dir)
	if err != nil {
		return err
	}
	profiles, err := filepath.Glob(filepath.Join(os.TempDir(), profilePrefix+"*"))
	if err != nil {
		return err
	}
	found := 0
	for _, p := range profiles {
		if !ownedProfile(p, owner) {
			continue
		}
		found++
		if err := (browserRecord{Profile: p}).clear(); err != nil {
			return err
		}
	}
	slog.Warn("meeting: the browser record is unreadable and set aside", "browsers_closed", found)
	return localfs.SetAside(path)
}

func (r browserRecord) clear() error {
	if err := r.stop(); err != nil {
		return err
	}
	for try := 0; ; try++ {
		err := os.RemoveAll(r.Profile)
		if err == nil {
			return nil
		}
		if try == 10 {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func chromeArgs(profile, language string) []string {
	return []string{
		"--headless=new",
		"--no-startup-window",
		"--remote-debugging-pipe",
		"--user-data-dir=" + profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--window-size=1280,800",
		"--lang=" + language,
		"--accept-lang=" + language,
		"--autoplay-policy=no-user-gesture-required",
		"--mute-audio",
		"--disable-audio-output",
		"--disable-audio-input",
		"--deny-permission-prompts",
		"--disable-extensions",
		"--disable-sync",
		"--disable-breakpad",
		"--disable-crash-reporter",
		"--disable-component-update",
		"--disable-background-networking",
		"--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
		"--password-store=basic",
		"--use-mock-keychain",
	}
}

type browser struct {
	record browserRecord
	page   *cdp
	exited chan struct{}
}

type browserPipe struct {
	in, out *os.File
	child   []*os.File
}

func closeAll(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

func newBrowserPipe() (*browserPipe, error) {
	var all []*os.File
	fail := func(err error) (*browserPipe, error) {
		closeAll(all)
		return nil, err
	}
	childIn, in, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	all = append(all, childIn, in)
	out, childOut, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	all = append(all, out, childOut)
	inAgain, err := secondHandle(in)
	if err != nil {
		return fail(err)
	}
	all = append(all, inAgain)
	outAgain, err := secondHandle(out)
	if err != nil {
		return fail(err)
	}
	return &browserPipe{in: in, out: out, child: []*os.File{childIn, childOut, inAgain, outAgain}}, nil
}

func startBrowser(ctx context.Context, dir, chrome, language string, extra []string, onEvent func(session, method string, params json.RawMessage)) (*browser, error) {
	profile, err := os.MkdirTemp("", profilePrefix)
	if err != nil {
		return nil, err
	}
	rec := browserRecord{Profile: profile}
	owner, err := ownerOf(dir)
	if err == nil {
		err = os.WriteFile(filepath.Join(profile, ownerName), []byte(owner), 0o600)
	}
	if err == nil {
		err = rec.save(dir)
	}
	if err != nil {
		_ = os.RemoveAll(profile)
		return nil, err
	}
	pipe, err := newBrowserPipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(chrome, append(chromeArgs(profile, language), extra...)...)
	cmd.Dir = profile
	cmd.Env = []string{"HOME=" + profile, "TMPDIR=" + profile, "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "DBUS_SESSION_BUS_ADDRESS=disabled:"}
	cmd.ExtraFiles = pipe.child
	ownGroup(cmd)
	err = cmd.Start()
	closeAll(pipe.child)
	if err != nil {
		closeAll([]*os.File{pipe.in, pipe.out})
		return nil, errors.New("the browser could not be started")
	}
	b := &browser{exited: make(chan struct{})}
	go func() {
		defer gosafe.Recover("meeting browser wait")
		defer close(b.exited)
		_ = cmd.Wait()
	}()
	rec.PID = cmd.Process.Pid
	rec.Start, _, err = processOf(rec.PID)
	if err == nil {
		err = rec.save(dir)
	}
	if err == nil {
		err = errors.Join(keepPollable(pipe.in), keepPollable(pipe.out))
	}
	if err != nil {
		_ = cmd.Process.Kill()
		closeAll([]*os.File{pipe.in, pipe.out})
		return nil, err
	}
	b.record = rec
	b.page = newCDP(pipe.in, pipe.out, onEvent)
	ctx, cancel := context.WithTimeout(ctx, browserStart)
	defer cancel()
	if err := b.page.call(ctx, "", "Browser.getVersion", nil, nil); err != nil {
		b.page.close()
		return nil, err
	}
	return b, nil
}
