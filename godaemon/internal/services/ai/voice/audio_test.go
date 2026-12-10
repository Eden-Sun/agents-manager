package voice

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"os"
	"slices"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../../../daemon/tests/fixtures/voice/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func box(kind string, body []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))
	return append(append(out, kind...), body...)
}

func mp4Fixture() []byte {
	return slices.Concat(box("ftyp", []byte("isom\x00\x00\x02\x00")), box("moov", []byte{1, 2, 3}), box("moof", nil), box("mdat", []byte{9, 9}))
}

func container(data []byte) (Format, AudioError) {
	format, _, err := Container(data)
	return format, err
}

func TestVoiceAudioRecognisesBrowserContainers(t *testing.T) {
	for name, want := range map[string]Format{"short.webm": Webm, "short.ogg": Ogg, "too-long.webm": Webm, "too-long.ogg": Ogg, "two-tracks.webm": Webm} {
		if got, err := container(fixture(t, name)); got != want || err != AudioOK {
			t.Fatal(name, got, err)
		}
	}
	if got, err := container(mp4Fixture()); got != Mp4 || err != AudioOK {
		t.Fatal(got, err)
	}
	large := slices.Concat(box("ftyp", []byte("isom")), box("moov", nil), []byte{0, 0, 0, 1}, []byte("mdat"), binary.BigEndian.AppendUint64(nil, 17), []byte{7})
	if got, err := container(large); got != Mp4 || err != AudioOK {
		t.Fatal("64 位元長度的 box", err)
	}
	for name, bad := range map[string][]byte{
		"沒有 moov": slices.Concat(box("ftyp", nil), box("mdat", []byte{1})),
		"空的 mdat": slices.Concat(box("ftyp", nil), box("moov", nil), box("mdat", nil)),
		"兩個 moov": slices.Concat(box("ftyp", nil), box("moov", nil), box("moov", nil), box("mdat", []byte{1})),
		"長度小於檔頭":  append(slices.Concat(box("ftyp", nil), box("moov", nil), box("mdat", []byte{1})), 0, 0, 0, 4, 'f', 'r', 'e', 'e'),
	} {
		if _, err := container(bad); err != AudioInvalid {
			t.Fatal(name, err)
		}
	}
	if Webm.Mime() != "audio/webm" || Mp4.Mime() != "audio/mp4" || Ogg.Mime() != "audio/ogg" || Webm.Filename() != "audio.webm" || Mp4.Filename() != "audio.mp4" || Ogg.Filename() != "audio.ogg" {
		t.Fatal("mime／檔名")
	}
}

func TestVoiceAudioHandlesStreamedWebmClustersAndRejectsATruncatedBlock(t *testing.T) {
	original := fixture(t, "short.webm")
	audio := bytes.Clone(original)
	cluster := bytes.Index(audio, clusterID) + 4
	width := bits.LeadingZeros8(audio[cluster]) + 1
	for i := cluster; i < cluster+width; i++ {
		audio[i] = 0xff
	}
	audio[cluster] = 0xff >> (width - 1)
	streamed := bytes.Clone(audio)
	format, patched, err := Container(audio)
	if format != Webm || err != AudioOK || !bytes.Equal(patched[cluster:cluster+width], original[cluster:cluster+width]) || !bytes.Equal(audio, streamed) {
		t.Fatal("未知長度的 cluster 補回實際長度，且不動到原始位元組", err)
	}
	if _, err := container(audio[:len(audio)-1]); err != AudioInvalid {
		t.Fatal(err)
	}
}

func TestVoiceAudioRejectsSizeAndEmpty(t *testing.T) {
	if _, err := container(make([]byte, MaxAudioBytes+1)); err != AudioTooLarge {
		t.Fatal(err)
	}
	if _, err := container(nil); err != AudioEmpty {
		t.Fatal(err)
	}
}

func TestVoiceAudioRejectsSpoofedAndCorruptContainers(t *testing.T) {
	mp4, ogg := mp4Fixture(), fixture(t, "short.ogg")
	if _, err := container([]byte("audio/webm")); err != AudioUnsupported {
		t.Fatal(err)
	}
	if _, err := container(mp4[:len(mp4)-1]); err != AudioInvalid {
		t.Fatal(err)
	}
	if _, err := container(ogg[:len(ogg)-1]); err != AudioInvalid {
		t.Fatal(err)
	}
	corrupted := bytes.Clone(ogg)
	corrupted[len(corrupted)-1] ^= 1
	if _, err := container(corrupted); err != AudioInvalid {
		t.Fatal(err)
	}
}

func TestVoiceAudioReadsOpusDurationFromPacketFraming(t *testing.T) {
	for _, c := range []struct {
		packet []byte
		want   uint64
		ok     bool
	}{{[]byte{0xf8, 0xff, 0xfe}, 960, true}, {[]byte{0xf9, 0, 0}, 1920, true}, {[]byte{0xfb, 6}, 5760, true}, {[]byte{0xfb, 7}, 0, false}, {[]byte{0xfb, 0}, 0, false}, {[]byte{0xf9, 0}, 0, false}} {
		if got, ok := OpusSamples(c.packet); got != c.want || ok != c.ok {
			t.Fatal(c.packet, got, ok)
		}
	}
}
