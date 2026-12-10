//go:build unix

package compose

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func scratch(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "inbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	return base
}

func jpegOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x % 256), uint8(y % 256), 128, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func svgDoc(body string) string {
	return `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 800 600">` + body + `</svg>`
}

type imgRef struct {
	href *string
	mark *string
}

func strp(s string) *string { return &s }

func images(t *testing.T, out []byte) []imgRef {
	t.Helper()
	d := xml.NewDecoder(bytes.NewReader(out))
	var found []imgRef
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("the embedded SVG must stay well-formed XML: %v\n%s", err, out)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "image" {
			continue
		}
		var r imgRef
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "href":
				r.href = strp(a.Value)
			case "data-am-embed":
				r.mark = strp(a.Value)
			}
		}
		found = append(found, r)
	}
	return found
}

func decodeURI(t *testing.T, uri string) image.Image {
	t.Helper()
	_, b64, ok := strings.Cut(uri, ";base64,")
	if !ok {
		t.Fatalf("not a base64 data URI: %.60s", uri)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func dims(img image.Image) [2]int {
	return [2]int{img.Bounds().Dx(), img.Bounds().Dy()}
}

func mustEmbed(t *testing.T, svg, dir string) []byte {
	t.Helper()
	out, ok := Embed([]byte(svg), dir)
	if !ok {
		t.Fatalf("expected the SVG to change:\n%s", svg)
	}
	return out
}

func isJPEGURI(r imgRef) bool {
	return r.href != nil && strings.HasPrefix(*r.href, "data:image/jpeg;base64,")
}

func markOf(r imgRef) string {
	if r.mark == nil {
		return ""
	}
	return *r.mark
}

func TestInboxPhotosAreEmbeddedAndShrunk(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/01X-IMG_3801.jpeg"), jpegOf(t, 3200, 2400))
	write(t, filepath.Join(dir, "pics/a/small.jpg"), jpegOf(t, 400, 300))
	src := svgDoc(`<defs><clipPath id="c"><circle cx="200" cy="200" r="150"/></clipPath></defs>
               <image href="inbox/01X-IMG_3801.jpeg" x="0" y="0" width="400" height="300" preserveAspectRatio="xMidYMid slice" clip-path="url(#c)"/>
               <image xlink:href='./pics/a/small.jpg' width="100" height="75"></image>
               <!-- <image href="inbox/01X-IMG_3801.jpeg"/> a commented one does not count -->`)
	out := mustEmbed(t, src, dir)
	imgs := images(t, out)
	if len(imgs) != 2 {
		t.Fatalf("an <image> inside a comment does not count: %d", len(imgs))
	}
	for _, r := range imgs {
		if !isJPEGURI(r) || r.mark != nil {
			t.Fatalf("expected an embedded JPEG: %+v", r)
		}
	}
	if got := dims(decodeURI(t, *imgs[0].href)); got != [2]int{LongSide, 1200} {
		t.Fatalf("long side shrinks to the limit, keeping the ratio: %v", got)
	}
	if got := dims(decodeURI(t, *imgs[1].href)); got != [2]int{400, 300} {
		t.Fatalf("a small photo is not enlarged: %v", got)
	}
	text := string(out)
	if !strings.Contains(text, `preserveAspectRatio="xMidYMid slice" clip-path="url(#c)"`) {
		t.Fatal("other attributes stay verbatim")
	}
	if !strings.Contains(text, `<!-- <image href="inbox/01X-IMG_3801.jpeg"/>`) {
		t.Fatal("comments stay verbatim")
	}
	if st, err := os.Stat(filepath.Join(dir, "inbox/01X-IMG_3801.jpeg")); err != nil || st.Size() == 0 {
		t.Fatal("the source photo is untouched")
	}
}

func TestEscapesSchemesAndLinksAreRefused(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "bot")
	outside := filepath.Join(root, "outside")
	write(t, filepath.Join(outside, "secret.jpg"), jpegOf(t, 10, 10))
	write(t, filepath.Join(dir, "inbox/hard-src.jpg"), jpegOf(t, 10, 10))
	if err := os.Symlink(filepath.Join(outside, "secret.jpg"), filepath.Join(dir, "inbox/link.jpg")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "inbox/hard-src.jpg"), filepath.Join(dir, "inbox/hard.jpg")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, ".claude/x.jpg"), jpegOf(t, 10, 10))
	bad := []string{
		"../outside/secret.jpg",
		"inbox/../../x.jpg",
		filepath.Join(outside, "secret.jpg"),
		"file:///etc/passwd",
		"http://example.com/a.jpg",
		"https://example.com/a.jpg",
		"//example.com/a.jpg",
		"inbox%2F..%2F..%2Fx.jpg",
		`inbox\link.jpg`,
		"inbox/link.jpg",
		"linkdir/secret.jpg",
		"inbox/hard.jpg",
		".claude/x.jpg",
		"javascript:alert(1)",
	}
	var body strings.Builder
	for _, h := range bad {
		fmt.Fprintf(&body, `<image href="%s" width="1" height="1"/>`, strings.ReplaceAll(h, "&", "&amp;"))
	}
	imgs := images(t, mustEmbed(t, svgDoc(body.String()), dir))
	if len(imgs) != len(bad) {
		t.Fatalf("%d images, want %d", len(imgs), len(bad))
	}
	for i, r := range imgs {
		if r.href != nil {
			t.Fatalf("%s: the href must be removed", bad[i])
		}
		if r.mark == nil {
			t.Fatalf("%s: a reason must stay", bad[i])
		}
	}
}

func TestNonImagesAreRefusedAndFragmentsDataStay(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/notes.jpg"), []byte("<html>not a photo</html>"))
	heic := append(append([]byte{0, 0, 0, 24}, []byte("ftypheic")...), make([]byte, 16)...)
	write(t, filepath.Join(dir, "inbox/photo.heic"), heic)
	write(t, filepath.Join(dir, "inbox/CLAUDE.md"), []byte("# hi"))
	src := svgDoc(`<image href="inbox/notes.jpg"/><image href="inbox/photo.heic"/><image href="inbox/CLAUDE.md"/>
                <image href="inbox/missing.jpg"/><image href="#sym"/><image href="data:image/png;base64,AAAA"/>`)
	imgs := images(t, mustEmbed(t, src, dir))
	for i, want := range []string{"not_an_image", "heic_unsupported", "not_an_image", "not_found"} {
		if imgs[i].href != nil || markOf(imgs[i]) != want {
			t.Fatalf("image %d: %+v, want %s", i, imgs[i], want)
		}
	}
	if imgs[4].href == nil || *imgs[4].href != "#sym" || imgs[4].mark != nil {
		t.Fatalf("a fragment stays: %+v", imgs[4])
	}
	if imgs[5].href == nil || *imgs[5].href != "data:image/png;base64,AAAA" || imgs[5].mark != nil {
		t.Fatalf("a data URI stays: %+v", imgs[5])
	}
	if _, ok := Embed([]byte(svgDoc("<rect/>")), dir); ok {
		t.Fatal("nothing to embed")
	}
	if _, ok := Embed([]byte(svgDoc(`<image href="#a"/>`)), dir); ok {
		t.Fatal("a fragment alone changes nothing")
	}
}

func TestExifOrientationIsApplied(t *testing.T) {
	dir := scratch(t)
	raw := jpegOf(t, 200, 100)
	exif := []byte{'E', 'x', 'i', 'f', 0, 0, 'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0, 0, 0, 0, 0}
	withExif := append([]byte{}, raw[:2]...)
	withExif = append(withExif, 0xFF, 0xE1)
	withExif = binary.BigEndian.AppendUint16(withExif, uint16(len(exif)+2))
	withExif = append(withExif, exif...)
	withExif = append(withExif, raw[2:]...)
	write(t, filepath.Join(dir, "inbox/rot.jpg"), withExif)
	imgs := images(t, mustEmbed(t, svgDoc(`<image href="inbox/rot.jpg"/>`), dir))
	if got := dims(decodeURI(t, *imgs[0].href)); got != [2]int{100, 200} {
		t.Fatalf("orientation 6 rotates the photo: %v", got)
	}
}

func TestEveryExifOrientationMapsLikeRust(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	for i := range src.Pix {
		src.Pix[i] = 255
	}
	src.Pix[0] = 1
	corner := func(img *image.NRGBA) [2]int {
		for y := 0; y < img.Bounds().Dy(); y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				if img.Pix[img.PixOffset(x, y)] == 1 {
					return [2]int{x, y}
				}
			}
		}
		return [2]int{-1, -1}
	}
	cases := []struct {
		v      uint16
		size   [2]int
		corner [2]int
	}{
		{1, [2]int{3, 2}, [2]int{0, 0}},
		{2, [2]int{3, 2}, [2]int{2, 0}},
		{3, [2]int{3, 2}, [2]int{2, 1}},
		{4, [2]int{3, 2}, [2]int{0, 1}},
		{5, [2]int{2, 3}, [2]int{0, 0}},
		{6, [2]int{2, 3}, [2]int{1, 0}},
		{7, [2]int{2, 3}, [2]int{1, 2}},
		{8, [2]int{2, 3}, [2]int{0, 2}},
	}
	for _, c := range cases {
		o, ok := orientationFromExif(c.v)
		if !ok {
			t.Fatalf("%d must be a valid orientation", c.v)
		}
		got := applyOrientation(src, o)
		if dims(got) != c.size || corner(got) != c.corner {
			t.Fatalf("orientation %d: size %v corner %v, want %v %v", c.v, dims(got), corner(got), c.size, c.corner)
		}
	}
	for _, v := range []uint16{0, 9, 255, 256 + 6} {
		if _, ok := orientationFromExif(v); ok {
			t.Fatalf("%d must be rejected like the image crate does (values clamp to 255)", v)
		}
	}
	le := []byte{'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 0x01, 3, 0, 1, 0, 0, 0, 8, 0, 0, 0}
	if orientationFromExifChunk(le) != rotate270 {
		t.Fatal("little-endian TIFF headers are read too")
	}
	for _, broken := range [][]byte{nil, []byte("II*"), {'M', 'M', 0, 42, 0xFF, 0, 0, 0}, {'I', 'I', 42, 0, 8, 0, 0, 0, 5, 0}} {
		if orientationFromExifChunk(broken) != noTransforms {
			t.Fatalf("a broken chunk means no transform: %v", broken)
		}
	}
}

func TestResultsAreCachedUntilThePhotoChanges(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/p.jpg"), jpegOf(t, 300, 200))
	src := svgDoc(`<image href="inbox/p.jpg"/>`)
	before := decodes.Load()
	a := mustEmbed(t, src, dir)
	b := mustEmbed(t, src, dir)
	if !bytes.Equal(a, b) {
		t.Fatal("the same photo embeds the same")
	}
	if decodes.Load()-before != 1 {
		t.Fatalf("the second embed must come from the cache: %d decodes", decodes.Load()-before)
	}
	if err := os.Remove(filepath.Join(dir, "inbox/p.jpg")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "inbox/p.jpg"), jpegOf(t, 600, 200))
	c := mustEmbed(t, src, dir)
	if bytes.Equal(a, c) {
		t.Fatal("a changed photo must not reuse the old thumbnail")
	}
	if decodes.Load()-before < 2 {
		t.Fatal("a changed photo is decoded again")
	}
}

func TestAnImageOverThePixelBudgetIsRefusedBeforeDecode(t *testing.T) {
	dir := scratch(t)
	img := image.NewGray(image.Rect(0, 0, 8200, 6200))
	for i := range img.Pix {
		img.Pix[i] = 7
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "inbox/huge.png"), buf.Bytes())
	out := mustEmbed(t, svgDoc(`<image href="inbox/huge.png"/>`), dir)
	imgs := images(t, out)
	if len(imgs) != 1 || markOf(imgs[0]) != "image_too_large" {
		t.Fatalf("%+v", imgs)
	}
	if strings.Contains(string(out), "data:image") {
		t.Fatal("nothing embedded")
	}
}

func TestOversizedSidesAreADecodeFailure(t *testing.T) {
	hdr := func(w, h uint32) []byte {
		var b bytes.Buffer
		b.WriteString("\x89PNG\r\n\x1a\n")
		ihdr := binary.BigEndian.AppendUint32(nil, w)
		ihdr = binary.BigEndian.AppendUint32(ihdr, h)
		ihdr = append(ihdr, 8, 0, 0, 0, 0)
		b.Write(binary.BigEndian.AppendUint32(nil, 13))
		b.WriteString("IHDR")
		b.Write(ihdr)
		b.Write(binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...))))
		return b.Bytes()
	}
	if got := toDataURI(hdr(decodeSideMax+1, 10)); got.why != "decode_failed" {
		t.Fatalf("a side over the decoder limit must be refused: %+v", got)
	}
	if got := toDataURI(hdr(16000, 16000)); got.why != "image_too_large" {
		t.Fatalf("a huge declared size must be refused before allocating: %+v", got)
	}
}

func TestFailedRefsCountAgainstTheAttemptCap(t *testing.T) {
	dir := scratch(t)
	var body strings.Builder
	for i := 0; i < 40; i++ {
		junk := append([]byte("\x89PNG\r\n\x1a\n"), fmt.Sprintf("garbage-%d", i)...)
		write(t, filepath.Join(dir, fmt.Sprintf("inbox/bad%d.png", i)), junk)
		fmt.Fprintf(&body, `<image href="inbox/bad%d.png"/>`, i)
	}
	before := decodes.Load()
	imgs := images(t, mustEmbed(t, svgDoc(body.String()), dir))
	if decodes.Load()-before > maxAttempts {
		t.Fatal("decodes must not exceed the attempt cap")
	}
	if len(imgs) != 40 {
		t.Fatalf("%d", len(imgs))
	}
	if markOf(imgs[maxAttempts-1]) != "decode_failed" {
		t.Fatalf("%+v", imgs[maxAttempts-1])
	}
	for _, r := range imgs[maxAttempts:] {
		if markOf(r) != "too_many_images" {
			t.Fatalf("%+v", r)
		}
	}
}

func TestEmbeddedImagesStopAtTheImageCap(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/p.jpg"), jpegOf(t, 20, 10))
	var body strings.Builder
	for i := 0; i < maxImages+2; i++ {
		body.WriteString(`<image href="inbox/p.jpg"/>`)
	}
	imgs := images(t, mustEmbed(t, svgDoc(body.String()), dir))
	for i, r := range imgs {
		if i < maxImages && !isJPEGURI(r) {
			t.Fatalf("image %d must embed: %+v", i, r)
		}
		if i >= maxImages && markOf(r) != "too_many_images" {
			t.Fatalf("image %d is over the cap: %+v", i, r)
		}
	}
}

func TestANormalPhonePhotoStillEmbeds(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/p.jpg"), jpegOf(t, 3200, 2400))
	imgs := images(t, mustEmbed(t, svgDoc(`<image href="inbox/p.jpg"/>`), dir))
	if !isJPEGURI(imgs[0]) || imgs[0].mark != nil {
		t.Fatalf("%+v", imgs[0])
	}
}

func TestATagWithBothHrefAndXlinkHrefStaysWellFormed(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/a.jpg"), jpegOf(t, 40, 30))
	src := svgDoc(`<image href="inbox/a.jpg" xlink:href="inbox/a.jpg" width="4" height="3"/>
       <image xlink:href="inbox/missing.jpg" href="inbox/missing.jpg" width="4" height="3"/>`)
	out := mustEmbed(t, src, dir)
	imgs := images(t, out)
	if len(imgs) != 2 || !isJPEGURI(imgs[0]) || imgs[0].mark != nil {
		t.Fatalf("%+v", imgs)
	}
	if imgs[1].href != nil || markOf(imgs[1]) != "not_found" {
		t.Fatalf("%+v", imgs[1])
	}
	text := string(out)
	if strings.Count(text, "data:image/jpeg;base64,") != 1 {
		t.Fatal("the same photo is not embedded twice")
	}
	if strings.Count(text, "data-am-embed=") != 1 {
		t.Fatal("one tag keeps one mark")
	}
	if !strings.Contains(text, `width="4" height="3"`) {
		t.Fatal("other attributes stay verbatim")
	}
}

func TestSafeRelOnlyAcceptsPlainRelativePaths(t *testing.T) {
	for in, want := range map[string][]string{"inbox/a.jpg": {"inbox", "a.jpg"}, "./inbox/a b.jpg": {"inbox", "a b.jpg"}} {
		got, ok := SafeRel(in)
		if !ok || !equalParts(got, want) {
			t.Fatalf("%q: %v %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "/a.jpg", "../a.jpg", "inbox//a.jpg", "inbox/./a.jpg", "C:/a.jpg", "a:b", "inbox/a.jpg?x=1", "inbox/a.jpg#f", ".hidden/a.jpg", "./", "././a.jpg", "inbox/a\x7f.jpg", "inbox/a\u0085.jpg", "inbox/"} {
		if got, ok := SafeRel(bad); ok {
			t.Fatalf("%q must be refused: %v", bad, got)
		}
	}
}

func TestUnescapeMatchesRust(t *testing.T) {
	cases := map[string]string{
		"a&amp;b":              "a&b",
		"&lt;&gt;&quot;&apos;": `<>"'`,
		"&#x41;&#X42;&#67;":    "ABC",
		"&#x+41;":              "A",
		"&#+65;":               "A",
		"&#xD800;":             "&#xD800;",
		"&#x110000;":           "&#x110000;",
		"&#xZ;":                "&#xZ;",
		"&#;":                  "&#;",
		"&verylongentity;":     "&verylongentity;",
		"&&amp;":               "&&",
		"no entity":            "no entity",
		"&amp":                 "&amp",
		"&#x-41;":              "&#x-41;",
		"&#x2e;&#x2e;/x":       "../x",
	}
	for in, want := range cases {
		if got := unescape(in); got != want {
			t.Fatalf("unescape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPercentDecodeMatchesRust(t *testing.T) {
	ok := map[string]string{"a%2Fb": "a/b", "%e4%b8%ad": "中", "%+5": "\x05", "plain": "plain"}
	for in, want := range ok {
		if got, good := percentDecode(in); !good || got != want {
			t.Fatalf("percentDecode(%q) = %q %v, want %q", in, got, good, want)
		}
	}
	for _, bad := range []string{"%", "%4", "%zz", "%-1", "%ff", "%e4", "%++"} {
		if got, good := percentDecode(bad); good {
			t.Fatalf("percentDecode(%q) must fail: %q", bad, got)
		}
	}
}

func TestADecodedPercentPathStillHasToBeSafe(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/a b.jpg"), jpegOf(t, 20, 10))
	imgs := images(t, mustEmbed(t, svgDoc(`<image href="inbox/a%20b.jpg"/><image href="inbox%2F..%2Fx.jpg"/><image href="%2Fetc%2Fpasswd"/>`), dir))
	if !isJPEGURI(imgs[0]) {
		t.Fatalf("a %%-encoded plain path still embeds: %+v", imgs[0])
	}
	if markOf(imgs[1]) != "not_found" || markOf(imgs[2]) != "not_found" {
		t.Fatalf("%+v %+v", imgs[1], imgs[2])
	}
}

func TestTagScanningIgnoresQuotedAndSkippedSections(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/a.jpg"), jpegOf(t, 20, 10))
	src := svgDoc(`<text title="<image href='inbox/a.jpg'/>">x</text><![CDATA[<image href="inbox/a.jpg"/>]]><?pi <image href="inbox/a.jpg"/> ?><imagex href="inbox/a.jpg"/><image title="a>b" href="inbox/a.jpg"/>`)
	out := mustEmbed(t, src, dir)
	text := string(out)
	if strings.Count(text, "data:image/jpeg;base64,") != 1 {
		t.Fatalf("only the real <image> tag is rewritten:\n%.400s", text)
	}
	for _, keep := range []string{`<text title="<image href='inbox/a.jpg'/>">`, `<![CDATA[<image href="inbox/a.jpg"/>]]>`, `<?pi <image href="inbox/a.jpg"/> ?>`, `<imagex href="inbox/a.jpg"/>`, `<image title="a>b" href="data:image/jpeg`} {
		if !strings.Contains(text, keep) {
			t.Fatalf("missing %q", keep)
		}
	}
	if _, ok := EmbedWith([]byte("<svg><image href=\"inbox/a.jpg\"/>\xff</svg>"), LocalSource{Folder: dir}); ok {
		t.Fatal("non UTF-8 input is left alone")
	}
	if _, ok := Embed([]byte(`<svg><image href="inbox/a.jpg"`), dir); ok {
		t.Fatal("an unterminated tag is left alone")
	}
}

func TestAnHrefOnlyEntityEncodedIsDecoded(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/a.jpg"), jpegOf(t, 20, 10))
	imgs := images(t, mustEmbed(t, svgDoc(`<image href=" inbox&#x2F;a.jpg "/><image href="&#x2e;&#x2e;/x.jpg"/><image href="DATA:image/png;base64,AA"/>`), dir))
	if !isJPEGURI(imgs[0]) || markOf(imgs[1]) != "not_relative" || imgs[2].href == nil || *imgs[2].href != "DATA:image/png;base64,AA" {
		t.Fatalf("%+v", imgs)
	}
}

func TestTheOutputHasATotalCap(t *testing.T) {
	src := &fixedSource{uri: "data:image/jpeg;base64," + strings.Repeat("A", 7*1024*1024)}
	var body strings.Builder
	for i := 0; i < 5; i++ {
		fmt.Fprintf(&body, `<image href="inbox/p%d.jpg"/>`, i)
	}
	imgs := images(t, mustEmbedWith(t, svgDoc(body.String()), src))
	embeddedN := 0
	for _, r := range imgs {
		if isJPEGURI(r) {
			embeddedN++
		} else if markOf(r) != "svg_too_large" {
			t.Fatalf("%+v", r)
		}
	}
	if embeddedN != 3 {
		t.Fatalf("24 MiB holds three 7 MiB photos, got %d", embeddedN)
	}
}

type fixedSource struct {
	uri string
	n   int
}

func (f *fixedSource) Scope() string { return fmt.Sprintf("fixed-%p", f) }

func (f *fixedSource) Stat(parts []string) (PhotoMeta, string) {
	f.n++
	return PhotoMeta{Ino: uint64(f.n), Len: 1}, ""
}

func (f *fixedSource) Read([]string, uint64) ([]byte, string) { return nil, "read_failed" }

func mustEmbedWith(t *testing.T, svg string, src PhotoSource) []byte {
	t.Helper()
	for _, rel := range ReferencedRels([]byte(svg)) {
		meta, _ := src.Stat(rel)
		cachePut(keyOf(src.Scope(), strings.Join(rel, "/"), meta), embedded{uri: src.(*fixedSource).uri})
	}
	src.(*fixedSource).n = 0
	out, ok := EmbedWith([]byte(svg), src)
	if !ok {
		t.Fatal("expected a change")
	}
	return out
}

func TestTheCacheEvictsOldestFirst(t *testing.T) {
	big := embedded{uri: strings.Repeat("x", cacheMax/4)}
	scope := fmt.Sprintf("evict-%p", t)
	for i := 0; i < 5; i++ {
		cachePut(key{scope: scope, rel: fmt.Sprint(i)}, big)
	}
	if _, ok := cacheGet(key{scope: scope, rel: "0"}); ok {
		t.Fatal("the oldest entry must go first")
	}
	if _, ok := cacheGet(key{scope: scope, rel: "4"}); !ok {
		t.Fatal("the newest entry stays")
	}
	cache.mu.Lock()
	over := cache.bytes > cacheMax
	cache.mu.Unlock()
	if over {
		t.Fatal("the cache stays within its budget")
	}
}

func TestLocalSourceReportsTheFileIdentity(t *testing.T) {
	dir := scratch(t)
	write(t, filepath.Join(dir, "inbox/a.jpg"), []byte("12345"))
	meta, why := LocalSource{Folder: dir}.Stat([]string{"inbox", "a.jpg"})
	if why != "" {
		t.Fatal(why)
	}
	fi, err := os.Stat(filepath.Join(dir, "inbox/a.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if meta.Ino != uint64(st.Ino) || meta.Len != 5 || meta.MtimeNS != fi.ModTime().UnixNano() {
		t.Fatalf("%+v", meta)
	}
	if _, why := (LocalSource{Folder: dir}).Read([]string{"inbox", "a.jpg"}, 4); why != "source_too_large" {
		t.Fatalf("a read past the limit: %q", why)
	}
	if _, why := (LocalSource{Folder: dir}).Read([]string{"inbox", "nope.jpg"}, 4); why != "not_found" {
		t.Fatalf("%q", why)
	}
}

func TestTranslucentImagesStayPNG(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if got := toDataURI(buf.Bytes()); !strings.HasPrefix(got.uri, "data:image/png;base64,") {
		t.Fatalf("translucent stays PNG: %.40s %s", got.uri, got.why)
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	buf.Reset()
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if got := toDataURI(buf.Bytes()); !strings.HasPrefix(got.uri, "data:image/jpeg;base64,") {
		t.Fatalf("an opaque PNG becomes JPEG: %.40s %s", got.uri, got.why)
	}
}

func TestResizeDimensionsMatchTheImageCrate(t *testing.T) {
	for _, c := range [][4]int{{3200, 2400, 1600, 1200}, {2400, 3200, 1200, 1600}, {16000, 1, 1600, 1}, {1601, 1601, 1600, 1600}, {1700, 1000, 1600, 941}} {
		w, h := resizeDimensions(c[0], c[1], LongSide, LongSide)
		if w != c[2] || h != c[3] {
			t.Fatalf("%v: got %dx%d", c, w, h)
		}
	}
}
