package voice

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
	"math/bits"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	if b, ok := fixtures[name]; ok {
		return append([]byte(nil), b...)
	}
	packed, ok := packedFixtures[name]
	if !ok {
		t.Fatal(name)
	}
	z, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(packed)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func validate(b []byte) (Format, error) {
	return ValidateAudio(b)
}

func sniff(b []byte) (Format, error) {
	f, _, err := Sniff(b)
	return f, err
}

func TestAudioAcceptsBrowserContainersWithoutADurationHeader(t *testing.T) {
	for name, want := range map[string]Format{"short.webm": FormatWebm, "fragmented.mp4": FormatMp4, "short.ogg": FormatOgg} {
		if f, err := validate(fixture(t, name)); err != nil || f != want {
			t.Fatal(name, f, err)
		}
	}
	for f, want := range map[Format][2]string{FormatWebm: {"audio/webm", "audio.webm"}, FormatMp4: {"audio/mp4", "audio.mp4"}, FormatOgg: {"audio/ogg", "audio.ogg"}} {
		if f.Mime() != want[0] || f.Filename() != want[1] {
			t.Fatal(f)
		}
	}
}

func TestAudioHandlesStreamedWebmClustersAndRejectsATruncatedBlock(t *testing.T) {
	audio := fixture(t, "short.webm")
	cluster := bytes.Index(audio, []byte("\x1f\x43\xb6\x75")) + 4
	width := bits.LeadingZeros8(audio[cluster]) + 1
	for i := cluster; i < cluster+width; i++ {
		audio[i] = 0xff
	}
	audio[cluster] = 0xff >> (width - 1)
	if f, err := validate(audio); err != nil || f != FormatWebm {
		t.Fatal(f, err)
	}
	_, patched, _ := Sniff(audio)
	if bytes.Equal(patched, audio) || audio[cluster] != 0xff>>(width-1) {
		t.Fatal("unknown-size cluster must be patched into a copy")
	}
	if _, err := validate(audio[:len(audio)-1]); err != AudioInvalid {
		t.Fatal(err)
	}
}

func TestAudioRejectsSizeDurationAndMultipleTracks(t *testing.T) {
	for _, name := range []string{"too-long.webm", "too-long.mp4", "too-long.ogg"} {
		if _, err := validate(fixture(t, name)); err != AudioTooLong {
			t.Fatal(name, err)
		}
	}
	if _, err := validate(fixture(t, "two-tracks.webm")); err != AudioUnsupported {
		t.Fatal(err)
	}
	if _, err := validate(make([]byte, MaxAudioBytes+1)); err != AudioTooLarge {
		t.Fatal(err)
	}
	if _, err := validate(nil); err != AudioEmpty {
		t.Fatal(err)
	}
	if _, err := sniff(append([]byte("OggS"), make([]byte, MaxAudioBytes-4)...)); err == AudioTooLarge {
		t.Fatal("exactly the limit is not too large")
	}
}

func TestAudioRejectsSpoofedAndCorruptContainers(t *testing.T) {
	if _, err := validate([]byte("audio/webm")); err != AudioUnsupported {
		t.Fatal(err)
	}
	mp4 := fixture(t, "fragmented.mp4")
	if _, err := validate(mp4[:len(mp4)-1]); err != AudioInvalid {
		t.Fatal(err)
	}
	ogg := fixture(t, "short.ogg")
	if _, err := validate(ogg[:len(ogg)-1]); err != AudioInvalid {
		t.Fatal(err)
	}
	corrupted := append([]byte(nil), ogg...)
	corrupted[len(corrupted)-1] ^= 1
	if _, err := validate(corrupted); err != AudioInvalid {
		t.Fatal(err)
	}
}

func TestOggPageChecks(t *testing.T) {
	ogg := fixture(t, "short.ogg")
	if err := ValidateOggPages(ogg); err != nil {
		t.Fatal(err)
	}
	if err := ValidateOggPages(append(append([]byte(nil), ogg...), ogg...)); err == nil {
		t.Fatal("data after the last page")
	}
	bad := append([]byte(nil), ogg...)
	bad[5] |= 8
	if err := ValidateOggPages(bad); err != AudioInvalid {
		t.Fatal("unknown flag", err)
	}
	bad = append([]byte(nil), ogg...)
	bad[5] &^= 2
	if err := ValidateOggPages(bad); err != AudioInvalid {
		t.Fatal("first page without BOS", err)
	}
	bad = append([]byte(nil), ogg...)
	bad[18] = 1
	if err := ValidateOggPages(bad); err != AudioInvalid {
		t.Fatal("sequence", err)
	}
	if err := ValidateOggPages(nil); err != AudioInvalid {
		t.Fatal("empty")
	}
	if err := ValidateOggPages(ogg[:26]); err != AudioInvalid {
		t.Fatal("short header")
	}
}

func box(kind string, payload []byte) []byte {
	n := 8 + len(payload)
	return append([]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n), kind[0], kind[1], kind[2], kind[3]}, payload...)
}

func TestMp4BoxChecks(t *testing.T) {
	ftyp := box("ftyp", []byte("M4A "))
	ok := append(append(append([]byte(nil), ftyp...), box("moov", nil)...), box("mdat", []byte{1})...)
	if err := ValidateMp4Boxes(ok); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{
		"no moov":    append(append([]byte(nil), ftyp...), box("mdat", []byte{1})...),
		"empty mdat": append(append(append([]byte(nil), ftyp...), box("moov", nil)...), box("mdat", nil)...),
		"two moov":   append(append(append(append([]byte(nil), ftyp...), box("moov", nil)...), box("moov", nil)...), box("mdat", []byte{1})...),
		"short":      append(append([]byte(nil), ok...), 0, 0, 0),
		"size<8":     append(append([]byte(nil), ok...), 0, 0, 0, 4, 'f', 'r', 'e', 'e'),
	} {
		if err := ValidateMp4Boxes(b); err != AudioInvalid {
			t.Fatal(name, err)
		}
	}
	tail := append(append(append([]byte(nil), ftyp...), box("moov", nil)...), 0, 0, 0, 0, 'm', 'd', 'a', 't', 9)
	if err := ValidateMp4Boxes(tail); err != nil {
		t.Fatal("size 0 runs to the end", err)
	}
	large := append(append(append([]byte(nil), ftyp...), box("moov", nil)...), 0, 0, 0, 1, 'm', 'd', 'a', 't', 0, 0, 0, 0, 0, 0, 0, 17, 9)
	if err := ValidateMp4Boxes(large); err != nil {
		t.Fatal("64-bit size", err)
	}
	large[len(large)-2] = 15
	if err := ValidateMp4Boxes(large); err != AudioInvalid {
		t.Fatal("64-bit size below its header", err)
	}
}

func TestAudioReadsOpusDurationFromPacketFraming(t *testing.T) {
	cases := []struct {
		p    []byte
		n    uint64
		want bool
	}{
		{[]byte{0xf8, 0xff, 0xfe}, 960, true},
		{[]byte{0xf9, 0, 0}, 1920, true},
		{[]byte{0xfb, 6}, 5760, true},
		{[]byte{0xfb, 7}, 0, false},
		{[]byte{0xfb, 0}, 0, false},
		{[]byte{0xf9, 0}, 0, false},
		{nil, 0, false},
		{[]byte{0x00}, 480, true},
		{[]byte{0x60}, 480, true},
		{[]byte{0x80}, 120, true},
		{[]byte{0xfa, 1, 9, 9}, 1920, true},
		{[]byte{0xfa, 3, 9}, 0, false},
		{[]byte{0xfb, 0x42, 1, 9}, 1920, true},
		{[]byte{0xfb, 0x42, 2, 9}, 0, false},
		{[]byte{0xfb, 0x82, 1, 9, 9}, 1920, true},
		{[]byte{0xfb, 0x82}, 0, false},
		{[]byte{0xfb, 0x42, 255, 0}, 0, false},
	}
	for _, c := range cases {
		n, ok := OpusSamples(c.p)
		if ok != c.want || n != c.n {
			t.Fatalf("% x: %d %v", c.p, n, ok)
		}
	}
	if _, ok := OpusSamples(append([]byte{0xf8}, make([]byte, 1276)...)); ok {
		t.Fatal("code 0 over 1275")
	}
	if _, ok := OpusSamples(append([]byte{0xf8}, make([]byte, 1275)...)); !ok {
		t.Fatal("code 0 at 1275")
	}
	if _, ok := OpusSamples(append([]byte{0xf9}, make([]byte, 3)...)); ok {
		t.Fatal("code 1 odd")
	}
	if n, ok := OpusSamples([]byte{0xfa, 252, 1}); ok || n != 0 {
		t.Fatal("two-byte length longer than payload")
	}
}

func refreshCRC(page []byte) {
	page[22], page[23], page[24], page[25] = 0, 0, 0, 0
	crc := oggCRC(0, page)
	page[22], page[23], page[24], page[25] = byte(crc), byte(crc>>8), byte(crc>>16), byte(crc>>24)
}

func firstPageLen(b []byte) int {
	n := 27 + int(b[26])
	for _, s := range b[27 : 27+int(b[26])] {
		n += int(s)
	}
	return n
}

func TestOggHeaderGuardsWithValidChecksums(t *testing.T) {
	ogg := fixture(t, "short.ogg")
	n := firstPageLen(ogg)
	edit := func(f func(b []byte)) []byte {
		b := append([]byte(nil), ogg...)
		f(b)
		refreshCRC(b[:n])
		return b
	}
	if err := ValidateOggPages(edit(func([]byte) {})); err != nil {
		t.Fatal("refreshing an intact page must keep it valid", err)
	}
	for name, b := range map[string][]byte{
		"unknown flag":       edit(func(b []byte) { b[5] |= 8 }),
		"first page not BOS": edit(func(b []byte) { b[5] &^= 2 }),
		"sequence":           edit(func(b []byte) { b[18] = 1 }),
	} {
		if err := ValidateOggPages(b); err != AudioInvalid {
			t.Fatal(name, err)
		}
	}
	second := append([]byte(nil), ogg...)
	m := n + firstPageLen(second[n:])
	second[n+5] |= 2
	refreshCRC(second[n:m])
	if err := ValidateOggPages(second); err != AudioUnsupported {
		t.Fatal("a second BOS is another stream", err)
	}
	serial := append([]byte(nil), ogg...)
	serial[n+14] ^= 1
	refreshCRC(serial[n:m])
	if err := ValidateOggPages(serial); err != AudioUnsupported {
		t.Fatal("another serial", err)
	}
}

func TestMp4BoxSmallerThanItsHeader(t *testing.T) {
	ok := append(append(append([]byte(nil), box("ftyp", []byte("M4A "))...), box("moov", nil)...), box("mdat", []byte{1})...)
	tail := append(append([]byte(nil), ok...), 0, 0, 0, 1, 'f', 'r', 'e', 'e', 0, 0, 0, 0, 0, 0, 0, 8)
	if err := ValidateMp4Boxes(tail); err != AudioInvalid {
		t.Fatal(err)
	}
}

func TestWebmGuards(t *testing.T) {
	webm := fixture(t, "short.webm")
	doctype := append([]byte(nil), webm...)
	i := bytes.Index(doctype, []byte("\x42\x82"))
	doctype[i+1] = 0x87
	if _, err := sniff(doctype); err != AudioInvalid {
		t.Fatal("no DocType", err)
	}
	seg := append([]byte(nil), webm...)
	at := bytes.Index(seg, []byte("\x18\x53\x80\x67")) + 4
	width := bits.LeadingZeros8(seg[at]) + 1
	for k := at; k < at+width; k++ {
		seg[k] = 0xff
	}
	seg[at] = 0xff >> (width - 1)
	if _, err := sniff(seg); err != nil {
		t.Fatal("unknown-size segment is patched", err)
	}
	if _, err := sniff(seg[:len(seg)-1]); err != AudioInvalid {
		t.Fatal("a known-size element overrunning the segment", err)
	}
	sized := append([]byte(nil), webm...)
	sized[at+width-1]++
	if _, err := sniff(sized); err != AudioInvalid {
		t.Fatal("segment size must match the payload", err)
	}
}

func TestOpusFramingBoundaries(t *testing.T) {
	pad := append([]byte{0xfb, 0x41, 255, 1}, make([]byte, 255)...)
	if n, ok := OpusSamples(pad); !ok || n != 960 {
		t.Fatal("255 means 254 more padding bytes", n, ok)
	}
	if _, ok := OpusSamples(pad[:len(pad)-1]); ok {
		t.Fatal("padding longer than the packet")
	}
	vbr := append([]byte{0xfb, 0x82, 1}, make([]byte, 1+1276)...)
	if _, ok := OpusSamples(vbr); ok {
		t.Fatal("VBR last frame over 1275")
	}
	if _, ok := OpusSamples(append([]byte{0xfb, 0x82, 1}, make([]byte, 1+1275)...)); !ok {
		t.Fatal("VBR last frame at 1275")
	}
	if _, ok := OpusSamples([]byte{0xfb, 0x02, 1, 2, 3}); ok {
		t.Fatal("CBR bytes not divisible by the count")
	}
	if _, ok := OpusSamples(append([]byte{0xfa, 252, 1}, make([]byte, 255)...)); ok {
		t.Fatal("two-byte length 252+4*1=256 exceeds 255 bytes")
	}
	if n, ok := OpusSamples(append([]byte{0xfa, 252, 1}, make([]byte, 256)...)); !ok || n != 1920 {
		t.Fatal("two-byte length 256", n, ok)
	}
}
