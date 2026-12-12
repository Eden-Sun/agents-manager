package voice

import (
	"bytes"
	"encoding/binary"
)

func oggPackets(b []byte) [][]byte {
	var packets [][]byte
	var cur []byte
	for len(b) >= 27 {
		n := int(b[26])
		table := b[27 : 27+n]
		body := b[27+n:]
		off := 0
		for _, seg := range table {
			cur = append(cur, body[off:off+int(seg)]...)
			off += int(seg)
			if seg < 255 {
				packets = append(packets, cur)
				cur = nil
			}
		}
		b = body[off:]
	}
	return packets
}

func demuxOgg(b []byte) (demuxed, error) {
	packets := oggPackets(b)
	if len(packets) == 0 {
		return demuxed{}, AudioInvalid
	}
	head := packets[0]
	if !bytes.HasPrefix(head, []byte("OpusHead")) {
		return demuxed{tracks: []demuxTrack{{id: uint64(binary.LittleEndian.Uint32(b[14:18])), audio: true, codec: codecOther, timeNumer: 1, timeDenom: 1}}}, nil
	}
	if len(head) < 19 {
		return demuxed{}, AudioInvalid
	}
	serial := uint64(binary.LittleEndian.Uint32(b[14:18]))
	d := demuxed{tracks: []demuxTrack{{id: serial, audio: true, codec: codecOpus, timeNumer: 1, timeDenom: OpusRate}}}
	rest := packets[1:]
	if len(rest) > 0 && bytes.HasPrefix(rest[0], []byte("OpusTags")) {
		rest = rest[1:]
	}
	var pts int64
	for _, p := range rest {
		dur, _ := OpusSamples(p)
		d.packets = append(d.packets, demuxPacket{track: serial, pts: pts, dur: dur, data: p})
		pts += int64(dur)
	}
	return d, nil
}
