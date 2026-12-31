package joiner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func jsonInto(raw []byte, out any) error { return json.Unmarshal(raw, out) }

func TestLinksPasswordsAndNamesAreCheckedBeforeAnythingStarts(t *testing.T) {
	j, err := New(Config{Dir: filepath.Join(t.TempDir(), "m"), Chrome: "/nonexistent"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ link, password, code string }{
		{"http://meet.example/x", "1", CodeBadLink},
		{"https://user:pw@meet.example/x", "1", CodeBadLink},
		{"file:///etc/passwd", "1", CodeBadLink},
		{"javascript:alert(1)", "1", CodeBadLink},
		{"https://", "1", CodeBadLink},
		{"https://meet.example/%zz", "1", CodeBadLink},
		{"https://meet.example/x\n", "1", CodeBadLink},
		{"", "1", CodeBadLink},
		{"https://meet.example/x", "", CodeBadPassword},
		{"https://meet.example/x", "1\r", CodeBadPassword},
		{"https://meet.example/x", "1", CodeNoBrowser},
	} {
		_, err := j.open(context.Background(), c.link, c.password)
		var e *Error
		if !errors.As(err, &e) || e.Code != c.code || e.Message == "" {
			t.Errorf("%q: %v, want %s", c.link, err, c.code)
		}
		if c.link != "" && strings.Contains(err.Error(), c.link) {
			t.Errorf("the error repeats the link: %v", err)
		}
	}
}

func TestTheProfileCannotNameARecordingControl(t *testing.T) {
	for _, change := range [][2]string{{`"離開"`, `"暫停錄音"`}, {`"加入"`, `"Stop Recording"`}, {`"加入"`, `""`}} {
		raw := strings.Replace(string(profileJSON), change[0], change[1], 1)
		if raw == string(profileJSON) {
			t.Fatal("nothing changed")
		}
		if _, err := loadProfile([]byte(raw)); err == nil {
			t.Errorf("%s was accepted", change[1])
		}
	}
}

func TestThereIsOneWayToClickAndNoRawInput(t *testing.T) {
	if n := strings.Count(pageJS, ".click("); n != 2 {
		t.Errorf("%d clicks in the page script, want the fixed-list one plus the slide-trial share press", n)
	}
	if !strings.Contains(pageJS, "if (cmd === 'share')") {
		t.Error("the second click is not the slides share press")
	}
	if !strings.Contains(pageJS, "['consent', 'join', 'leave'].includes(what)") {
		t.Error("the fixed list of clicks changed")
	}
	if strings.Count(pageJS, "dispatchEvent(new N.Event('ended'))") != 1 || strings.Count(pageJS, "dispatchEvent") != 1 || strings.Contains(pageJS, ".submit(") {
		t.Error("the page script has another way to act")
	}
	files, _ := filepath.Glob("*.go")
	raw := regexp.MustCompile(`Input\.(dispatch|synthesize|ime)`)
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(f, "_test.go") && raw.Match(src) {
			t.Errorf("%s sends raw mouse or key events", f)
		}
	}
}

func TestTheNewestChromeIsTaken(t *testing.T) {
	home := t.TempDir()
	if _, ok := findChrome(home); ok {
		t.Fatal("found one in an empty home")
	}
	for _, v := range []string{"chrome-99.0.1.2", "chrome-155.0.9.1", "chrome-155.0.10.0", "firefox-200.0.0.0", "chrome-300.0.0.0"} {
		dir := filepath.Join(home, ".agent-browser", "browsers", v)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if v == "chrome-300.0.0.0" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, "chrome"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok := findChrome(home); !ok || !strings.Contains(got, "chrome-155.0.10.0") {
		t.Fatal(got, ok)
	}
}

func TestOnlyTheRecordedProcessIsKilled(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(t.TempDir(), profilePrefix+"1")
	start := func(arg string) (*exec.Cmd, string) {
		cmd := exec.Command("sh", "-c", "sleep 60; :", "sh", arg)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
		var at string
		waitFor(t, 5*time.Second, "process", func() bool {
			s, c, err := processOf(cmd.Process.Pid)
			if err != nil {
				t.Skipf("processes cannot be read here: %v", err)
			}
			at = s
			return strings.Contains(c, arg)
		})
		return cmd, at
	}
	alive := func(c *exec.Cmd) bool { s, _, _ := processOf(c.Process.Pid); return s != "" }
	clear := func(r browserRecord) {
		t.Helper()
		if err := os.MkdirAll(profile, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(profile, ownerName), []byte(dir), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.save(dir); err != nil {
			t.Fatal(err)
		}
		if err := clearBrowser(dir); err != nil {
			t.Fatal(err)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Fatalf("left: %v", left)
		}
		if _, err := os.Stat(profile); err == nil {
			t.Fatal("the profile is still there")
		}
	}
	for _, marker := range []string{"", t.TempDir()} {
		if err := os.MkdirAll(profile, 0o700); err != nil {
			t.Fatal(err)
		}
		if marker != "" {
			if err := os.WriteFile(filepath.Join(profile, ownerName), []byte(marker), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		other, at := start("--user-data-dir=" + profile)
		if err := (browserRecord{PID: other.Process.Pid, Start: at, Profile: profile}).save(dir); err != nil {
			t.Fatal(err)
		}
		if err := clearBrowser(dir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(profile); err != nil || !alive(other) {
			t.Errorf("cleaned a profile or process without matching ownership, marker %q", marker)
		}
	}
	stranger, at := start("--user-data-dir=" + profile + "2")
	clear(browserRecord{PID: stranger.Process.Pid, Start: at, Profile: profile})
	mine, at := start("--user-data-dir=" + profile)
	clear(browserRecord{PID: mine.Process.Pid, Start: at + "1", Profile: profile})
	if !alive(stranger) || !alive(mine) {
		t.Fatal("a process that is not the recorded one was killed")
	}
	clear(browserRecord{PID: mine.Process.Pid, Start: at, Profile: profile})
	waitFor(t, 5*time.Second, "the recorded process gone", func() bool { return !alive(mine) })
	if !alive(stranger) {
		t.Fatal("the stranger was killed")
	}

	early, _ := start("--user-data-dir=" + profile)
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("some-host-"+itoa(early.Process.Pid), filepath.Join(profile, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	clear(browserRecord{Profile: profile})
	waitFor(t, 5*time.Second, "a browser recorded without its pid gone", func() bool { return !alive(early) })

	keep := t.TempDir()
	if err := (browserRecord{Profile: keep}).save(dir); err != nil {
		t.Fatal(err)
	}
	if err := clearBrowser(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string { raw, _ := json.Marshal(n); return string(raw) }

func TestEveryCodeHasATextInBothLanguages(t *testing.T) {
	src, err := os.ReadFile("joiner.go")
	if err != nil {
		t.Fatal(err)
	}
	codes := regexp.MustCompile(`(?m)^\tCode\w+\s+= "(\w+)"$`).FindAllStringSubmatch(string(src), -1)
	if len(codes) != len(messages) {
		t.Errorf("%d codes, %d texts", len(codes), len(messages))
	}
	for _, c := range codes {
		if !strings.Contains(messages[c[1]], " / ") {
			t.Errorf("%s: %q", c[1], messages[c[1]])
		}
	}
}

func TestAnUnreadableRecordBlocksNothingAndKillsNothingUnknown(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir := t.TempDir()
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { _ = other.Wait(); close(gone) }()
	defer func() { _ = other.Process.Kill(); <-gone }()
	if _, _, err := processOf(other.Process.Pid); err != nil {
		t.Skipf("processes cannot be read here: %v", err)
	}
	profile := func(owner string) string {
		p, err := os.MkdirTemp("", profilePrefix)
		if err != nil {
			t.Fatal(err)
		}
		if owner != "" {
			err = os.WriteFile(filepath.Join(p, ownerName), []byte(owner), 0o600)
		}
		if err := errors.Join(err, os.Symlink("host-"+strconv.Itoa(other.Process.Pid), filepath.Join(p, "SingletonLock"))); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ours, foreign, unmarked := profile(dir), profile(dir+"x"), profile("")
	for _, raw := range []string{"", "{", `{"pid":` + strconv.Itoa(other.Process.Pid) + `,"profile":"/etc"}`} {
		if err := os.WriteFile(filepath.Join(dir, recordName), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := clearBrowser(dir); err != nil {
			t.Fatal(raw, err)
		}
		kept, err := os.ReadFile(filepath.Join(dir, recordName+".unreadable"))
		if err != nil || string(kept) != raw {
			t.Errorf("set aside: %q %v", kept, err)
		}
		if _, err := os.Stat(filepath.Join(dir, recordName)); !os.IsNotExist(err) {
			t.Error("the record still blocks", err)
		}
	}
	if _, err := os.Stat(ours); !os.IsNotExist(err) {
		t.Error("our profile stays", err)
	}
	for _, p := range []string{foreign, unmarked} {
		if _, err := os.Stat(p); err != nil {
			t.Error("somebody else's profile", err)
		}
	}
	select {
	case <-gone:
		t.Error("an unknown process was killed")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestJoinerSlidesRefusesAnotherMeeting(t *testing.T) {
	j := &Joiner{cfg: Config{Slides: true}}
	j.id = "B"
	j.now = &session{}
	_, err := j.Slides(context.Background(), "A", "state", "")
	var coded interface{ Problem() (string, string) }
	if !errors.As(err, &coded) {
		t.Fatalf("Slides for meeting A against joiner meeting B: err = %v, want coded meeting_changed", err)
	}
	if code, _ := coded.Problem(); code != CodeMeetingChanged {
		t.Fatalf("Slides for meeting A against joiner meeting B: code = %q, want %q", code, CodeMeetingChanged)
	}
	_, err = j.ShowSlide(context.Background(), "A", 1, []byte{0xFF, 0xD8, 0xFF})
	if !errors.As(err, &coded) {
		t.Fatalf("ShowSlide for meeting A against joiner meeting B: err = %v, want coded meeting_changed", err)
	}
	if code, _ := coded.Problem(); code != CodeMeetingChanged {
		t.Fatalf("ShowSlide for meeting A against joiner meeting B: code = %q, want %q", code, CodeMeetingChanged)
	}
	empty := &Joiner{cfg: Config{Slides: true}}
	empty.id = "B"
	if _, err := empty.Slides(context.Background(), "A", "state", ""); !errors.Is(err, ErrEnded) {
		t.Fatalf("Slides with no session: err = %v, want ErrEnded", err)
	}
}
