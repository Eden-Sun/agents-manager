package joiner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
)

const (
	recordName    = "browser.json"
	profilePrefix = "agm-meet-"
	browserStart  = 20 * time.Second
	browserTerm   = 3 * time.Second
	browserKill   = 3 * time.Second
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
	if err != nil {
		return err
	}
	var r browserRecord
	if json.Unmarshal(raw, &r) != nil || !filepath.IsAbs(r.Profile) || !strings.HasPrefix(filepath.Base(r.Profile), profilePrefix) {
		return errors.New("the meeting browser record is not readable")
	}
	if err := r.stop(); err != nil {
		return err
	}
	for try := 0; ; try++ {
		if err = os.RemoveAll(r.Profile); err == nil {
			return os.Remove(path)
		}
		if try == 20 {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func chromeArgs(profile, language string) []string {
	return []string{
		"--headless=new",
		"--remote-debugging-port=0",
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
	url    string
	exited chan struct{}
}

func startBrowser(ctx context.Context, dir, chrome, language string, extra []string) (*browser, error) {
	profile, err := os.MkdirTemp("", profilePrefix)
	if err != nil {
		return nil, err
	}
	rec := browserRecord{Profile: profile}
	if err := rec.save(dir); err != nil {
		_ = os.Remove(profile)
		return nil, err
	}
	cmd := exec.Command(chrome, append(append(chromeArgs(profile, language), extra...), "about:blank")...)
	cmd.Dir = profile
	cmd.Env = []string{"HOME=" + profile, "TMPDIR=" + profile, "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "DBUS_SESSION_BUS_ADDRESS=disabled:"}
	ownGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, errors.New("the browser could not be started")
	}
	b := &browser{exited: make(chan struct{})}
	go func() {
		defer gosafe.Recover("meeting browser wait")
		defer close(b.exited)
		_ = cmd.Wait()
	}()
	rec.PID = cmd.Process.Pid
	if rec.Start, _, err = processOf(rec.PID); err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}
	b.record = rec
	if err := rec.save(dir); err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, browserStart)
	defer cancel()
	for {
		raw, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
		if port, path, ok := strings.Cut(strings.TrimSpace(string(raw)), "\n"); err == nil && ok {
			b.url = fmt.Sprintf("ws://127.0.0.1:%s%s", port, path)
			return b, nil
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("the browser did not start in time")
		case <-b.exited:
			return nil, errors.New("the browser ended while starting")
		case <-time.After(50 * time.Millisecond):
		}
	}
}
