//go:build unix

package compose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

type fakePhotos struct {
	root      string
	statErr   error
	fetchErr  error
	fetched   [][]string
	eachMax   uint64
	totalMax  uint64
	statCalls int
}

func (f *fakePhotos) PhotoStats(_ context.Context, rels [][]string) ([]*admin.PhotoStat, error) {
	f.statCalls++
	if f.statErr != nil {
		return nil, f.statErr
	}
	out := make([]*admin.PhotoStat, len(rels))
	for i, rel := range rels {
		meta, why := LocalSource{Folder: f.root}.Stat(rel)
		if why != "" {
			continue
		}
		out[i] = &admin.PhotoStat{Ino: meta.Ino, Size: meta.Len, MtimeNS: meta.MtimeNS}
	}
	return out, nil
}

func (f *fakePhotos) PhotoFetch(_ context.Context, rels [][]string, eachMax, totalMax uint64) ([]admin.PhotoResult, error) {
	f.fetched = append(f.fetched, rels...)
	f.eachMax, f.totalMax = eachMax, totalMax
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	out := make([]admin.PhotoResult, len(rels))
	var total uint64
	for i, rel := range rels {
		data, why := LocalSource{Folder: f.root}.Read(rel, eachMax)
		switch {
		case why == "source_too_large":
			out[i].Err = why
		case why != "":
			out[i].Err = "not_found"
		case uint64(len(data)) > eachMax || total+uint64(len(data)) > totalMax:
			out[i].Err = "source_too_large"
		default:
			total += uint64(len(data))
			out[i].Data = data
		}
	}
	return out, nil
}

func marks(out string) []string {
	var m []string
	for _, part := range strings.Split(out, `data-am-embed="`)[1:] {
		m = append(m, part[:strings.IndexByte(part, '"')])
	}
	return m
}

func TestARemoteSvgGetsItsInboxPhotosEmbedded(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/p.jpg"), jpegOf(t, 400, 300))
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><image href="inbox/p.jpg"/><image href="inbox/nope.jpg"/></svg>`)
	f := &fakePhotos{root: dir}
	out := string(embedRemote(context.Background(), f, "h", t.Name()+"#1", dir, svg))
	if !strings.Contains(out, "data:image/jpeg;base64,") {
		t.Fatalf("the photo is embedded: %.200s", out)
	}
	if !strings.Contains(out, `data-am-embed="not_found"`) {
		t.Fatalf("a missing photo is marked not_found like local: %.200s", out)
	}
	if f.eachMax != PhotoSourceMax || f.totalMax != RemotePhotosTotalMax {
		t.Fatalf("fetch limits: %d %d", f.eachMax, f.totalMax)
	}
	if len(f.fetched) != 1 || strings.Join(f.fetched[0], "/") != "inbox/p.jpg" {
		t.Fatalf("only the photo that exists is fetched: %v", f.fetched)
	}
	f.fetched = nil
	again := string(embedRemote(context.Background(), f, "h", t.Name()+"#1", dir, svg))
	if again != out || len(f.fetched) != 0 {
		t.Fatalf("a cached photo is not fetched again: %v", f.fetched)
	}
}

func TestARemoteSymlinkedPhotoIsNotEmbedded(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "ws")
	write(t, filepath.Join(root, "outside/secret.jpg"), jpegOf(t, 50, 50))
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(ws, "linked")); err != nil {
		t.Fatal(err)
	}
	f := &fakePhotos{root: ws}
	out := string(embedRemote(context.Background(), f, "h", t.Name(), ws, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="linked/secret.jpg"/></svg>`)))
	if strings.Contains(out, "base64") || !strings.Contains(out, `data-am-embed="not_found"`) {
		t.Fatalf("%s", out)
	}
}

func TestTheRemotePhotoFetchHasATotalCap(t *testing.T) {
	dir := scratch(t)
	for _, name := range []string{"a.bin", "b.bin", "c.bin"} {
		p := filepath.Join(dir, "inbox", name)
		fh, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := fh.Truncate(25 * 1024 * 1024); err != nil {
			t.Fatal(err)
		}
		fh.Close()
	}
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/a.bin"/><image href="inbox/b.bin"/><image href="inbox/c.bin"/></svg>`)
	m := marks(string(embedRemote(context.Background(), &fakePhotos{root: dir}, "h", t.Name(), dir, svg)))
	if len(m) != 3 || m[2] != "source_too_large" || m[0] == "source_too_large" || m[1] == "source_too_large" {
		t.Fatalf("the third photo pushes the total past 64 MiB: %v", m)
	}
}

func TestARemoteFetchFailureMarksReadFailedAndIsNotCached(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/p.jpg"), jpegOf(t, 40, 30))
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/p.jpg"/></svg>`)
	f := &fakePhotos{root: dir, fetchErr: errors.New("ssh down")}
	if m := marks(string(embedRemote(context.Background(), f, "h", t.Name(), dir, svg))); len(m) != 1 || m[0] != "read_failed" {
		t.Fatalf("%v", m)
	}
	f.fetchErr = nil
	if out := string(embedRemote(context.Background(), f, "h", t.Name(), dir, svg)); !strings.Contains(out, "data:image/jpeg;base64,") {
		t.Fatalf("the next attempt embeds: %.200s", out)
	}
}

func TestARemoteStatFailureMarksNotFound(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/p.jpg"), jpegOf(t, 40, 30))
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/p.jpg"/></svg>`)
	f := &fakePhotos{root: dir, statErr: errors.New("ssh down")}
	if m := marks(string(embedRemote(context.Background(), f, "h", t.Name(), dir, svg))); len(m) != 1 || m[0] != "not_found" || len(f.fetched) != 0 {
		t.Fatalf("%v %v", m, f.fetched)
	}
}

func TestARemoteSvgWithoutImagesIsUntouched(t *testing.T) {
	f := &fakePhotos{root: t.TempDir()}
	for _, svg := range []string{`<svg><rect/></svg>`, `<svg><image href="#a"/><image href="http://x/a.jpg"/></svg>`} {
		if out := string(embedRemote(context.Background(), f, "h", "a", "/w", []byte(svg))); out != svg {
			t.Fatalf("%q became %q", svg, out)
		}
	}
	if f.statCalls != 0 {
		t.Fatal("nothing to embed means no remote calls")
	}
}

func TestReferencedRelsAreUniqueAndCapped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<svg>`)
	for i := 0; i < 3*maxImages; i++ {
		fmt.Fprintf(&b, `<image href="inbox/a%d.jpg"/>`, i)
	}
	b.WriteString(`</svg>`)
	if rels := ReferencedRels([]byte(b.String())); len(rels) != maxImages*2 {
		t.Fatalf("capped at %d: %d", maxImages*2, len(rels))
	}
	rels := ReferencedRels([]byte(`<svg><image href="inbox/a.jpg"/><image href="./inbox/a.jpg"/><image href="inbox%2Fb.jpg"/></svg>`))
	if len(rels) != 3 || strings.Join(rels[0], "/") != "inbox/a.jpg" || strings.Join(rels[1], "/") != "inbox%2Fb.jpg" || strings.Join(rels[2], "/") != "inbox/b.jpg" {
		t.Fatalf("unique, in order, both candidates: %v", rels)
	}
}

func TestThePhotoCacheDoesNotMixTwoHosts(t *testing.T) {
	rel := []string{"inbox", "same.jpg"}
	meta := PhotoMeta{Ino: 7, Len: 1234, MtimeNS: 99}
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/same.jpg"/></svg>`)
	on := func(host string, data []byte) string {
		src := NewPrefetchedSource(t.Name()+host, "/home/u/shared-bots/x", [][]string{rel}, []*PhotoMeta{&meta}, []*PhotoData{{Data: data}})
		out, ok := EmbedWith(svg, src)
		if !ok {
			t.Fatal("expected a change")
		}
		return string(out)
	}
	a := on("host-a", jpegOf(t, 200, 100))
	b := on("host-b", jpegOf(t, 100, 200))
	if a == b || !strings.Contains(a, "data:image/jpeg;base64,") || !strings.Contains(b, "data:image/jpeg;base64,") {
		t.Fatal("two hosts keep their own photos")
	}
	if again := on("host-a", []byte("not an image at all")); again != a {
		t.Fatal("the same host reuses its cache")
	}
}

func TestAPrefetchedSourceEmbedsTheSameAsTheLocalFolder(t *testing.T) {
	dir := scratch(t)
	data := jpegOf(t, 640, 480)
	write(t, filepath.Join(dir, "inbox/p.jpg"), data)
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/p.jpg"/><image href="inbox/missing.jpg"/></svg>`)
	local, ok := Embed(svg, dir)
	if !ok {
		t.Fatal("expected a change")
	}
	fi, err := os.Stat(filepath.Join(dir, "inbox/p.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	rels := [][]string{{"inbox", "p.jpg"}, {"inbox", "missing.jpg"}}
	metas := []*PhotoMeta{{Ino: uint64(st.Ino), Len: uint64(fi.Size()), MtimeNS: fi.ModTime().UnixNano()}, nil}
	remote, ok := EmbedWith(svg, NewPrefetchedSource(t.Name(), "/w", rels, metas, []*PhotoData{{Data: data}, nil}))
	if !ok || string(local) != string(remote) {
		t.Fatal("local and prefetched sources embed the same")
	}
	got := ReferencedRels(svg)
	if len(got) != 2 || !equalParts(got[0], rels[0]) || !equalParts(got[1], rels[1]) {
		t.Fatalf("%v", got)
	}
}

func TestAuthorityScopeSeparatesConnectionGenerations(t *testing.T) {
	siteAt := func(gen uint64) *admin.RemoteSite {
		return &admin.RemoteSite{Conn: &admin.FencedConn{Fence: ports.HostFence{HostID: "host-auth-test", Generation: gen}}, Host: "host-auth-test"}
	}
	a, b := AuthorityScope(siteAt(1)), AuthorityScope(siteAt(2))
	if a == b {
		t.Fatal("a repointed host is a different authority")
	}
	scopeA, scopeB := ScopeOf(a, "/home/u/ws"), ScopeOf(b, "/home/u/ws")
	rel := []string{"inbox", t.Name() + ".png"}
	meta := PhotoMeta{Ino: 1234, Len: 5678, MtimeNS: 999999}
	if IsCached(scopeA, rel, meta) || IsCached(scopeB, rel, meta) {
		t.Fatal("nothing cached yet")
	}
	EmbedWith([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/`+t.Name()+`.png"/></svg>`),
		NewPrefetchedSource(a, "/home/u/ws", [][]string{rel}, []*PhotoMeta{&meta}, []*PhotoData{{Data: jpegOf(t, 10, 10)}}))
	if !IsCached(scopeA, rel, meta) {
		t.Fatal("the same authority hits the cache")
	}
	if IsCached(scopeB, rel, meta) {
		t.Fatal("another authority never hits the old cache")
	}
	if AuthorityScope(nil) != "" || AuthorityScope(&admin.RemoteSite{}) != "" {
		t.Fatal("no connection has no authority")
	}
}

func TestPrefetchedCachingFollowsRust(t *testing.T) {
	ws := "/remote/" + t.Name()
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/a.jpg" width="10" height="10"/></svg>`)
	rels := [][]string{{"inbox", "a.jpg"}}
	photo := jpegOf(t, 40, 30)
	run := func(ino uint64, d *PhotoData) (string, bool) {
		meta := PhotoMeta{Ino: ino, Len: uint64(len(photo)), MtimeNS: 1}
		out, _ := EmbedWith(svg, NewPrefetchedSource("hostA#1", ws, rels, []*PhotoMeta{&meta}, []*PhotoData{d}))
		return string(out), IsCached(ScopeOf("hostA#1", ws), rels[0], meta)
	}
	if out, cached := run(7, &PhotoData{Err: "read_failed"}); marks(out)[0] != "read_failed" || cached {
		t.Fatal("a read-stage failure is not cached")
	}
	if out, cached := run(7, &PhotoData{Data: photo}); !strings.Contains(out, "data:image/jpeg") || !cached {
		t.Fatal("the next attempt embeds and is cached")
	}
	if out, cached := run(8, &PhotoData{Err: "source_too_large"}); marks(out)[0] != "source_too_large" || cached {
		t.Fatal("a total cap refusal is not cached")
	}
	if out, _ := run(8, &PhotoData{Data: photo}); !strings.Contains(out, "data:image/jpeg") {
		t.Fatal("it embeds once it fits")
	}
	if out, cached := run(11, &PhotoData{Err: "not_found"}); marks(out)[0] != "not_found" || !cached {
		t.Fatal("a permanently unreadable photo is cached as not_found")
	}
	if out, _ := run(11, nil); marks(out)[0] != "not_found" {
		t.Fatal("the second time uses the negative cache")
	}
	if out, cached := run(9, &PhotoData{Data: []byte("not an image")}); marks(out)[0] != "not_an_image" || !cached {
		t.Fatal("a bad image is still cached")
	}
	before := decodes.Load()
	run(9, &PhotoData{Data: []byte("not an image")})
	if decodes.Load() != before {
		t.Fatal("a cached bad image is not decoded again")
	}
	if out, _ := run(12, nil); marks(out)[0] != "read_failed" {
		t.Fatal("a stat without data is read_failed")
	}
}

func TestEmbedLocalWaitsForTheSlot(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/p.jpg"), jpegOf(t, 40, 30))
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="inbox/p.jpg"/></svg>`)
	slots := NewSlots()
	release, ok := slots.Acquire(context.Background(), time.Second)
	if !ok {
		t.Fatal("a free slot is taken at once")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, got := EmbedLocal(ctx, slots, svg, dir, true); got != LocalBusy {
		t.Fatalf("a busy slot means busy: %v", got)
	}
	release()
	release()
	out, got := EmbedLocal(context.Background(), slots, svg, dir, true)
	if got != LocalEmbedded || !strings.Contains(string(out), "data:image/jpeg") {
		t.Fatalf("%v", got)
	}
	if out, got := EmbedLocal(context.Background(), slots, svg, dir, false); got != LocalUnchanged || string(out) != string(svg) {
		t.Fatal("no folder leaves the SVG as is")
	}
	plain := []byte(`<svg><rect/></svg>`)
	if out, got := EmbedLocal(context.Background(), slots, plain, dir, true); got != LocalUnchanged || string(out) != string(plain) {
		t.Fatal("nothing to embed leaves the SVG as is")
	}
	if _, ok := slots.Acquire(context.Background(), time.Second); !ok {
		t.Fatal("the slot is free again after every call")
	}
}
