package meeting

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func classicPDF(pages int, trailer string) []byte {
	return []byte(fmt.Sprintf("%%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count %d >>\nendobj\n4 0 obj\n<< /Length 9 >>\nstream\n/Encrypt \nendstream\nendobj\ntrailer\n<< /Root 1 0 R %s >>\nstartxref\n0\n%%%%EOF\n", pages, trailer))
}

func packedPDF(pages int, xref string) []byte {
	a, b := "<< /Type /Catalog /Pages 2 0 R >>", fmt.Sprintf("<< /Type /Pages /Count %d >>", pages)
	head := fmt.Sprintf("1 0 2 %d ", len(a))
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	_, _ = io.WriteString(w, head+a+b)
	_ = w.Close()
	return []byte(fmt.Sprintf("%%PDF-1.7\n5 0 obj\n<< /Type /ObjStm /N 2 /First %d /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream\nendobj\n6 0 obj\n<< /Type /XRef /Root 1 0 R %s /Length 1 >>\nstream\nx\nendstream\nendobj\nstartxref\n0\n%%%%EOF\n", len(head), z.Len(), z.String(), xref))
}

func pictures() (pngBytes, jpegBytes []byte) {
	var a, b bytes.Buffer
	img := image.NewGray(image.Rect(0, 0, 4, 4))
	_ = png.Encode(&a, img)
	_ = jpeg.Encode(&b, img, nil)
	return a.Bytes(), b.Bytes()
}

func TestSlideFilesAreChecked(t *testing.T) {
	p, j := pictures()
	for name, c := range map[string]struct {
		kind  string
		data  []byte
		pages int
		err   error
	}{
		"classic":          {"application/pdf", classicPDF(3, ""), 3, nil},
		"compressed":       {"application/pdf", packedPDF(100, ""), 100, nil},
		"an update wins":   {"application/pdf", append(classicPDF(3, ""), "2 0 obj\n<< /Type /Pages /Count 5 >>\nendobj\n"...), 5, nil},
		"password":         {"application/pdf", classicPDF(3, "/Encrypt 9 0 R"), 0, errSlidePassword},
		"password in xref": {"application/pdf", packedPDF(3, "/Encrypt 9 0 R"), 0, errSlidePassword},
		"too long":         {"application/pdf", classicPDF(101, ""), 0, errSlidePages},
		"no pages":         {"application/pdf", classicPDF(0, ""), 0, errSlidePDF},
		"cut off":          {"application/pdf", []byte("%PDF-1.4\n1 0 obj\n<<"), 0, errSlidePDF},
		"not a pdf":        {"application/pdf", p, 0, errSlideType},
		"png":              {"image/png", p, 1, nil},
		"jpeg":             {"image/jpeg", j, 1, nil},
		"mislabelled":      {"image/png", j, 0, errSlideType},
		"corrupt png":      {"image/png", p[:12], 0, errSlideDecode},
		"other type":       {"image/gif", []byte("GIF89a"), 0, errSlideType},
		"too big":          {"image/png", make([]byte, maxSlideBytes+1), 0, errSlideLarge},
	} {
		if pages, err := checkSlides(c.kind, c.data); pages != c.pages || err != c.err {
			t.Error(name, pages, err)
		}
	}
}

func TestSlideNamesAreBasenames(t *testing.T) {
	for raw, want := range map[string]string{
		"%E5%AD%A3%E5%A0%B1.pdf": "季報.pdf", "..%2F..%2Fdeck.pdf": "deck.pdf", `C:\a\b.pdf`: "b.pdf",
		"": "slides.pdf", "..": "slides.pdf", "a%0D%0Ab.pdf": "ab.pdf",
	} {
		if got := slideName(raw, "application/pdf"); got != want {
			t.Errorf("%q = %q", raw, got)
		}
	}
	if got := slideName(strings.Repeat("長", 200), "image/png"); len(got) > maxSlideName {
		t.Error(len(got))
	}
}

type deckRig struct {
	s       *Service
	f       *fake
	project string
	at      time.Time
}

func decks(t *testing.T) *deckRig {
	s, f := setup(t)
	s.cfg.Slides = true
	r := &deckRig{s: s, f: f, project: "p", at: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	s.cfg.Project = func() string { return r.project }
	s.cfg.Now = func() time.Time { return r.at }
	s.cfg.Member = func(_ context.Context, bot string) (string, string, error) {
		if bot == "elsewhere" || bot == "their second" {
			return "q", bot, nil
		}
		return "p", "name of " + bot, nil
	}
	return r
}

func (r *deckRig) stage(bot string, data []byte) (StagedSlides, error) {
	return r.s.stageSlides(context.Background(), bot, "secret-client.pdf", "application/pdf", data)
}

func (r *deckRig) files(t *testing.T) []string {
	var names []string
	err := filepath.WalkDir(r.s.slidePath(), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		want := fs.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		} else {
			names = append(names, d.Name())
		}
		if info.Mode().Perm() != want {
			t.Error(path, info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func TestAStagedDeckIsReplacedOnlyByItsBotAndKeptPrivate(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	r := decks(t)
	for _, bot := range []string{"other", "elsewhere"} {
		if _, err := r.stage(bot, classicPDF(1, "")); err != ErrNotEntry {
			t.Fatal(bot, err)
		}
	}
	first, err := r.stage("bot", classicPDF(2, ""))
	if err != nil || first.Pages != 2 || first.BotName != "name of bot" || first.ProjectID != "p" || !first.ExpiresAt.Equal(r.at.Add(24*time.Hour)) {
		t.Fatal(first, err)
	}
	if _, err := r.stage("specialist", classicPDF(1, "")); err != errSlideOther {
		t.Fatal(err)
	}
	if _, err := r.stage("bot", []byte("junk")); err != errSlideType || r.s.stagedSlides().ID != first.ID {
		t.Fatal(err)
	}
	second, err := r.stage("bot", classicPDF(4, ""))
	if err != nil || r.s.stagedSlides().ID != second.ID {
		t.Fatal(err)
	}
	if names := r.files(t); len(names) != 2 || strings.Contains(strings.Join(names, " "), first.ID) {
		t.Fatal(names)
	}
	if strings.Contains(log.String(), "secret-client") || !strings.Contains(log.String(), "filename_sha256=") {
		t.Fatal(log.String())
	}
	if !r.s.removeSlides() || r.s.removeSlides() || r.s.stagedSlides() != nil || len(r.files(t)) != 0 {
		t.Fatal("not removed")
	}
}

func TestAStagedDeckExpiresAndOrphansAreSwept(t *testing.T) {
	r := decks(t)
	if _, err := r.stage("bot", classicPDF(1, "")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.s.slidePath(deckKey("p"), ".tmp-left"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.s.sweepSlides()
	if len(r.files(t)) != 2 {
		t.Fatal(r.files(t))
	}
	r.at = r.at.Add(24 * time.Hour)
	r.s.sweepSlides()
	if len(r.files(t)) != 0 {
		t.Fatal(r.files(t))
	}
}

func TestADeckIsNeverServedForAnotherProjectAndGoesWithItsMeeting(t *testing.T) {
	r := decks(t)
	mux := http.NewServeMux()
	for _, p := range []string{"GET " + slidesRoute, "GET " + slidesRoute + "/file", "DELETE " + slidesRoute} {
		mux.Handle(p, r.s)
	}
	get := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	if w := get("GET", slidesRoute+"/file"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	deck := classicPDF(2, "")
	old, err := r.stage("bot", classicPDF(1, ""))
	if err != nil || old.ID == "" {
		t.Fatal(old, err)
	}
	staged, err := r.stage("bot", deck)
	if err != nil || staged.ID == old.ID {
		t.Fatal(staged, err)
	}
	if w := get("GET", slidesRoute); !strings.Contains(w.Body.String(), `"id":"`+staged.ID+`"`) {
		t.Fatal(w.Body.String())
	}
	file := slidesRoute + "/file?id=" + staged.ID
	for _, stale := range []string{slidesRoute + "/file", slidesRoute + "/file?id=", slidesRoute + "/file?id=" + old.ID} {
		if w := get("GET", stale); w.Code != 409 || !strings.Contains(w.Body.String(), `"error":"staged_slides_changed"`) || bytes.Contains(w.Body.Bytes(), deck) {
			t.Fatal(stale, w.Code, w.Body.String())
		}
	}
	w := get("GET", file)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), deck) || w.Header().Get("Content-Type") != "application/pdf" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(w.Code, w.Header())
	}
	r.project = "q"
	if w := get("GET", slidesRoute+"/file"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := get("GET", slidesRoute); w.Body.String() != "{\"staged\":null}\n" {
		t.Fatal(w.Body.String())
	}
	r.project = "p"
	r.s.cfg.Entry = func(context.Context, string) bool { return true }
	r.s.cfg.Eligible = func(context.Context, string) bool { return true }
	if _, err := r.s.Start(context.Background(), "elsewhere", testLink, "pw1"); err != nil {
		t.Fatal(err)
	}
	if w := get("GET", file); w.Code != 409 || !strings.Contains(w.Body.String(), "slides_other_project") {
		t.Fatal("served into another project's meeting", w.Code)
	}
	eventually := func(state func() bool) {
		for end := time.Now().Add(5 * time.Second); !state(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("meeting state", r.s.Current())
			}
		}
	}
	leave := func() {
		eventually(func() bool { return r.s.Current().JoinedAt != nil })
		if _, err := r.s.Leave(); err != nil {
			t.Fatal(err)
		}
		eventually(func() bool { v := r.s.Current(); return v.State == Ended || v.State == Failed })
	}
	leave()
	if r.s.stagedSlides() == nil {
		t.Fatal("another project's meeting removed the deck")
	}
	if _, err := r.s.Start(context.Background(), "bot", testLink, "pw1"); err != nil {
		t.Fatal(err)
	}
	if w := get("GET", file); w.Code != 200 {
		t.Fatal(w.Code)
	}
	leave()
	if r.s.stagedSlides() != nil || len(r.files(t)) != 0 {
		t.Fatal("kept after its meeting")
	}
	if w := get("DELETE", slidesRoute); w.Body.String() != "{\"removed\":false}\n" {
		t.Fatal(w.Body.String())
	}
}

func TestEachProjectHasItsOwnDeck(t *testing.T) {
	r := decks(t)
	ours, err := r.stage("bot", classicPDF(2, ""))
	if err != nil {
		t.Fatal(err)
	}
	r.project = "q"
	if r.s.stagedSlides() != nil || r.s.removeSlides() {
		t.Fatal("the other project's deck is visible")
	}
	if _, _, err := r.s.openSlides(context.Background(), ours.ID); err != errSlideNone {
		t.Fatal(err)
	}
	theirs, err := r.stage("elsewhere", classicPDF(3, ""))
	if err != nil || r.s.stagedSlides().ID != theirs.ID {
		t.Fatal(err)
	}
	if _, err := r.stage("their second", classicPDF(1, "")); err != errSlideOther {
		t.Fatal(err)
	}
	r.project = "p"
	if v := r.s.stagedSlides(); v == nil || v.ID != ours.ID || len(r.files(t)) != 4 {
		t.Fatal(v, r.files(t))
	}
}

func TestWithSlidesOffNothingIsStagedListedOrServed(t *testing.T) {
	r := decks(t)
	if _, err := r.stage("bot", classicPDF(1, "")); err != nil {
		t.Fatal(err)
	}
	r.s.cfg.Slides = false
	if _, err := r.stage("bot", classicPDF(1, "")); err != errSlideDisabled {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET "+slidesRoute, r.s)
	mux.Handle("GET "+slidesRoute+"/file", r.s)
	list, file := httptest.NewRecorder(), httptest.NewRecorder()
	mux.ServeHTTP(list, httptest.NewRequest("GET", slidesRoute, nil))
	mux.ServeHTTP(file, httptest.NewRequest("GET", slidesRoute+"/file", nil))
	if list.Body.String() != "{\"staged\":null}\n" || file.Code != 403 || !strings.Contains(file.Body.String(), "slides_disabled") {
		t.Fatal(list.Body.String(), file.Code, file.Body.String())
	}
	r.s.cfg.Slides = true
	if r.s.stagedSlides() == nil {
		t.Fatal("the deck was lost")
	}
}

func TestAHostilePDFIsScannedInLinearTime(t *testing.T) {
	for _, unit := range []string{"1 0 obj\n", "trailer\n"} {
		data := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte(unit), 1<<16)...)
		start := time.Now()
		if _, err := checkSlides("application/pdf", data); err != errSlidePDF {
			t.Fatal(unit, err)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Fatal(unit, took)
		}
	}
}

func TestAnExpiredDeckOfAnotherProjectIsSwept(t *testing.T) {
	for name, touch := range map[string]func(*deckRig){
		"list":  func(r *deckRig) { r.s.stagedSlides() },
		"stage": func(r *deckRig) { _, _ = r.stage("elsewhere", classicPDF(1, "")) },
	} {
		r := decks(t)
		if _, err := r.stage("bot", classicPDF(1, "")); err != nil {
			t.Fatal(err)
		}
		r.project, r.at = "q", r.at.Add(24*time.Hour)
		touch(r)
		if _, err := os.Stat(r.s.slidePath(deckKey("p"))); !os.IsNotExist(err) {
			t.Fatal(name, "kept", err)
		}
	}
}
