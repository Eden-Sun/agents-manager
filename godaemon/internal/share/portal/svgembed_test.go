//go:build unix

package portal

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/compose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

func jpegBytes(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(0, 0, color.RGBA{1, 2, 3, 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestSvgPhotoRefsAreEmbeddedOnTheWayOut(t *testing.T) {
	e := newEnv(t)
	id, token := e.shareBot("svgpub", core.ProfileRestricted)
	if err := writeFile(filepath.Join(e.root, "svgpub", "inbox", "p.jpg"), jpegBytes(t, 400, 300)); err != nil {
		t.Fatal(err)
	}
	src := `<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/p.jpg"/><image href="inbox/nope.jpg"/></svg>`
	dir := e.outboxOf(id)
	if err := writeFile(filepath.Join(dir, "poster.svg"), src); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(dir, "plain.svg"), "<svg/>"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"inline=1", ""} {
		r, body := e.download(token, "poster.svg", q)
		if r.StatusCode != 200 || !strings.Contains(string(body), "data:image/jpeg;base64,") || !strings.Contains(string(body), `data-am-embed="not_found"`) {
			t.Fatalf("%q: %d %.200s", q, r.StatusCode, body)
		}
		if r.Header.Get("Content-Length") != strconv.Itoa(len(body)) {
			t.Fatalf("the length is the embedded one: %s vs %d", r.Header.Get("Content-Length"), len(body))
		}
		if q == "inline=1" && r.Header.Get("Content-Type") != "image/svg+xml" {
			t.Fatal(r.Header)
		}
		if q == "" && !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") {
			t.Fatal(r.Header)
		}
	}
	if r, body := e.download(token, "plain.svg", "inline=1"); r.StatusCode != 200 || string(body) != "<svg/>" {
		t.Fatal(r.StatusCode, string(body))
	}
	data, err := os.ReadFile(filepath.Join(dir, "poster.svg"))
	if err != nil || string(data) != src {
		t.Fatal("the source SVG is never changed")
	}
}

func TestOnlySvgDownloadsAreComposed(t *testing.T) {
	called := false
	dl := newDownload("a.txt", 3, []byte("abc"), bytes.NewReader(nil), false, func() error { return nil })
	dl.embed = func(context.Context, []byte) ([]byte, bool) { called = true; return nil, false }
	p := New(Deps{})
	if got, ok := p.embedSVG(context.Background(), "a.txt", dl); !ok || got != dl || called {
		t.Fatal("a non-SVG download is streamed as is")
	}
	if got, ok := p.embedSVG(context.Background(), "a.SVG", newDownload("a.SVG", 1, []byte("x"), bytes.NewReader(nil), false, func() error { return nil })); !ok || got.Len != 1 {
		t.Fatal("a download without an embedder is streamed as is")
	}
}

func TestAComposeFailureIsUnavailableAndClosesTheSource(t *testing.T) {
	p := New(Deps{})
	closed := 0
	dl := newDownload("a.svg", 6, []byte("<svg/>"), bytes.NewReader(nil), false, func() error { closed++; return nil })
	dl.embed = func(context.Context, []byte) ([]byte, bool) { return nil, false }
	if _, ok := p.embedSVG(context.Background(), "a.svg", dl); ok || closed != 1 {
		t.Fatal("a busy compose slot or a stale host is unavailable", closed)
	}
	short := newDownload("b.svg", 100, []byte("<svg"), io.LimitReader(strings.NewReader(""), 0), false, func() error { return nil })
	short.embed = func(_ context.Context, b []byte) ([]byte, bool) { return b, true }
	if _, ok := p.embedSVG(context.Background(), "b.svg", short); ok {
		t.Fatal("an SVG shorter than its declared length is never sent")
	}
}

func TestTheLocalEmbedderWaitsForTheGlobalSlot(t *testing.T) {
	e := newEnv(t)
	id, _ := e.shareBot("slotpub", core.ProfileRestricted)
	release, ok := compose.DefaultSlots.Acquire(context.Background(), time.Second)
	if !ok {
		t.Fatal("slot")
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	svg := []byte(`<svg><image href="inbox/p.jpg"/></svg>`)
	if _, ok := e.fake.attach.localSVGEmbed(id)(ctx, svg); ok {
		t.Fatal("no slot means unavailable")
	}
	if out, ok := e.fake.attach.localSVGEmbed(id)(ctx, []byte("<svg/>")); !ok || string(out) != "<svg/>" {
		t.Fatal("nothing to embed needs no slot")
	}
}

func TestARemoteEmbedderRefusesAStaleHost(t *testing.T) {
	site := &admin.RemoteSite{Conn: &admin.FencedConn{}, Host: "h"}
	if _, ok := remoteSVGEmbed(site)(context.Background(), []byte(`<svg><image href="inbox/a.jpg"/></svg>`)); ok {
		t.Fatal("a host whose authority is no longer current is unavailable")
	}
}

func TestARemoteShareDownloadEmbedsItsInboxPhotos(t *testing.T) {
	r := setupRemote(t, "svg-remote")
	if err := writeFile(filepath.Join(r.inbox(), "p.jpg"), jpegBytes(t, 400, 300)); err != nil {
		t.Fatal(err)
	}
	src := `<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/p.jpg"/><image href="inbox/nope.jpg"/></svg>`
	r.put("poster.svg", src)
	for _, q := range []string{"inline=1", ""} {
		resp, body := r.download(r.token, "poster.svg", q)
		if resp.StatusCode != 200 || !strings.Contains(string(body), "data:image/jpeg;base64,") || !strings.Contains(string(body), `data-am-embed="not_found"`) {
			t.Fatalf("%q: %d %.200s", q, resp.StatusCode, body)
		}
		if resp.Header.Get("Content-Length") != strconv.Itoa(len(body)) {
			t.Fatal(q, resp.Header.Get("Content-Length"), len(body))
		}
	}
	data, err := os.ReadFile(filepath.Join(r.outbox, "poster.svg"))
	if err != nil || string(data) != src {
		t.Fatal("the remote outbox SVG is never changed", err)
	}
}

func TestTheRemoteSourceAndHostSlotsAreReleasedBeforeEmbedding(t *testing.T) {
	r := setupRemote(t, "svg-release")
	if err := writeFile(filepath.Join(r.inbox(), "p.jpg"), jpegBytes(t, 40, 30)); err != nil {
		t.Fatal(err)
	}
	r.put("poster.svg", `<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/p.jpg"/></svg>`)
	dl, res := r.fake.attach.OpenShareFile(bg, r.bot, "poster.svg")
	if res != FileOpened || dl.embed == nil {
		t.Fatal("a remote SVG download carries the remote embedder", res)
	}
	if len(admin.HostSlot(r.host)) == 0 || len(admin.HostDownloadSlot(r.host)) == 0 {
		t.Fatal("the open download holds both host slots")
	}
	inner := dl.embed
	entered := false
	dl.embed = func(ctx context.Context, svg []byte) ([]byte, bool) {
		entered = true
		if r.sites.tr.closes.Load() == 0 {
			t.Error("the source is closed before embedding")
		}
		if len(admin.HostSlot(r.host)) != 0 || len(admin.HostDownloadSlot(r.host)) != 0 {
			t.Error("both host slots are back before the photo stats and fetch")
		}
		return inner(ctx, svg)
	}
	out, ok := r.portal.embedSVG(bg, "poster.svg", dl)
	if !ok || !entered || !strings.Contains(string(out.Head), "data:image/jpeg;base64,") {
		t.Fatal(ok, entered)
	}
	out.Close()
}

func TestASvgWithoutAWorkspaceIsSentAsIsEvenWhenTheComposeSlotIsTaken(t *testing.T) {
	e := newEnv(t)
	src := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/p.jpg"/></svg>`)
	release, ok := compose.DefaultSlots.Acquire(context.Background(), time.Second)
	if !ok {
		t.Fatal("slot")
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	dl := newDownload("poster.svg", uint64(len(src)), src, bytes.NewReader(nil), false, func() error { return nil })
	dl.embed = e.fake.attach.localSVGEmbed(db.NewULID())
	out, ok := e.portal.embedSVG(ctx, "poster.svg", dl)
	if !ok || !bytes.Equal(out.Head, src) || out.Len != uint64(len(src)) {
		t.Fatal("no workspace means the SVG is sent byte for byte without waiting for a compose slot", ok)
	}
}
