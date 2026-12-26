package voice

import (
	"encoding/binary"
	"math"
)

const (
	idSegment         = "\x18\x53\x80\x67"
	idInfo            = "\x15\x49\xa9\x66"
	idTimestampScale  = "\x2a\xd7\xb1"
	idTracks          = "\x16\x54\xae\x6b"
	idTrackEntry      = "\xae"
	idTrackNumber     = "\xd7"
	idTrackType       = "\x83"
	idCodecID         = "\x86"
	idDefaultDuration = "\x23\xe3\x83"
	idChannels        = "\x9f"
	idCluster         = "\x1f\x43\xb6\x75"
	idTimestamp       = "\xe7"
	idSimpleBlock     = "\xa3"
	idBlockGroup      = "\xa0"
	idBlock           = "\xa1"
	idBlockDuration   = "\x9b"
)

type ebmlChild struct {
	id   string
	data []byte
}

func ebmlChildren(b []byte) ([]ebmlChild, bool) {
	var out []ebmlChild
	for len(b) > 0 {
		id, _, size, unknown, data, ok := ebmlElement(b)
		if !ok || unknown || len(data) < size {
			return out, false
		}
		out = append(out, ebmlChild{string(id), data[:size]})
		b = data[size:]
	}
	return out, true
}

func ebmlUint(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

type webmTrackInfo struct {
	number          uint64
	kind            uint64
	codec           string
	defaultDuration uint64
	channels        uint64
}

func demuxWebm(b []byte) (demuxed, error) {
	hsize, rest, _, _ := ebmlVint(b[4:])
	segment := rest[hsize:]
	top, ok := ebmlChildren(segment)
	if !ok || len(top) == 0 || top[0].id != idSegment {
		return demuxed{}, AudioInvalid
	}
	children, ok := ebmlChildren(top[0].data)
	if !ok {
		return demuxed{}, AudioInvalid
	}
	scale := uint64(1_000_000)
	var entries []webmTrackInfo
	var clusters [][]byte
	sawTracks := false
	for _, c := range children {
		switch c.id {
		case idInfo:
			fields, ok := ebmlChildren(c.data)
			if !ok {
				return demuxed{}, AudioInvalid
			}
			for _, f := range fields {
				if f.id == idTimestampScale {
					scale = ebmlUint(f.data)
				}
			}
		case idTracks:
			sawTracks = true
			list, ok := ebmlChildren(c.data)
			if !ok {
				return demuxed{}, AudioInvalid
			}
			for _, e := range list {
				if e.id != idTrackEntry {
					continue
				}
				fields, ok := ebmlChildren(e.data)
				if !ok {
					return demuxed{}, AudioInvalid
				}
				var t webmTrackInfo
				for _, f := range fields {
					switch f.id {
					case idTrackNumber:
						t.number = ebmlUint(f.data)
					case idTrackType:
						t.kind = ebmlUint(f.data)
					case idCodecID:
						t.codec = string(f.data)
					case idDefaultDuration:
						t.defaultDuration = ebmlUint(f.data)
					case idChannels:
						t.channels = ebmlUint(f.data)
					}
				}
				entries = append(entries, t)
			}
		case idCluster:
			clusters = append(clusters, c.data)
		}
	}
	if !sawTracks {
		return demuxed{}, AudioInvalid
	}
	var d demuxed
	for _, t := range entries {
		codec := codecOther
		if t.codec == "A_OPUS" {
			codec = codecOpus
		}
		d.tracks = append(d.tracks, demuxTrack{id: t.number, audio: t.kind == 2, codec: codec, timeNumer: scale, timeDenom: 1_000_000_000, channels: t.channels})
	}
	defaults := map[uint64]uint64{}
	for _, t := range entries {
		if scale > 0 {
			defaults[t.number] = t.defaultDuration / scale
		}
	}
	for _, cluster := range clusters {
		fields, ok := ebmlChildren(cluster)
		var base int64
		for _, f := range fields {
			switch f.id {
			case idTimestamp:
				v := ebmlUint(f.data)
				if v > math.MaxInt64 {
					d.tail = AudioInvalid
					return d, nil
				}
				base = int64(v)
			case idSimpleBlock:
				if !webmBlock(&d, f.data, base, 0, false, defaults) {
					if d.tail == nil {
						d.tail = AudioInvalid
					}
					return d, nil
				}
			case idBlockGroup:
				group, ok := ebmlChildren(f.data)
				if !ok {
					d.tail = AudioInvalid
					return d, nil
				}
				var block []byte
				var dur uint64
				hasDur := false
				for _, g := range group {
					switch g.id {
					case idBlock:
						block = g.data
					case idBlockDuration:
						dur, hasDur = ebmlUint(g.data), true
					}
				}
				if !webmBlock(&d, block, base, dur, hasDur, defaults) {
					if d.tail == nil {
						d.tail = AudioInvalid
					}
					return d, nil
				}
			}
		}
		if !ok {
			d.tail = AudioInvalid
			return d, nil
		}
	}
	return d, nil
}

func webmBlock(d *demuxed, b []byte, base int64, dur uint64, hasDur bool, defaults map[uint64]uint64) bool {
	track, rest, unknown, ok := ebmlVint(b)
	if !ok || unknown || len(rest) < 3 {
		return false
	}
	pts := base + int64(int16(binary.BigEndian.Uint16(rest[:2])))
	flags := rest[2]
	count := 1
	if flags&6 != 0 && len(rest) > 3 {
		count += int(rest[3])
	}
	if count > MaxPackets-len(d.packets) {
		d.tail = AudioDurationUnverified
		return false
	}
	frames, ok := unlace(rest[3:], flags>>1&3)
	if !ok {
		return false
	}
	if !hasDur {
		dur = defaults[track]
	}
	for _, f := range frames {
		d.packets = append(d.packets, demuxPacket{track: track, pts: pts, dur: dur, data: f})
	}
	return true
}

func unlace(b []byte, lacing byte) ([][]byte, bool) {
	if lacing == 0 {
		return [][]byte{b}, true
	}
	if len(b) == 0 {
		return nil, false
	}
	count := int(b[0]) + 1
	b = b[1:]
	sizes := make([]int, 0, count)
	switch lacing {
	case 1:
		for i := 0; i < count-1; i++ {
			size := 0
			for {
				if len(b) == 0 {
					return nil, false
				}
				c := b[0]
				b = b[1:]
				size += int(c)
				if c != 255 {
					break
				}
			}
			sizes = append(sizes, size)
		}
	case 3:
		var prev int64
		for i := 0; i < count-1; i++ {
			if i == 0 {
				first, rest, unknown, ok := ebmlVint(b)
				if !ok || unknown || first > math.MaxInt32 {
					return nil, false
				}
				prev, b = int64(first), rest
				sizes = append(sizes, int(prev))
				continue
			}
			raw, rest, _, ok := ebmlVint(b)
			if !ok {
				return nil, false
			}
			width := len(b) - len(rest)
			delta := int64(raw) - (int64(1)<<(7*width-1) - 1)
			prev += delta
			if prev < 0 || prev > math.MaxInt32 {
				return nil, false
			}
			sizes = append(sizes, int(prev))
			b = rest
		}
	case 2:
		if len(b)%count != 0 {
			return nil, false
		}
		for i := 0; i < count-1; i++ {
			sizes = append(sizes, len(b)/count)
		}
	}
	frames := make([][]byte, 0, count)
	for _, s := range sizes {
		if s > len(b) {
			return nil, false
		}
		frames = append(frames, b[:s])
		b = b[s:]
	}
	return append(frames, b), true
}
