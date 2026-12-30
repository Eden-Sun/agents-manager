package meeting

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestSlidesEventLogSafetyAndRateLimit(t *testing.T) {
	s, _ := slidesService(t, true)
	s.mu.Lock()
	r := &session{view: Meeting{ID: "m-logtest", State: InMeeting, Ready: true}, slides: newSlidePages()}
	s.current = r
	s.mu.Unlock()

	out := &lockedBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	defer slog.SetDefault(old)

	s.handleSlidesEvent(r, `{"code":"attached","connections":1}`)
	s.handleSlidesEvent(r, `{"code":"sending","frames":42,"width":1280,"height":720,"connections":1}`)
	s.handleSlidesEvent(r, `{"code":"constraints_failed","name":"SECRET_TOKEN_VALUE"}`)
	s.handleSlidesEvent(r, `{"code":"bogus_code","name":"SECRET_TOKEN_VALUE"}`)
	s.handleSlidesEvent(r, `not json SECRET_TOKEN_VALUE`)
	s.handleSlidesEvent(r, `{"code":"sending","frames":999999999999,"width":-5,"height":720}`)
	for range 70 {
		s.handleSlidesEvent(r, `{"code":"muted"}`)
	}
	s.handleSlidesEvent(r, `{"code":"stopped_by_page","connections":1,"controlExists":true,"controlDisabled":false,"controlPressed":true}`)

	log := out.String()
	for _, forbidden := range []string{"SECRET_TOKEN_VALUE", "999999999999"} {
		if strings.Contains(log, forbidden) {
			t.Fatalf("log must not contain %q:\n%s", forbidden, log)
		}
	}
	if n := strings.Count(log, "event=muted"); n != 56 {
		t.Fatalf("events past 60/min must be dropped (4 accepted before the burst), got %d muted lines", n)
	}
	if !strings.Contains(log, "name=other") {
		t.Fatalf("unknown error names must log as other:\n%s", log)
	}
	if strings.Contains(log, "action=end") {
		t.Fatalf("rate-limited terminal event must not emit the closing line yet:\n%s", log)
	}

	s.mu.Lock()
	r.view.State = Ended
	s.mu.Unlock()
	s.publish(r)
	s.publish(r)

	log = out.String()
	if n := strings.Count(log, "action=end"); n != 1 {
		t.Fatalf("closing line must appear exactly once, got %d:\n%s", n, log)
	}
	for _, want := range []string{"meeting=m-logtest", "result=meeting_ended", "frames_sent=1000000042", "dropped_events=15"} {
		if !strings.Contains(log, want) {
			t.Fatalf("closing line must contain %q:\n%s", want, log)
		}
	}
}

func installSlidesSession(s *Service, pages int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	shown := make([][]byte, pages)
	for i := range shown {
		shown[i] = []byte{0xff, 0xd8, 0xff, byte(i + 1)}
	}
	s.current = &session{view: Meeting{ID: "m-test", State: InMeeting, Ready: true}, slides: &slidePages{shown: shown, current: 1}}
}

func sharePage(t *testing.T, s *Service) int {
	t.Helper()
	out, err := s.Slides(t.Context(), "state", "")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := out.(map[string]any)
	page, _ := m["page"].(int)
	return page
}

func TestSlidesShareContinueAfterPageLoss(t *testing.T) {
	s, f := slidesService(t, true)
	installSlidesSession(s, 2)
	ctx := t.Context()
	if _, err := s.Slides(ctx, "share", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(ctx, "next", ""); err != nil {
		t.Fatal(err)
	}
	if got := sharePage(t, s); got != 2 {
		t.Fatalf("page after next: %d", got)
	}
	f.slideSharing = false
	f.slidePhase = "lost"
	f.slideEnded = "stopped_by_page"
	f.slideCmds = nil
	if _, err := s.Slides(ctx, "share", ""); err != nil {
		t.Fatal(err)
	}
	if got := sharePage(t, s); got != 2 {
		t.Fatalf("page-caused loss must continue at current page, got %d", got)
	}
	found := false
	for _, c := range f.slideCmds {
		if c == "page:2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("re-share after page loss must send page 2, cmds=%v", f.slideCmds)
	}

	f.slideSharing = false
	f.slidePhase = "idle"
	f.slideEnded = "stopped_by_user"
	f.slideCmds = nil
	if _, err := s.Slides(ctx, "share", ""); err != nil {
		t.Fatal(err)
	}
	if got := sharePage(t, s); got != 1 {
		t.Fatalf("share after user stop must restart at page 1, got %d", got)
	}
}

func TestSlidesIgnoredShareChangesNothing(t *testing.T) {
	s, f := slidesService(t, true)
	installSlidesSession(s, 2)
	ctx := t.Context()
	if _, err := s.Slides(ctx, "share", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(ctx, "next", ""); err != nil {
		t.Fatal(err)
	}
	f.slideCmds = nil
	out, err := s.Slides(ctx, "share", "")
	if err != nil {
		t.Fatal(err)
	}
	if out == nil {
		t.Fatal("ignored share must still answer from the joiner")
	}
	for _, c := range f.slideCmds {
		if strings.HasPrefix(c, "page:") {
			t.Fatalf("ignored share must not send a page, cmds=%v", f.slideCmds)
		}
	}
	if got := sharePage(t, s); got != 2 {
		t.Fatalf("ignored share must not reset the page, got %d", got)
	}
}

func TestSlidesTurnDuringUnknown(t *testing.T) {
	s, f := slidesService(t, true)
	installSlidesSession(s, 3)
	ctx := t.Context()
	f.slideSharing = true
	f.slidePhase = "unknown"
	if _, err := s.Slides(ctx, "next", ""); err != nil {
		t.Fatal(err)
	}
	if got := sharePage(t, s); got != 2 {
		t.Fatalf("turn during unknown must move the counter when the page takes it, got %d", got)
	}
	found := false
	for _, c := range f.slideCmds {
		if c == "page:2" {
			found = true
		}
	}
	if !found {
		t.Fatalf("turn during unknown must send the picture, cmds=%v", f.slideCmds)
	}
	f.slideShowFail = true
	_, _ = s.Slides(ctx, "previous", "")
	f.slideShowFail = false
	if got := sharePage(t, s); got != 2 {
		t.Fatalf("failed send during unknown must not move the counter, got %d", got)
	}
}

func TestSlidesEventEnqueueNeverBlocks(t *testing.T) {
	s, _ := slidesService(t, true)
	s.mu.Lock()
	r := &session{view: Meeting{ID: "m-lock", State: InMeeting, Ready: true}, slides: newSlidePages()}
	s.current = r
	s.startSlidesQueue(r)
	s.mu.Unlock()

	out := &lockedBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	defer slog.SetDefault(old)

	s.mu.Lock()
	done := make(chan struct{})
	go func() {
		s.SlidesEvent(`{"code":"attached","connections":1}`)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SlidesEvent blocked while the service lock was held")
	}
	s.mu.Unlock()

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(out.String(), "event=attached") {
		if time.Now().After(deadline) {
			t.Fatalf("queued event was never handled:\n%s", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
