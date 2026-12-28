package voice

import (
	"encoding/binary"
	"math"
)

type mp4Box struct {
	kind   string
	start  int
	header int
	data   []byte
}

func mp4Boxes(b []byte, base int) ([]mp4Box, bool) {
	var out []mp4Box
	off := 0
	for off < len(b) {
		if len(b)-off < 8 {
			return out, false
		}
		size := uint64(binary.BigEndian.Uint32(b[off:]))
		header := 8
		switch size {
		case 0:
			size = uint64(len(b) - off)
		case 1:
			if len(b)-off < 16 {
				return out, false
			}
			size, header = binary.BigEndian.Uint64(b[off+8:]), 16
		}
		if size < uint64(header) || size > uint64(len(b)-off) {
			return out, false
		}
		out = append(out, mp4Box{string(b[off+4 : off+8]), base + off, header, b[off+header : off+int(size)]})
		off += int(size)
	}
	return out, true
}

func mp4Find(boxes []mp4Box, kind string) (mp4Box, bool) {
	for _, b := range boxes {
		if b.kind == kind {
			return b, true
		}
	}
	return mp4Box{}, false
}

func mp4Path(b mp4Box, kinds ...string) (mp4Box, bool) {
	for _, k := range kinds {
		children, ok := mp4Boxes(b.data, b.start+b.header)
		if !ok {
			return mp4Box{}, false
		}
		if b, ok = mp4Find(children, k); !ok {
			return mp4Box{}, false
		}
	}
	return b, true
}

type mp4Track struct {
	overLimit    bool
	id           uint32
	timescale    uint32
	audio        bool
	codec        codec
	frames       uint64
	rate         uint32
	channels     uint64
	aacOK        bool
	sttsCounts   []uint32
	sttsDeltas   []uint32
	sizes        []uint32
	stsc         [][3]uint32
	chunks       []uint64
	trexDuration uint32
	trexSize     uint32
}

type bitReader struct {
	b   []byte
	pos int
}

func (r *bitReader) read(n int) (uint32, bool) {
	var v uint32
	for range n {
		if r.pos >= len(r.b)*8 {
			return 0, false
		}
		v = v<<1 | uint32(r.b[r.pos/8]>>(7-r.pos%8)&1)
		r.pos++
	}
	return v, true
}

var aacRates = []uint32{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

func parseASC(asc []byte) (frames uint64, rate uint32, channels uint64, ok bool) {
	r := bitReader{b: asc}
	aot, ok := r.read(5)
	if !ok {
		return 0, 0, 0, false
	}
	if aot != 2 {
		return 0, 0, 0, false
	}
	idx, ok := r.read(4)
	if !ok {
		return 0, 0, 0, false
	}
	if idx == 15 {
		if rate, ok = r.read(24); !ok {
			return 0, 0, 0, false
		}
	} else if int(idx) < len(aacRates) {
		rate = aacRates[idx]
	} else {
		return 0, 0, 0, false
	}
	channels64, ok := r.read(4)
	if !ok {
		return 0, 0, 0, false
	}
	channels = uint64(channels64)
	flag, ok := r.read(1)
	if !ok {
		return 0, 0, 0, false
	}
	if flag == 1 {
		return 960, rate, channels, true
	}
	return 1024, rate, channels, true
}

func descriptor(b []byte) (tag byte, body, rest []byte, ok bool) {
	if len(b) < 2 {
		return 0, nil, nil, false
	}
	tag = b[0]
	n, i := 0, 1
	for ; i < len(b) && i <= 4; i++ {
		n = n<<7 | int(b[i]&0x7f)
		if b[i]&0x80 == 0 {
			break
		}
	}
	if i >= len(b) || i > 4 {
		return 0, nil, nil, false
	}
	i++
	if n > len(b)-i {
		return 0, nil, nil, false
	}
	return tag, b[i : i+n], b[i+n:], true
}

func parseEsds(b []byte, t *mp4Track) {
	if len(b) < 4 {
		return
	}
	tag, es, _, ok := descriptor(b[4:])
	if !ok || tag != 3 || len(es) < 3 {
		return
	}
	flags := es[2]
	es = es[3:]
	if flags&0x80 != 0 {
		if len(es) < 2 {
			return
		}
		es = es[2:]
	}
	if flags&0x40 != 0 {
		if len(es) < 1 || len(es) < 1+int(es[0]) {
			return
		}
		es = es[1+int(es[0]):]
	}
	if flags&0x20 != 0 {
		if len(es) < 2 {
			return
		}
		es = es[2:]
	}
	tag, dc, _, ok := descriptor(es)
	if !ok || tag != 4 || len(dc) < 13 {
		return
	}
	switch dc[0] {
	case 0x40, 0x66, 0x67, 0x68:
		t.codec = codecAAC
	default:
		return
	}
	tag, asc, _, ok := descriptor(dc[13:])
	if !ok || tag != 5 {
		return
	}
	t.frames, t.rate, t.channels, t.aacOK = parseASC(asc)
}

func u32s(b []byte, n, stride int) ([][]uint32, bool) {
	if n < 0 || n > len(b)/(4*stride) {
		return nil, false
	}
	out := make([][]uint32, n)
	for i := range out {
		row := make([]uint32, stride)
		for k := range row {
			row[k] = binary.BigEndian.Uint32(b[(i*stride+k)*4:])
		}
		out[i] = row
	}
	return out, true
}

func parseTrak(trak mp4Box) (mp4Track, bool) {
	var t mp4Track
	tkhd, ok := mp4Path(trak, "tkhd")
	if !ok || len(tkhd.data) < 4 {
		return t, false
	}
	idAt := 12
	if tkhd.data[0] == 1 {
		idAt = 20
	}
	if len(tkhd.data) < idAt+4 {
		return t, false
	}
	t.id = binary.BigEndian.Uint32(tkhd.data[idAt:])
	mdhd, ok := mp4Path(trak, "mdia", "mdhd")
	if !ok || len(mdhd.data) < 4 {
		return t, false
	}
	tsAt := 12
	if mdhd.data[0] == 1 {
		tsAt = 20
	}
	if len(mdhd.data) < tsAt+4 {
		return t, false
	}
	t.timescale = binary.BigEndian.Uint32(mdhd.data[tsAt:])
	stbl, ok := mp4Path(trak, "mdia", "minf", "stbl")
	if !ok {
		return t, false
	}
	children, ok := mp4Boxes(stbl.data, stbl.start+stbl.header)
	if !ok {
		return t, false
	}
	if stsd, ok := mp4Find(children, "stsd"); ok && len(stsd.data) >= 8 {
		entries, ok := mp4Boxes(stsd.data[8:], 0)
		if ok && len(entries) > 0 && entries[0].kind == "mp4a" {
			t.audio = true
			if len(entries[0].data) >= 28 {
				if kids, ok := mp4Boxes(entries[0].data[28:], 0); ok {
					if esds, ok := mp4Find(kids, "esds"); ok {
						parseEsds(esds.data, &t)
					}
				}
			}
		}
	}
	for _, table := range children {
		countAt := 4
		switch table.kind {
		case "stsz":
			countAt = 8
		case "stts", "stsc", "stco", "co64":
		default:
			continue
		}
		if len(table.data) >= countAt+4 && binary.BigEndian.Uint32(table.data[countAt:]) > MaxAACPackets {
			t.overLimit = true
			return t, true
		}
	}
	if stts, ok := mp4Find(children, "stts"); ok && len(stts.data) >= 8 {
		rows, ok := u32s(stts.data[8:], int(binary.BigEndian.Uint32(stts.data[4:])), 2)
		if !ok {
			return t, false
		}
		for _, r := range rows {
			t.sttsCounts, t.sttsDeltas = append(t.sttsCounts, r[0]), append(t.sttsDeltas, r[1])
		}
	}
	if stsz, ok := mp4Find(children, "stsz"); ok && len(stsz.data) >= 12 {
		fixed := binary.BigEndian.Uint32(stsz.data[4:])
		count := binary.BigEndian.Uint32(stsz.data[8:])
		if fixed != 0 {
			for range count {
				t.sizes = append(t.sizes, fixed)
			}
		} else {
			rows, ok := u32s(stsz.data[12:], int(count), 1)
			if !ok {
				return t, false
			}
			for _, r := range rows {
				t.sizes = append(t.sizes, r[0])
			}
		}
	}
	if stsc, ok := mp4Find(children, "stsc"); ok && len(stsc.data) >= 8 {
		rows, ok := u32s(stsc.data[8:], int(binary.BigEndian.Uint32(stsc.data[4:])), 3)
		if !ok {
			return t, false
		}
		for _, r := range rows {
			t.stsc = append(t.stsc, [3]uint32{r[0], r[1], r[2]})
		}
	}
	if stco, ok := mp4Find(children, "stco"); ok && len(stco.data) >= 8 {
		rows, ok := u32s(stco.data[8:], int(binary.BigEndian.Uint32(stco.data[4:])), 1)
		if !ok {
			return t, false
		}
		for _, r := range rows {
			t.chunks = append(t.chunks, uint64(r[0]))
		}
	} else if co64, ok := mp4Find(children, "co64"); ok && len(co64.data) >= 8 {
		rows, ok := u32s(co64.data[8:], int(binary.BigEndian.Uint32(co64.data[4:])), 2)
		if !ok {
			return t, false
		}
		for _, r := range rows {
			t.chunks = append(t.chunks, uint64(r[0])<<32|uint64(r[1]))
		}
	}
	return t, true
}

func mp4Sample(d *demuxed, file []byte, track uint32, pts int64, dur uint32, off, size uint64) bool {
	if len(d.packets) >= MaxAACPackets {
		d.tail = AudioDurationUnverified
		return false
	}
	if off > uint64(len(file)) || size > uint64(len(file))-off {
		d.tail = AudioInvalid
		return false
	}
	d.packets = append(d.packets, demuxPacket{track: uint64(track), pts: pts, dur: uint64(dur), data: file[off : off+size]})
	return true
}

func moovSamples(d *demuxed, file []byte, t mp4Track) bool {
	var durs []uint32
	for i, n := range t.sttsCounts {
		for range min(int(n), len(t.sizes)-len(durs)) {
			durs = append(durs, t.sttsDeltas[i])
		}
	}
	sample, row := 0, 0
	var pts int64
	var per uint32
	for ci, chunkOff := range t.chunks {
		for row < len(t.stsc) && uint64(t.stsc[row][0]) <= uint64(ci+1) {
			per = t.stsc[row][1]
			row++
		}
		off := chunkOff
		for range per {
			if sample >= len(t.sizes) {
				return true
			}
			dur := uint32(0)
			if sample < len(durs) {
				dur = durs[sample]
			}
			if !mp4Sample(d, file, t.id, pts, dur, off, uint64(t.sizes[sample])) {
				return false
			}
			off += uint64(t.sizes[sample])
			pts += int64(dur)
			sample++
		}
	}
	return true
}

func fragmentSamples(d *demuxed, file []byte, moof mp4Box, tracks map[uint32]*mp4Track, next map[uint32]int64) bool {
	trafs, ok := mp4Boxes(moof.data, moof.start+moof.header)
	if !ok {
		d.tail = AudioInvalid
		return false
	}
	for _, traf := range trafs {
		if traf.kind != "traf" {
			continue
		}
		kids, ok := mp4Boxes(traf.data, traf.start+traf.header)
		tfhd, has := mp4Find(kids, "tfhd")
		if !ok || !has || len(tfhd.data) < 8 {
			d.tail = AudioInvalid
			return false
		}
		flags := binary.BigEndian.Uint32(tfhd.data) & 0xffffff
		id := binary.BigEndian.Uint32(tfhd.data[4:])
		t := tracks[id]
		var trexDur, trexSize uint32
		if t != nil {
			trexDur, trexSize = t.trexDuration, t.trexSize
		}
		p := tfhd.data[8:]
		base := uint64(moof.start)
		take := func(n int) ([]byte, bool) {
			if len(p) < n {
				return nil, false
			}
			v := p[:n]
			p = p[n:]
			return v, true
		}
		defDur, defSize := trexDur, trexSize
		if flags&0x01 != 0 {
			v, ok := take(8)
			if !ok {
				d.tail = AudioInvalid
				return false
			}
			base = binary.BigEndian.Uint64(v)
		}
		if flags&0x02 != 0 {
			if _, ok := take(4); !ok {
				d.tail = AudioInvalid
				return false
			}
		}
		if flags&0x08 != 0 {
			v, ok := take(4)
			if !ok {
				d.tail = AudioInvalid
				return false
			}
			defDur = binary.BigEndian.Uint32(v)
		}
		if flags&0x10 != 0 {
			v, ok := take(4)
			if !ok {
				d.tail = AudioInvalid
				return false
			}
			defSize = binary.BigEndian.Uint32(v)
		}
		pts := next[id]
		if tfdt, ok := mp4Find(kids, "tfdt"); ok && len(tfdt.data) >= 8 {
			if tfdt.data[0] == 1 && len(tfdt.data) >= 12 {
				v := binary.BigEndian.Uint64(tfdt.data[4:])
				if v > math.MaxInt64 {
					d.tail = AudioInvalid
					return false
				}
				pts = int64(v)
			} else {
				pts = int64(binary.BigEndian.Uint32(tfdt.data[4:]))
			}
		}
		for _, trun := range kids {
			if trun.kind != "trun" {
				continue
			}
			r := trun.data
			if len(r) < 8 {
				d.tail = AudioInvalid
				return false
			}
			tf := binary.BigEndian.Uint32(r) & 0xffffff
			count := binary.BigEndian.Uint32(r[4:])
			r = r[8:]
			off := base
			if tf&0x01 != 0 {
				if len(r) < 4 {
					d.tail = AudioInvalid
					return false
				}
				off = uint64(int64(base) + int64(int32(binary.BigEndian.Uint32(r))))
				r = r[4:]
			}
			if tf&0x04 != 0 {
				if len(r) < 4 {
					d.tail = AudioInvalid
					return false
				}
				r = r[4:]
			}
			for range count {
				dur, size := defDur, defSize
				if tf&0x100 != 0 {
					if len(r) < 4 {
						d.tail = AudioInvalid
						return false
					}
					dur, r = binary.BigEndian.Uint32(r), r[4:]
				}
				if tf&0x200 != 0 {
					if len(r) < 4 {
						d.tail = AudioInvalid
						return false
					}
					size, r = binary.BigEndian.Uint32(r), r[4:]
				}
				for _, bit := range []uint32{0x400, 0x800} {
					if tf&bit != 0 {
						if len(r) < 4 {
							d.tail = AudioInvalid
							return false
						}
						r = r[4:]
					}
				}
				if !mp4Sample(d, file, id, pts, dur, off, uint64(size)) {
					return false
				}
				off += uint64(size)
				pts += int64(dur)
			}
			base = off
		}
		next[id] = pts
	}
	return true
}

func demuxMp4(file []byte) (demuxed, error) {
	top, ok := mp4Boxes(file, 0)
	if !ok {
		return demuxed{}, AudioInvalid
	}
	moov, ok := mp4Find(top, "moov")
	if !ok {
		return demuxed{}, AudioInvalid
	}
	kids, ok := mp4Boxes(moov.data, moov.start+moov.header)
	if !ok {
		return demuxed{}, AudioInvalid
	}
	var tracks []*mp4Track
	byID := map[uint32]*mp4Track{}
	for _, k := range kids {
		if k.kind != "trak" {
			continue
		}
		t, ok := parseTrak(k)
		if !ok {
			return demuxed{}, AudioInvalid
		}
		if t.overLimit {
			return demuxed{}, AudioDurationUnverified
		}
		tracks = append(tracks, &t)
		byID[t.id] = &t
	}
	if mvex, ok := mp4Find(kids, "mvex"); ok {
		ext, _ := mp4Boxes(mvex.data, 0)
		for _, trex := range ext {
			if trex.kind == "trex" && len(trex.data) >= 20 {
				if t := byID[binary.BigEndian.Uint32(trex.data[4:])]; t != nil {
					t.trexDuration = binary.BigEndian.Uint32(trex.data[12:])
					t.trexSize = binary.BigEndian.Uint32(trex.data[16:])
				}
			}
		}
	}
	var d demuxed
	for _, t := range tracks {
		d.tracks = append(d.tracks, demuxTrack{id: uint64(t.id), audio: t.audio, codec: t.codec, timeNumer: 1, timeDenom: uint64(t.timescale), aacFrames: t.frames, aacRate: t.rate, aacOK: t.aacOK, channels: t.channels})
	}
	if len(tracks) == 0 {
		return d, nil
	}
	if !moovSamples(&d, file, *tracks[0]) {
		return d, nil
	}
	next := map[uint32]int64{}
	for _, b := range top {
		if b.kind == "moof" && !fragmentSamples(&d, file, b, byID, next) {
			return d, nil
		}
	}
	return d, nil
}
