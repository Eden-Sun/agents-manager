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
	if n := strings.Count(log, "event=muted"); n != 57 {
		t.Fatalf("counted events past 60/min must be dropped (3 counted before the burst), got %d muted lines", n)
	}
	if !strings.Contains(log, "name=other") {
		t.Fatalf("unknown error names must log as other:\n%s", log)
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
	for _, want := range []string{"meeting=m-logtest", "result=stopped_by_page", "frames_sent=1000000042", "dropped_events=13"} {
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
	out, err := s.Slides(t.Context(), "state", "", "")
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
	if _, err := s.Slides(ctx, "share", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(ctx, "next", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := sharePage(t, s); got != 2 {
		t.Fatalf("page after next: %d", got)
	}
	f.slideSharing = false
	f.slidePhase = "lost"
	f.slideEnded = "stopped_by_page"
	f.slideCmds = nil
	if _, err := s.Slides(ctx, "share", "", ""); err != nil {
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
	if _, err := s.Slides(ctx, "share", "", ""); err != nil {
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
	if _, err := s.Slides(ctx, "share", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(ctx, "next", "", ""); err != nil {
		t.Fatal(err)
	}
	f.slideCmds = nil
	out, err := s.Slides(ctx, "share", "", "")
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
	if _, err := s.Slides(ctx, "next", "", ""); err != nil {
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
	_, _ = s.Slides(ctx, "previous", "", "")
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

func captureSlideLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	out := &lockedBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return out
}

func waitForSlideLog(t *testing.T, out *lockedBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("log does not contain %q:\n%s", want, out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startRealSlidesMeeting(t *testing.T, s *Service) Meeting {
	t.Helper()
	if _, err := s.Start(t.Context(), "bot", testLink, marker); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := s.Current()
		if v != nil && v.State == InMeeting && v.Ready {
			return *v
		}
		if time.Now().After(deadline) {
			t.Fatalf("meeting never became ready: %+v", v)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForMeetingState(t *testing.T, s *Service, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := s.Current()
		if v != nil && v.State == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("meeting never reached %s: %+v", want, v)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSlidesEventsFromRealBeginReachTheLog(t *testing.T) {
	s, _ := slidesService(t, true)
	out := captureSlideLogs(t)
	startRealSlidesMeeting(t, s)

	s.SlidesEvent(`{"code":"asked","result":"granted"}`)
	s.SlidesEvent(`{"code":"attached","connections":1}`)
	s.SlidesEvent(`{"code":"after_press","asked":true,"controlExists":true,"pressed":true}`)
	s.SlidesEvent(`{"code":"sending","frames":11,"width":1280,"height":720,"connections":1}`)

	for _, want := range []string{"event=asked", "event=attached", "event=after_press", "event=sending", "frames=11"} {
		waitForSlideLog(t, out, want)
	}
	s.SlidesEvent(`{"code":"stopped_by_user","connections":1}`)
	waitForSlideLog(t, out, "action=end")
	waitForSlideLog(t, out, "result=stopped_by_user")

	if _, err := s.Leave(); err != nil {
		t.Fatal(err)
	}
	waitForMeetingState(t, s, Ended)
	if n := strings.Count(out.String(), "action=end"); n != 1 {
		t.Fatalf("closing line must appear exactly once, got %d:\n%s", n, out.String())
	}
}

func TestSlidesLeaveDuringShareDrainsQueuedEvents(t *testing.T) {
	s, _ := slidesService(t, true)
	out := captureSlideLogs(t)
	startRealSlidesMeeting(t, s)

	s.SlidesEvent(`{"code":"attached","connections":1}`)
	waitForSlideLog(t, out, "event=attached")
	s.SlidesEvent(`{"code":"sending","frames":7,"width":1280,"height":720,"connections":1}`)

	if _, err := s.Leave(); err != nil {
		t.Fatal(err)
	}
	waitForMeetingState(t, s, Ended)
	waitForSlideLog(t, out, "frames=7")
	waitForSlideLog(t, out, "result=meeting_ended")
	if n := strings.Count(out.String(), "action=end"); n != 1 {
		t.Fatalf("closing line must appear exactly once, got %d:\n%s", n, out.String())
	}
}

func TestSlidesSecondMeetingGetsItsOwnEvents(t *testing.T) {
	s, _ := slidesService(t, true)
	out := captureSlideLogs(t)
	first := startRealSlidesMeeting(t, s)
	s.SlidesEvent(`{"code":"attached","connections":1}`)
	waitForSlideLog(t, out, "meeting="+first.ID)
	if _, err := s.Leave(); err != nil {
		t.Fatal(err)
	}
	waitForMeetingState(t, s, Ended)

	second := startRealSlidesMeeting(t, s)
	if second.ID == first.ID {
		t.Fatal("second meeting reused the first meeting id")
	}
	s.SlidesEvent(`{"code":"attached","connections":1}`)
	waitForSlideLog(t, out, "meeting="+second.ID+" attempt=0 event=attached")
	if _, err := s.Leave(); err != nil {
		t.Fatal(err)
	}
	waitForMeetingState(t, s, Ended)
}

func TestSlidesOffNeverLogsEvents(t *testing.T) {
	s, _ := slidesService(t, false)
	out := captureSlideLogs(t)
	startRealSlidesMeeting(t, s)
	s.SlidesEvent(`{"code":"attached","connections":1}`)
	time.Sleep(150 * time.Millisecond)
	if strings.Contains(out.String(), "event=attached") {
		t.Fatalf("slides off must not log slides events:\n%s", out.String())
	}
	if _, err := s.Leave(); err != nil {
		t.Fatal(err)
	}
	waitForMeetingState(t, s, Ended)
}
