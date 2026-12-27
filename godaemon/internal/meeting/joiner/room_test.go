package joiner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testName     = "小雞"
	testPassword = "749183"
	testToken    = "tok-5f1c9e77aa"
)

var loopbackArgs = []string{"--ignore-certificate-errors", "--disable-features=WebRtcHideLocalIpsWithMdns", "--allow-loopback-in-peer-connection"}

type room struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	queue     map[string]chan string
	entered   []map[string]any
	left      time.Time
	recording int
	solo      bool
	people    int
	other     *otherPage
}

func newRoom(t *testing.T) *room {
	t.Helper()
	r := &room{t: t, people: 2, queue: map[string]chan string{"meet": make(chan string, 100), "other": make(chan string, 100)}}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(r.serve))
	t.Cleanup(func() {
		r.srv.CloseClientConnections()
		r.srv.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.recording != 0 {
			t.Errorf("recording controls were clicked %d times", r.recording)
		}
	})
	return r
}

func (r *room) link(mode string) string {
	return r.srv.URL + "/" + testToken + "/meet?mode=" + mode
}

func (r *room) send(to string, v any) {
	raw, _ := json.Marshal(v)
	r.queue[to] <- string(raw)
}

func (r *room) serve(w http.ResponseWriter, q *http.Request) {
	what := q.URL.Path[strings.LastIndexByte(q.URL.Path, '/')+1:]
	body, _ := io.ReadAll(q.Body)
	switch what {
	case "meet", "other":
		http.ServeFile(w, q, filepath.Join("testdata", what+".html"))
	case "events":
		w.Header().Set("Content-Type", "text/event-stream")
		_ = http.NewResponseController(w).Flush()
		for {
			select {
			case m := <-r.queue[q.URL.Query().Get("to")]:
				fmt.Fprintf(w, "data: %s\n\n", m)
				_ = http.NewResponseController(w).Flush()
			case <-q.Context().Done():
				return
			}
		}
	case "send":
		r.queue[q.URL.Query().Get("to")] <- string(body)
	case "enter":
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		r.mu.Lock()
		r.entered = append(r.entered, in)
		r.mu.Unlock()
		if in["password"] != testPassword {
			w.WriteHeader(http.StatusForbidden)
		}
	case "ready":
		r.mu.Lock()
		people, solo := r.people, r.solo
		r.mu.Unlock()
		r.send("meet", map[string]any{"people": people})
		if !solo {
			r.mu.Lock()
			o := r.other
			r.mu.Unlock()
			if err := o.eval("start()", nil); err != nil {
				r.t.Errorf("other participant: %v", err)
			}
		}
	case "left":
		r.mu.Lock()
		r.left = time.Now()
		r.mu.Unlock()
	case "recording":
		r.mu.Lock()
		r.recording++
		r.mu.Unlock()
	case "file":
		w.Header().Set("Content-Disposition", "attachment; filename=x.bin")
		_, _ = w.Write([]byte("DOWNLOAD-BODY"))
	default:
		http.NotFound(w, q)
	}
}

func (r *room) leftAt() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.left
}

type otherPage struct {
	page           *cdp
	target, window string
}

func (o *otherPage) eval(js string, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return o.page.eval(ctx, o.window, js, out)
}

func (o *otherPage) close() {
	_ = o.page.call(context.Background(), "", "Target.closeTarget", map[string]any{"targetId": o.target}, nil)
}

var other struct {
	once sync.Once
	page *cdp
	err  error
	dir  string
}

func TestMain(m *testing.M) {
	if link := os.Getenv("JOINER_HELPER_LINK"); link != "" {
		helperDaemon(link)
		return
	}
	code := m.Run()
	if other.dir != "" {
		if err := clearBrowser(other.dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
		_ = os.RemoveAll(other.dir)
	}
	os.Exit(code)
}

func needChrome(t *testing.T) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	chrome, ok := findChrome(home)
	if !ok {
		if os.Getenv("MEETING_BROWSER_REQUIRED") != "" {
			t.Fatal("no Chrome for Testing here")
		}
		t.Skip("no Chrome for Testing here; scripts/meeting-browser-check.sh runs this test with it")
	}
	return chrome
}

func (r *room) join2(t *testing.T) {
	t.Helper()
	chrome := needChrome(t)
	other.once.Do(func() {
		if other.dir, other.err = os.MkdirTemp("", "other-"); other.err != nil {
			return
		}
		var b *browser
		if b, other.err = startBrowser(context.Background(), other.dir, chrome, "zh-TW", loopbackArgs, func(string, string, json.RawMessage) {}); other.err == nil {
			other.page = b.page
		}
		if other.err == nil {
			other.err = other.page.call(context.Background(), "", "Browser.setPermission", map[string]any{"permission": map[string]any{"name": "microphone"}, "setting": "granted"}, nil)
		}
	})
	if other.err != nil {
		t.Fatal(other.err)
	}
	o := &otherPage{page: other.page}
	var ids struct{ TargetID, SessionID string }
	for _, c := range []struct {
		method string
		params func() any
	}{
		{"Target.createTarget", func() any { return map[string]any{"url": r.srv.URL + "/" + testToken + "/other"} }},
		{"Target.attachToTarget", func() any { return map[string]any{"targetId": ids.TargetID, "flatten": true} }},
	} {
		if err := o.page.call(context.Background(), "", c.method, c.params(), &ids); err != nil {
			t.Fatal(err)
		}
	}
	o.target, o.window = ids.TargetID, ids.SessionID
	waitFor(t, 10*time.Second, "the other page", func() bool {
		var ok bool
		return o.eval("document.readyState==='complete'&&typeof start==='function'", &ok) == nil && ok
	})
	r.mu.Lock()
	r.other = o
	r.mu.Unlock()
	t.Cleanup(o.close)
}

func waitFor(t *testing.T, limit time.Duration, what string, ok func() bool) time.Duration {
	t.Helper()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if ok() {
			return time.Since(start)
		}
		if time.Since(start) > limit {
			t.Fatalf("%s: not within %v", what, limit)
		}
	}
}

func newJoiner(t *testing.T) *Joiner {
	t.Helper()
	j, err := New(Config{Dir: filepath.Join(t.TempDir(), "meeting"), Chrome: needChrome(t), Name: func() string { return testName }})
	if err != nil {
		t.Fatal(err)
	}
	loopback(j)
	return j
}

func loopback(j *Joiner) {
	j.extra = loopbackArgs
	j.timing.form, j.timing.refused, j.timing.joined = 3*time.Second, 2*time.Second, 10*time.Second
}

func joined(t *testing.T, r *room, j *Joiner) *session {
	t.Helper()
	r.join2(t)
	s, err := j.open(context.Background(), r.link(""), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Leave)
	profile, _ := record(t, j.cfg.Dir)
	profiles.Store(s, profile)
	return s
}

var profiles sync.Map

func ended(t *testing.T, s *session, limit time.Duration, reason string) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(limit):
		t.Fatalf("the session did not end within %v (want %s)", limit, reason)
	}
	if s.Reason() != reason {
		t.Fatalf("ended with %q, want %q", s.Reason(), reason)
	}
	left, err := os.ReadDir(s.j.cfg.Dir)
	if err != nil || len(left) != 0 {
		t.Fatalf("left behind: %v %v", left, err)
	}
	profile, _ := profiles.Load(s)
	if _, err := os.Stat(profile.(string)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("profile left: %v", err)
	}
	if d := waitFor(t, 5*time.Second, "no process left", func() bool { return len(processesWith(profile.(string))) == 0 }); d > 0 {
		t.Log("last browser process gone after", d)
	}
	if err := s.WriteFrame(new([FrameBytes]byte)); err != ErrEnded {
		t.Fatalf("WriteFrame after the end: %v", err)
	}
	if err := s.ReadFrame(context.Background(), new([FrameBytes]byte)); err != ErrEnded {
		t.Fatalf("ReadFrame after the end: %v", err)
	}
}

func processesWith(text string) []string {
	var out []string
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		if raw, err := os.ReadFile(f); err == nil && strings.Contains(string(raw), text) {
			out = append(out, f)
		}
	}
	return out
}

type voice struct {
	freq  atomic.Int64
	mu    sync.Mutex
	heard [][]byte
	stop  chan struct{}
}

func talk(t *testing.T, s *session) *voice {
	v := &voice{stop: make(chan struct{})}
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for n := 0; ; {
			select {
			case <-v.stop:
				return
			case <-tick.C:
			}
			f, b := float64(v.freq.Load()), new([FrameBytes]byte)
			for i := 0; i < FrameBytes; i += 2 {
				x := int16(16000 * math.Sin(2*math.Pi*f*float64(n)/24000))
				b[i], b[i+1] = byte(x), byte(uint16(x)>>8)
				n++
			}
			if s.WriteFrame(b) != nil {
				return
			}
		}
	}()
	go func() {
		for b := new([FrameBytes]byte); s.ReadFrame(context.Background(), b) == nil; {
			v.mu.Lock()
			v.heard = append(v.heard, append([]byte(nil), b[:]...))
			v.mu.Unlock()
		}
	}()
	if t != nil {
		t.Cleanup(func() { close(v.stop) })
	}
	return v
}

func (v *voice) forget() {
	v.mu.Lock()
	v.heard = nil
	v.mu.Unlock()
}

func (v *voice) frames() [][]byte {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([][]byte(nil), v.heard...)
}

func level(frames [][]byte, freq float64) float64 {
	var a, b float64
	n := 0
	for _, f := range frames {
		for i := 0; i < len(f); i += 2 {
			x := float64(int16(uint16(f[i])|uint16(f[i+1])<<8)) / 32768
			a += x * math.Cos(2*math.Pi*freq*float64(n)/24000)
			b += x * math.Sin(2*math.Pi*freq*float64(n)/24000)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return 2 * math.Hypot(a, b) / float64(n)
}

func (r *room) heardByOther(freq, ms int) float64 {
	r.t.Helper()
	var l float64
	if err := r.other.eval(fmt.Sprintf("level(%d,%d)", freq, ms), &l); err != nil {
		r.t.Fatal(err)
	}
	return l
}

func (r *room) say(freq int) {
	r.t.Helper()
	if err := r.other.eval(fmt.Sprintf("tone(%d)", freq), nil); err != nil {
		r.t.Fatal(err)
	}
}

func uncounted(s State) State {
	s.Closings = 0
	return s
}

func gates(t *testing.T, s *session, listen, speak bool) {
	t.Helper()
	if err := s.SetGates(context.Background(), listen, speak, s.State().Closings); err != nil {
		t.Fatal(err)
	}
}

func shutWithin(t *testing.T, s *session, limit time.Duration) time.Duration {
	t.Helper()
	return waitFor(t, limit, "both gates closed", func() bool { st := s.State(); return !st.Listen && !st.Speak })
}

func helperDaemon(link string) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	j, err := New(Config{Dir: os.Getenv("JOINER_HELPER_DIR"), Chrome: os.Getenv("JOINER_HELPER_CHROME")})
	if err == nil {
		loopback(j)
		if d, err := time.ParseDuration(os.Getenv("JOINER_HELPER_ALONE")); err == nil {
			j.timing.alone = d
		}
		var s *session
		if s, err = j.open(context.Background(), link, testPassword); err == nil {
			talk(nil, s).freq.Store(660)
			err = s.SetGates(context.Background(), true, true, s.State().Closings)
		}
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Println("open")
	select {}
}
