package voice

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func u32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func desc(tag byte, body []byte) []byte {
	return cat([]byte{tag, byte(len(body))}, body)
}

type mp4Spec struct {
	tracks    int
	kind      string
	oti       byte
	asc       []byte
	timescale uint32
	tkhdV1    bool
	mdhdV1    bool
	sizes     []uint32
	deltas    []uint32
	perChunk  uint32
	mdatExtra int
	badOffset bool
	mvex      []byte
	tags      [3]byte
	tkhdShort bool
}

func defaultMp4() mp4Spec {
	return mp4Spec{tags: [3]byte{3, 4, 5}, tracks: 1, kind: "mp4a", oti: 0x40, asc: []byte{0x11, 0x88}, timescale: 48000, sizes: []uint32{4, 4, 4}, deltas: []uint32{1024, 1024, 1024}, perChunk: 3}
}

func buildMp4(s mp4Spec) []byte {
	build := func(mdatAt uint32) []byte {
		esds := cat(u32(0), desc(s.tags[0], cat([]byte{0, 1, 0}, desc(s.tags[1], cat([]byte{s.oti, 0x15, 0, 0, 0}, u32(0), u32(0), desc(s.tags[2], s.asc))))))
		entry := box(s.kind, cat(make([]byte, 6), []byte{0, 1}, make([]byte, 8), []byte{0, 1, 0, 16, 0, 0, 0, 0}, u32(s.timescale<<16), box("esds", esds)))
		stsd := box("stsd", cat(u32(0), u32(1), entry))
		var stts []byte
		for _, d := range s.deltas {
			stts = append(stts, cat(u32(1), u32(d))...)
		}
		var sz []byte
		var total uint32
		for _, v := range s.sizes {
			sz = append(sz, u32(v)...)
			total += v
		}
		chunks := (uint32(len(s.sizes)) + s.perChunk - 1) / s.perChunk
		var stco []byte
		off := mdatAt
		if s.badOffset {
			off += 1 << 20
		}
		for c := uint32(0); c < chunks; c++ {
			stco = append(stco, u32(off)...)
			off += s.perChunk * 4
		}
		stbl := box("stbl", cat(stsd,
			box("stts", cat(u32(0), u32(uint32(len(s.deltas))), stts)),
			box("stsz", cat(u32(0), u32(0), u32(uint32(len(s.sizes))), sz)),
			box("stsc", cat(u32(0), u32(1), u32(1), u32(s.perChunk), u32(1))),
			box("stco", cat(u32(0), u32(chunks), stco))))
		var tkhd, mdhd []byte
		if s.tkhdV1 {
			tkhd = cat([]byte{1, 0, 0, 0}, make([]byte, 16), u32(1), make([]byte, 60))
		} else {
			tkhd = cat(u32(0), make([]byte, 8), u32(1), make([]byte, 64))
		}
		if s.tkhdShort {
			tkhd = tkhd[:8]
		}
		if s.mdhdV1 {
			mdhd = cat([]byte{1, 0, 0, 0}, make([]byte, 16), u32(s.timescale), make([]byte, 12))
		} else {
			mdhd = cat(u32(0), make([]byte, 8), u32(s.timescale), make([]byte, 8))
		}
		var traks []byte
		for i := 0; i < s.tracks; i++ {
			traks = append(traks, box("trak", cat(box("tkhd", tkhd), box("mdia", cat(box("mdhd", mdhd), box("minf", stbl)))))...)
		}
		ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00"))
		moov := box("moov", cat(traks, s.mvex))
		payload := make([]byte, int(total)+s.mdatExtra)
		for i := range payload {
			payload[i] = 0x21
		}
		return cat(ftyp, moov, box("mdat", payload))
	}
	return build(uint32(indexMdat(build(0)) + 8))
}

func indexMdat(b []byte) int {
	off := 0
	for off+8 <= len(b) {
		size := int(binary.BigEndian.Uint32(b[off:]))
		if string(b[off+4:off+8]) == "mdat" {
			return off
		}
		off += size
	}
	return -1
}

func TestNonFragmentedMp4UsesTheSampleTables(t *testing.T) {
	if f, err := ValidateAudio(buildMp4(defaultMp4())); err != nil || f != FormatMp4 {
		t.Fatal(f, err)
	}
	s := defaultMp4()
	s.badOffset = true
	if _, err := ValidateAudio(buildMp4(s)); err != AudioInvalid {
		t.Fatal("sample outside the file", err)
	}
	s = defaultMp4()
	s.tkhdV1, s.mdhdV1 = true, true
	if _, err := ValidateAudio(buildMp4(s)); err != nil {
		t.Fatal("version 1 headers", err)
	}
	s = defaultMp4()
	s.sizes = []uint32{4, 0, 4}
	if _, err := ValidateAudio(buildMp4(s)); err != AudioInvalid {
		t.Fatal("an empty AAC sample cannot be decoded", err)
	}
	s = defaultMp4()
	s.sizes, s.deltas, s.perChunk = []uint32{4, 4, 4, 4}, []uint32{1024, 1024, 1024, 1024}, 2
	if _, err := ValidateAudio(buildMp4(s)); err != nil {
		t.Fatal("two chunks", err)
	}
}

func TestMp4TrackAndCodecChecks(t *testing.T) {
	cases := []struct {
		edit func(*mp4Spec)
		want error
	}{
		{func(s *mp4Spec) { s.tracks = 2 }, AudioUnsupported},
		{func(s *mp4Spec) { s.kind = "avc1" }, AudioUnsupported},
		{func(s *mp4Spec) { s.oti = 0x6b }, AudioUnsupported},
		{func(s *mp4Spec) { s.oti = 0x67 }, nil},
		{func(s *mp4Spec) { s.asc = []byte{0x29, 0x88} }, AudioUnsupported},
		{func(s *mp4Spec) { s.asc = []byte{0x08, 0x88} }, AudioUnsupported},
		{func(s *mp4Spec) { s.asc = []byte{0x17, 0x80} }, AudioUnsupported},
		{func(s *mp4Spec) { s.asc = []byte{0x17, 0x80, 0x5d, 0xc0, 0x08} }, nil},
		{func(s *mp4Spec) { s.asc = []byte{0x11} }, AudioUnsupported},
		{func(s *mp4Spec) { s.timescale = 0 }, AudioDurationUnverified},
		{func(s *mp4Spec) { s.asc = []byte{0x17, 0x80, 0x00, 0x00, 0x08} }, AudioDurationUnverified},
		{func(s *mp4Spec) { s.asc = []byte{0xf8, 0x00, 0x00} }, AudioUnsupported},
		{func(s *mp4Spec) { s.tags[0] = 9 }, AudioUnsupported},
		{func(s *mp4Spec) { s.tags[1] = 9 }, AudioUnsupported},
		{func(s *mp4Spec) { s.tags[2] = 9 }, AudioUnsupported},
		{func(s *mp4Spec) { s.tracks = 0 }, AudioUnsupported},
		{func(s *mp4Spec) { s.tkhdShort = true }, AudioInvalid},
		{func(s *mp4Spec) { s.mdatExtra = -4 }, AudioInvalid},
	}
	for i, c := range cases {
		s := defaultMp4()
		c.edit(&s)
		if _, err := ValidateAudio(buildMp4(s)); err != c.want {
			t.Fatal(i, err)
		}
	}
}

func TestAacFrameLengthAndRateComeFromTheConfig(t *testing.T) {
	if frames, rate, channels, ok := parseASC([]byte{0x11, 0x88}); !ok || frames != 1024 || rate != 48000 || channels != 1 {
		t.Fatal(frames, rate, channels, ok)
	}
	if frames, rate, _, ok := parseASC([]byte{0x11, 0x8c}); !ok || frames != 960 || rate != 48000 {
		t.Fatal(frames, rate, ok)
	}
	if frames, rate, _, ok := parseASC([]byte{0x12, 0x08}); !ok || frames != 1024 || rate != 44100 {
		t.Fatal(frames, rate, ok)
	}
	if _, rate, _, ok := parseASC([]byte{0x17, 0x80, 0x5d, 0xc0, 0x08}); !ok || rate != 48000 {
		t.Fatal(rate, ok)
	}
	if _, _, _, ok := parseASC([]byte{0x16, 0x88}); ok {
		t.Fatal("reserved rate index 13")
	}
	if _, _, _, ok := parseASC([]byte{0xf8, 0x00, 0x00}); ok {
		t.Fatal("escaped object type 32 is not AAC-LC")
	}
	s := defaultMp4()
	s.asc = []byte{0x11, 0x8c}
	s.sizes = make([]uint32, 3001)
	s.deltas = make([]uint32, 3001)
	for i := range s.sizes {
		s.sizes[i], s.deltas[i] = 1, 960
	}
	s.perChunk = 3001
	if _, err := ValidateAudio(buildMp4(s)); err != AudioTooLong {
		t.Fatal("3001×960 samples at 48 kHz exceed 60 s", err)
	}
	s.sizes, s.deltas = s.sizes[:3000], s.deltas[:3000]
	if _, err := ValidateAudio(buildMp4(s)); err != nil {
		t.Fatal("exactly 60 s is allowed", err)
	}
}

func TestMp4SpanAloneCanBeTooLong(t *testing.T) {
	s := defaultMp4()
	s.deltas = []uint32{48000 * 31, 48000 * 31, 1024}
	if _, err := ValidateAudio(buildMp4(s)); err != AudioTooLong {
		t.Fatal(err)
	}
}

func TestMp4SampleCountAloneCanBeTooLong(t *testing.T) {
	s := defaultMp4()
	n := 60*48000/1024 + 1
	s.sizes, s.deltas, s.perChunk = make([]uint32, n), make([]uint32, n), uint32(n)
	for i := range s.sizes {
		s.sizes[i], s.deltas[i] = 1, 1
	}
	if _, err := ValidateAudio(buildMp4(s)); err != AudioTooLong {
		t.Fatal(err)
	}
}

func TestMp4BoxSizes(t *testing.T) {
	b := buildMp4(defaultMp4())
	at := indexMdat(b)
	open := append([]byte(nil), b...)
	copy(open[at:], u32(0))
	if _, err := ValidateAudio(open); err != nil {
		t.Fatal("a zero-size last box runs to the end of the file", err)
	}
	moov := bytes.Index(b, []byte("moov")) - 4
	tiny := cat(b[:moov], box("moov", cat(u32(4), []byte("free"))), b[at:])
	if _, err := ValidateAudio(tiny); err != AudioInvalid {
		t.Fatal("a child smaller than its header", err)
	}
	large := cat(b[:moov], box("moov", cat(u32(1), []byte("free"), binary.BigEndian.AppendUint64(nil, 8))), b[at:])
	if _, err := ValidateAudio(large); err != AudioInvalid {
		t.Fatal("a 64-bit size smaller than its header", err)
	}
}

func TestMp4StopsCollectingPastThePacketLimit(t *testing.T) {
	b := fragmented(1, 1, make([]byte, MaxAACPackets+5), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0x01, count: MaxAACPackets + 5, pre: u32(uint32(at))}}
	}, func(s *mp4Spec) { s.asc = []byte{0x17, 0xfa, 0x12, 0x00, 0x08} })
	_, patched, _ := Sniff(b)
	d, err := demuxMp4(patched)
	if err != nil || len(d.packets) != MaxAACPackets || d.tail != AudioDurationUnverified {
		t.Fatal(err, len(d.packets))
	}
	if _, err := ValidateAudio(b); err != AudioDurationUnverified {
		t.Fatal(err)
	}
}

func TestMp4PacketLimitIsUnverified(t *testing.T) {
	s := defaultMp4()
	s.asc = []byte{0x17, 0xfa, 0x12, 0x00, 0x08}
	s.timescale = 1
	n := MaxAACPackets + 1
	s.sizes, s.deltas = make([]uint32, n), make([]uint32, n)
	for i := range s.sizes {
		s.sizes[i] = 1
	}
	s.perChunk = uint32(n)
	if d, err := demuxMp4(buildMp4(s)); err != AudioDurationUnverified || len(d.packets) != 0 {
		t.Fatal(err, len(d.packets))
	}
	if _, err := ValidateAudio(buildMp4(s)); err != AudioDurationUnverified {
		t.Fatal(err)
	}
	s.sizes, s.deltas = s.sizes[:MaxAACPackets], s.deltas[:MaxAACPackets]
	s.perChunk = MaxAACPackets
	if _, err := ValidateAudio(buildMp4(s)); err == AudioDurationUnverified {
		t.Fatal("exactly the limit is counted")
	}
}

func el(id string, parts ...[]byte) []byte {
	body := cat(parts...)
	size := binary.BigEndian.AppendUint64(nil, uint64(len(body)))
	size[0] = 0x01
	return cat([]byte(id), size, body)
}

func uintEl(id string, v uint64) []byte {
	return el(id, binary.BigEndian.AppendUint64(nil, v))
}

type webmTrack struct {
	number uint64
	kind   uint64
	codec  string
	defDur uint64
}

func opusTrack(n uint64) webmTrack { return webmTrack{number: n, kind: 2, codec: "A_OPUS"} }

func block(track byte, rel int16, flags byte, frames ...[]byte) []byte {
	return cat([]byte{0x80 | track}, binary.BigEndian.AppendUint16(nil, uint16(rel)), []byte{flags}, cat(frames...))
}

func buildWebm(scale uint64, tracks []webmTrack, clusters ...[]byte) []byte {
	header := el("\x1a\x45\xdf\xa3", el("\x42\x82", []byte("webm")))
	var entries []byte
	for _, t := range tracks {
		fields := cat(uintEl(idTrackNumber, t.number), uintEl(idTrackType, t.kind), el(idCodecID, []byte(t.codec)))
		if t.defDur != 0 {
			fields = cat(fields, uintEl(idDefaultDuration, t.defDur))
		}
		entries = append(entries, el(idTrackEntry, fields)...)
	}
	body := cat(el(idInfo, uintEl(idTimestampScale, scale)), el(idTracks, entries))
	for _, c := range clusters {
		body = append(body, c...)
	}
	return cat(header, el(idSegment, body))
}

func cluster(ts uint64, blocks ...[]byte) []byte {
	return el(idCluster, uintEl(idTimestamp, ts), cat(blocks...))
}

func simple(b []byte) []byte { return el(idSimpleBlock, b) }

func group(b []byte, dur uint64) []byte {
	return el(idBlockGroup, el(idBlock, b), uintEl(idBlockDuration, dur))
}

var opus20ms = []byte{0xf8, 0xff}

func TestWebmBuilderBaseline(t *testing.T) {
	w := buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(0, simple(block(1, 0, 0x80, opus20ms)), group(block(1, 20, 0, opus20ms), 20)))
	if f, err := ValidateAudio(w); err != nil || f != FormatWebm {
		t.Fatal(f, err)
	}
}

func TestWebmTrackChecks(t *testing.T) {
	one := cluster(0, simple(block(1, 0, 0x80, opus20ms)))
	for name, c := range map[string]struct {
		w    []byte
		want error
	}{
		"video track":     {buildWebm(1_000_000, []webmTrack{{number: 1, kind: 1, codec: "A_OPUS"}}, one), AudioUnsupported},
		"vorbis":          {buildWebm(1_000_000, []webmTrack{{number: 1, kind: 2, codec: "A_VORBIS"}}, one), AudioUnsupported},
		"two tracks":      {buildWebm(1_000_000, []webmTrack{opusTrack(1), opusTrack(2)}, one), AudioUnsupported},
		"block of track2": {buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(0, simple(block(2, 0, 0x80, opus20ms)))), AudioUnsupported},
		"no blocks":       {buildWebm(1_000_000, []webmTrack{opusTrack(1)}), AudioEmpty},
		"bad opus packet": {buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(0, simple(block(1, 0, 0x80)))), AudioInvalid},
		"zero scale":      {buildWebm(0, []webmTrack{opusTrack(1)}, one), AudioDurationUnverified},
		"huge timestamp":  {buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(1<<63, simple(block(1, 0, 0x80, opus20ms)))), AudioInvalid},
		"no flags byte":   {buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(0, simple([]byte{0x81, 0, 0}))), AudioInvalid},
	} {
		if _, err := ValidateAudio(c.w); err != c.want {
			t.Fatal(name, err)
		}
	}
	if _, err := demuxWebm(el("\x1a\x45\xdf\xa3", el("\x42\x82", []byte("webm")))); err != AudioInvalid {
		t.Fatal("header without a Segment", err)
	}
	noTracks := cat(el("\x1a\x45\xdf\xa3", el("\x42\x82", []byte("webm"))), el(idSegment, el(idInfo, uintEl(idTimestampScale, 1_000_000)), one))
	if _, err := ValidateAudio(noTracks); err != AudioInvalid {
		t.Fatal("no Tracks", err)
	}
	broken := buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(0, simple([]byte{0x81, 0})))
	if _, err := ValidateAudio(broken); err != AudioInvalid {
		t.Fatal("short block header", err)
	}
	nogroup := buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(0, el(idBlockGroup, uintEl(idBlockDuration, 20))))
	if _, err := ValidateAudio(nogroup); err != AudioInvalid {
		t.Fatal("BlockGroup without Block", err)
	}
}

func TestWebmSpanUsesScaleRelativeTimesAndDurations(t *testing.T) {
	two := func(scale, ts uint64, rel int16, dur uint64) []byte {
		return buildWebm(scale, []webmTrack{opusTrack(1)}, cluster(ts, simple(block(1, rel, 0x80, opus20ms)), group(block(1, 0, 0, opus20ms), dur)))
	}
	if _, err := ValidateAudio(two(1_000_000, 0, 0, 60_000)); err != nil {
		t.Fatal("exactly 60 s", err)
	}
	if _, err := ValidateAudio(two(1_000_000, 0, 0, 60_001)); err != AudioTooLong {
		t.Fatal("BlockDuration counts", err)
	}
	if _, err := ValidateAudio(two(1_000_000_000, 0, 0, 61)); err != AudioTooLong {
		t.Fatal("TimestampScale counts", err)
	}
	if _, err := ValidateAudio(two(1_000_000, 30_000, -30_000, 30_001)); err != AudioTooLong {
		t.Fatal("a negative relative time is earlier, not later", err)
	}
	far := buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(0, simple(block(1, 0, 0x80, opus20ms))), cluster(70_000, simple(block(1, 0, 0x80, opus20ms))))
	if _, err := ValidateAudio(far); err != AudioTooLong {
		t.Fatal("cluster timestamps", err)
	}
	def := []webmTrack{{number: 1, kind: 2, codec: "A_OPUS", defDur: 61_000_000_000}}
	if _, err := ValidateAudio(buildWebm(1_000_000, def, cluster(0, simple(block(1, 0, 0x80, opus20ms))))); err != AudioTooLong {
		t.Fatal("DefaultDuration in nanoseconds", err)
	}
}

func TestWebmLacing(t *testing.T) {
	cases := []struct {
		name  string
		flags byte
		lace  []byte
		want  error
		n     int
	}{
		{"xiph", 0x82, cat([]byte{2, 2, 2}, opus20ms, opus20ms, opus20ms), nil, 3},
		{"xiph 255", 0x82, cat([]byte{1, 255, 1}, []byte{0xf8}, make([]byte, 255), opus20ms), nil, 2},
		{"xiph 254", 0x82, cat([]byte{1, 254}, []byte{0xf8}, make([]byte, 253), opus20ms), nil, 2},
		{"xiph short", 0x82, []byte{1, 255}, AudioInvalid, 0},
		{"fixed", 0x84, cat([]byte{1}, opus20ms, opus20ms), nil, 2},
		{"fixed uneven", 0x84, cat([]byte{1}, opus20ms, []byte{0xf9, 0, 0}), AudioInvalid, 0},
		{"ebml single", 0x86, cat([]byte{0}, opus20ms), nil, 1},
		{"ebml", 0x86, cat([]byte{2, 0x82, 0xbf}, opus20ms, opus20ms, opus20ms), nil, 3},
		{"ebml delta", 0x86, cat([]byte{2, 0x82, 0xc0}, opus20ms, []byte{0xf8, 0, 0}, opus20ms), nil, 3},
		{"ebml negative", 0x86, cat([]byte{2, 0x82, 0x80}, opus20ms, opus20ms), AudioInvalid, 0},
		{"lace overrun", 0x82, cat([]byte{1, 3}, opus20ms), AudioInvalid, 0},
		{"lace empty", 0x82, nil, AudioInvalid, 0},
	}
	for _, c := range cases {
		w := buildWebm(1_000_000, []webmTrack{opusTrack(1)}, cluster(0, simple(cat([]byte{0x81, 0, 0, c.flags}, c.lace))))
		_, err := ValidateAudio(w)
		if err != c.want {
			t.Fatal(c.name, err)
		}
		if c.want == nil {
			_, patched, _ := Sniff(w)
			d, _ := demuxWebm(patched)
			if len(d.packets) != c.n {
				t.Fatal(c.name, len(d.packets))
			}
		}
	}
}

func oggStream(packets ...[]byte) []byte {
	var out []byte
	for i, p := range packets {
		var table []byte
		n := len(p)
		for n >= 255 {
			table = append(table, 255)
			n -= 255
		}
		table = append(table, byte(n))
		flags := byte(0)
		if i == 0 {
			flags |= 2
		}
		if i == len(packets)-1 {
			flags |= 4
		}
		page := cat([]byte("OggS\x00"), []byte{flags}, make([]byte, 8), []byte{7, 0, 0, 0}, binary.LittleEndian.AppendUint32(nil, uint32(i)), make([]byte, 4), []byte{byte(len(table))}, table, p)
		refreshCRC(page)
		out = append(out, page...)
	}
	return out
}

var opusHead = cat([]byte("OpusHead"), []byte{1, 1, 0x38, 1, 0x80, 0xbb, 0, 0, 0, 0, 0})

func TestOggWithoutACompletePacket(t *testing.T) {
	for _, table := range [][]byte{{}, {255}} {
		page := cat([]byte("OggS\x00\x06"), make([]byte, 8), []byte{7, 0, 0, 0}, make([]byte, 8), []byte{byte(len(table))}, table, make([]byte, len(table)*255))
		refreshCRC(page)
		if _, err := ValidateAudio(page); err != AudioInvalid {
			t.Fatal(table, err)
		}
	}
}

func TestOggDemuxer(t *testing.T) {
	tags := []byte("OpusTags\x00\x00\x00\x00\x00\x00\x00\x00")
	if f, err := ValidateAudio(oggStream(opusHead, tags, opus20ms)); err != nil || f != FormatOgg {
		t.Fatal(f, err)
	}
	if _, err := ValidateAudio(oggStream(opusHead, opus20ms)); err != nil {
		t.Fatal("OpusTags is optional", err)
	}
	if _, err := ValidateAudio(oggStream(opusHead, tags)); err != AudioEmpty {
		t.Fatal("headers only", err)
	}
	if _, err := ValidateAudio(oggStream([]byte("\x01vorbis-header-xxxxxxxx"), opus20ms)); err != AudioUnsupported {
		t.Fatal("not Opus", err)
	}
	if _, err := ValidateAudio(oggStream(opusHead[:18], opus20ms)); err != AudioInvalid {
		t.Fatal("short OpusHead", err)
	}
	if _, err := ValidateAudio(oggStream(opusHead, tags, []byte{0xf9, 0})); err != AudioInvalid {
		t.Fatal("bad Opus framing", err)
	}
	long := cat([]byte{0xf8}, make([]byte, 600))
	d, err := demuxOgg(oggStream(opusHead, long, opus20ms))
	if err != nil || len(d.packets) != 2 || len(d.packets[0].data) != 601 || d.packets[1].pts != 960 {
		t.Fatal("a packet spanning 255-byte segments", err, len(d.packets))
	}
	exact := cat([]byte{0xf8}, make([]byte, 254))
	d, _ = demuxOgg(oggStream(opusHead, exact, opus20ms))
	if len(d.packets) != 2 || len(d.packets[0].data) != 255 {
		t.Fatal("a 255-byte packet ends with a zero segment", len(d.packets))
	}
	n := 60*OpusRate/960 + 1
	packets := [][]byte{opusHead}
	for range n {
		packets = append(packets, opus20ms)
	}
	if _, err := ValidateAudio(oggStream(packets...)); err != AudioTooLong {
		t.Fatal(err)
	}
	if _, err := ValidateAudio(oggStream(packets[:len(packets)-1]...)); err != nil {
		t.Fatal("exactly 60 s", err)
	}
}

func TestOpusShortestPacketsReachSixtySecondsBeforeThePacketLimit(t *testing.T) {
	tiny := []byte{0x80, 0}
	packets := [][]byte{opusHead}
	for range MaxAudioSeconds * OpusRate / 120 {
		packets = append(packets, tiny)
	}
	if len(packets)-1 >= MaxPackets {
		t.Fatal("the packet limit must stay above the shortest 60 s stream")
	}
	if _, err := ValidateAudio(oggStream(packets...)); err != nil {
		t.Fatal("exactly 60 s of 2.5 ms packets", err)
	}
	if _, err := ValidateAudio(oggStream(append(packets, tiny)...)); err != AudioTooLong {
		t.Fatal(err)
	}
}

type traf struct {
	tfhdFlags uint32
	tfhd      []byte
	tfdt      []byte
	trunFlags uint32
	count     uint32
	pre       []byte
	samples   []byte
	noTfhd    bool
}

func trex(dur, size uint32) []byte {
	return box("mvex", box("trex", cat(u32(0), u32(1), u32(1), u32(dur), u32(size), u32(0))))
}

func fragmented(trexDur, trexSize uint32, payload []byte, build func(moofAt, dataAt int) []traf, edits ...func(*mp4Spec)) []byte {
	s := defaultMp4()
	for _, e := range edits {
		e(&s)
	}
	s.sizes, s.deltas = nil, nil
	s.mvex = trex(trexDur, trexSize)
	head := buildMp4(s)
	moof := func(dataAt int) []byte {
		var body []byte
		for _, t := range build(len(head), dataAt) {
			var kids []byte
			if !t.noTfhd {
				kids = box("tfhd", cat(u32(t.tfhdFlags), u32(1), t.tfhd))
			}
			if t.tfdt != nil {
				kids = append(kids, box("tfdt", t.tfdt)...)
			}
			kids = append(kids, box("trun", cat(u32(t.trunFlags), u32(t.count), t.pre, t.samples))...)
			body = append(body, box("traf", kids)...)
		}
		return box("moof", cat(box("mfhd", u32(0)), body))
	}
	m := moof(0)
	m = moof(len(m) + 8)
	return cat(head, m, box("mdat", payload))
}

func frames(n int) []byte {
	var out []byte
	for range n {
		out = append(out, 0x21, 0x21, 0x21, 0x21)
	}
	return out
}

func TestFragmentedMp4Fields(t *testing.T) {
	ok := func(name string, b []byte) {
		t.Helper()
		if _, err := ValidateAudio(b); err != nil {
			t.Fatal(name, err)
		}
	}
	bad := func(name string, b []byte, want error) {
		t.Helper()
		if _, err := ValidateAudio(b); err != want {
			t.Fatal(name, err)
		}
	}
	rel := func(dataAt int) []byte { return u32(uint32(dataAt)) }
	ok("trex defaults", fragmented(1024, 4, frames(3), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0x01, count: 3, pre: rel(at)}}
	}))
	bad("trex duration counts", fragmented(48000*31, 4, frames(2), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0x01, count: 2, pre: rel(at)}}
	}), AudioTooLong)
	bad("trex size counts", fragmented(1024, 400, frames(3), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0x01, count: 3, pre: rel(at)}}
	}), AudioInvalid)
	ok("tfhd defaults override trex", fragmented(48000*61, 400, frames(3), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20018, tfhd: cat(u32(1024), u32(4)), trunFlags: 0x01, count: 3, pre: rel(at)}}
	}))
	ok("sample description index", fragmented(1024, 400, frames(3), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x2001a, tfhd: cat(u32(1), u32(1024), u32(4)), trunFlags: 0x01, count: 3, pre: rel(at)}}
	}))
	ok("explicit base offset", fragmented(1024, 4, frames(3), func(moofAt, at int) []traf {
		return []traf{{tfhdFlags: 0x01, tfhd: binary.BigEndian.AppendUint64(nil, uint64(moofAt)), trunFlags: 0x01, count: 3, pre: rel(at)}}
	}))
	bad("explicit base offset is absolute", fragmented(1024, 4, frames(3), func(moofAt, at int) []traf {
		return []traf{{tfhdFlags: 0x01, tfhd: binary.BigEndian.AppendUint64(nil, uint64(moofAt)+1<<20), trunFlags: 0x01, count: 3, pre: rel(at)}}
	}), AudioInvalid)
	ok("per-sample fields", fragmented(48000*61, 400, frames(2), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0xf05, count: 2, pre: cat(rel(at), u32(0)), samples: cat(u32(1024), u32(4), u32(0), u32(0), u32(1024), u32(4), u32(0), u32(0))}}
	}))
	bad("per-sample duration", fragmented(1024, 4, frames(2), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0x301, count: 2, pre: rel(at), samples: cat(u32(1024), u32(4), u32(48000*61), u32(4))}}
	}), AudioTooLong)
	ok("negative data offset is signed", fragmented(1024, 4, frames(3), func(_, _ int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0x01, count: 3, pre: u32(0xfffffff0)}}
	}))
	bad("tfdt v0 start", fragmented(1024, 4, frames(2), func(_, at int) []traf {
		return []traf{
			{tfhdFlags: 0x20000, tfdt: cat(u32(0), u32(0)), trunFlags: 0x01, count: 1, pre: rel(at)},
			{tfhdFlags: 0x20000, tfdt: cat(u32(0), u32(48000*61)), trunFlags: 0x01, count: 1, pre: rel(at + 4)},
		}
	}), AudioTooLong)
	bad("tfdt v1 start", fragmented(1024, 4, frames(2), func(_, at int) []traf {
		return []traf{
			{tfhdFlags: 0x20000, tfdt: cat([]byte{1, 0, 0, 0}, binary.BigEndian.AppendUint64(nil, 0)), trunFlags: 0x01, count: 1, pre: rel(at)},
			{tfhdFlags: 0x20000, tfdt: cat([]byte{1, 0, 0, 0}, binary.BigEndian.AppendUint64(nil, 48000*61)), trunFlags: 0x01, count: 1, pre: rel(at + 4)},
		}
	}), AudioTooLong)
	bad("tfdt v1 overflow", fragmented(1024, 4, frames(1), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, tfdt: cat([]byte{1, 0, 0, 0}, binary.BigEndian.AppendUint64(nil, 1<<63)), trunFlags: 0x01, count: 1, pre: rel(at)}}
	}), AudioInvalid)
	bad("trafs continue without tfdt", fragmented(48000*31, 4, frames(2), func(_, at int) []traf {
		return []traf{
			{tfhdFlags: 0x20000, trunFlags: 0x01, count: 1, pre: rel(at)},
			{tfhdFlags: 0x20000, trunFlags: 0x01, count: 1, pre: rel(at + 4)},
		}
	}), AudioTooLong)
	bad("trun pts advances", fragmented(1024, 4, frames(2), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0x101, count: 2, pre: rel(at), samples: cat(u32(48000*31), u32(48000*31))}}
	}), AudioTooLong)
	ok("version 1 tkhd names the track", fragmented(1024, 4, frames(3), func(_, at int) []traf {
		return []traf{{tfhdFlags: 0x20000, trunFlags: 0x01, count: 3, pre: rel(at)}}
	}, func(s *mp4Spec) { s.tkhdV1 = true }))
	bad("missing tfhd", fragmented(1024, 4, frames(1), func(_, at int) []traf {
		return []traf{{noTfhd: true, trunFlags: 0x01, count: 1, pre: rel(at)}}
	}), AudioInvalid)
	for name, tr := range map[string]traf{
		"short tfhd base":     {tfhdFlags: 0x01, tfhd: u32(0)},
		"short tfhd index":    {tfhdFlags: 0x02},
		"short tfhd duration": {tfhdFlags: 0x08},
		"short tfhd size":     {tfhdFlags: 0x10},
		"short trun offset":   {tfhdFlags: 0x20000, trunFlags: 0x01, count: 1},
		"short trun first":    {tfhdFlags: 0x20000, trunFlags: 0x04, count: 1},
		"short trun duration": {tfhdFlags: 0x20000, trunFlags: 0x100, count: 1},
		"short trun size":     {tfhdFlags: 0x20000, trunFlags: 0x200, count: 1},
		"short trun flags":    {tfhdFlags: 0x20000, trunFlags: 0x400, count: 1},
		"short trun cts":      {tfhdFlags: 0x20000, trunFlags: 0x800, count: 1},
	} {
		bad(name, fragmented(1024, 4, frames(1), func(_, _ int) []traf { return []traf{tr} }), AudioInvalid)
	}
}

func TestWebmChecksLaceBeforeAppending(t *testing.T) {
	d := demuxed{packets: make([]demuxPacket, MaxPackets-2)}
	block := []byte{0x81, 0, 0, 4, 1, 1, 2}
	if !webmBlock(&d, block, 0, 1, true, nil) || len(d.packets) != MaxPackets {
		t.Fatal("exact limit")
	}
	d.packets = d.packets[:MaxPackets-1]
	if webmBlock(&d, block, 0, 1, true, nil) || len(d.packets) != MaxPackets-1 || d.tail != AudioDurationUnverified {
		t.Fatal(len(d.packets), d.tail)
	}
}
