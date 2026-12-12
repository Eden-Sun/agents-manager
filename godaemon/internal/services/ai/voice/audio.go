package voice

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/bits"
)

const (
	MaxAudioBytes     = 4 * 1024 * 1024
	MaxMultipartBytes = MaxAudioBytes + 16*1024
	MaxAudioSeconds   = 60
	MaxPackets        = 24100
	MaxAACPackets     = 6100
	OpusRate          = 48000
)

type Format int

const (
	FormatWebm Format = iota
	FormatMp4
	FormatOgg
)

func (f Format) Mime() string {
	switch f {
	case FormatWebm:
		return "audio/webm"
	case FormatMp4:
		return "audio/mp4"
	case FormatOgg:
	}
	return "audio/ogg"
}

func (f Format) Filename() string {
	switch f {
	case FormatWebm:
		return "audio.webm"
	case FormatMp4:
		return "audio.mp4"
	case FormatOgg:
	}
	return "audio.ogg"
}

func Sniff(b []byte) (Format, []byte, error) {
	if len(b) == 0 {
		return 0, nil, AudioEmpty
	}
	if len(b) > MaxAudioBytes {
		return 0, nil, AudioTooLarge
	}
	switch {
	case bytes.HasPrefix(b, []byte("OggS")):
		return FormatOgg, b, ValidateOggPages(b)
	case len(b) >= 8 && string(b[4:8]) == "ftyp":
		return FormatMp4, b, ValidateMp4Boxes(b)
	case bytes.HasPrefix(b, []byte("\x1a\x45\xdf\xa3")):
		p, err := CheckedWebm(b)
		return FormatWebm, p, err
	}
	return 0, nil, AudioUnsupported
}

func OpusSamples(packet []byte) (uint64, bool) {
	if len(packet) == 0 {
		return 0, false
	}
	toc, payload := packet[0], packet[1:]
	config := toc >> 3
	var perFrame uint64
	switch {
	case config <= 11:
		perFrame = []uint64{480, 960, 1920, 2880}[config%4]
	case config <= 15:
		perFrame = []uint64{480, 960}[config%2]
	default:
		perFrame = []uint64{120, 240, 480, 960}[config%4]
	}
	var frames uint64
	switch toc & 3 {
	case 0:
		if len(payload) > 1275 {
			return 0, false
		}
		frames = 1
	case 1:
		if len(payload)%2 != 0 || len(payload)/2 > 1275 {
			return 0, false
		}
		frames = 2
	case 2:
		first, remaining, ok := opusFrameLength(payload)
		if !ok || len(remaining) < first || len(remaining)-first > 1275 {
			return 0, false
		}
		frames = 2
	case 3:
		if len(payload) == 0 {
			return 0, false
		}
		control, remaining := payload[0], payload[1:]
		count := uint64(control & 63)
		if count == 0 || count*perFrame > 5760 {
			return 0, false
		}
		padding := 0
		if control&64 != 0 {
			for {
				if len(remaining) == 0 {
					return 0, false
				}
				n := remaining[0]
				remaining = remaining[1:]
				if n == 255 {
					padding += 254
				} else {
					padding += int(n)
				}
				if n != 255 {
					break
				}
			}
		}
		if len(remaining) < padding {
			return 0, false
		}
		remaining = remaining[:len(remaining)-padding]
		if control&128 != 0 {
			sizes := 0
			for i := uint64(1); i < count; i++ {
				size, rest, ok := opusFrameLength(remaining)
				if !ok {
					return 0, false
				}
				sizes += size
				remaining = rest
			}
			if len(remaining) < sizes || len(remaining)-sizes > 1275 {
				return 0, false
			}
		} else if len(remaining)%int(count) != 0 || len(remaining)/int(count) > 1275 {
			return 0, false
		}
		frames = count
	}
	return frames * perFrame, true
}

func opusFrameLength(b []byte) (int, []byte, bool) {
	if len(b) == 0 {
		return 0, nil, false
	}
	if b[0] < 252 {
		return int(b[0]), b[1:], true
	}
	if len(b) < 2 {
		return 0, nil, false
	}
	return int(b[0]) + 4*int(b[1]), b[2:], true
}

var oggTable = func() [256]uint32 {
	var t [256]uint32
	for i := range t {
		r := uint32(i) << 24
		for range 8 {
			if r&0x80000000 != 0 {
				r = r<<1 ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

func oggCRC(crc uint32, b []byte) uint32 {
	for _, c := range b {
		crc = crc<<8 ^ oggTable[byte(crc>>24)^c]
	}
	return crc
}

func ValidateOggPages(rest []byte) error {
	var serial []byte
	var sequence uint32
	continued := false
	for len(rest) > 0 {
		if len(rest) < 27 {
			return AudioInvalid
		}
		header := rest[:27]
		flags := header[5]
		if string(header[:5]) != "OggS\x00" || flags&^7 != 0 || (flags&1 != 0) != continued {
			return AudioInvalid
		}
		pageSerial := header[14:18]
		if (serial != nil && !bytes.Equal(serial, pageSerial)) || (sequence != 0 && flags&2 != 0) {
			return AudioUnsupported
		}
		if (sequence == 0 && flags&2 == 0) || binary.LittleEndian.Uint32(header[18:22]) != sequence {
			return AudioInvalid
		}
		serial = pageSerial
		sequence++
		tableLen := 27 + int(header[26])
		if len(rest) < tableLen {
			return AudioInvalid
		}
		table := rest[27:tableLen]
		continued = len(table) > 0 && table[len(table)-1] == 255
		pageLen := tableLen
		for _, n := range table {
			pageLen += int(n)
		}
		if len(rest) < pageLen {
			return AudioInvalid
		}
		page := rest[:pageLen]
		crc := oggCRC(0, page[:22])
		crc = oggCRC(crc, []byte{0, 0, 0, 0})
		crc = oggCRC(crc, page[26:])
		if crc != binary.LittleEndian.Uint32(header[22:26]) {
			return AudioInvalid
		}
		rest = rest[pageLen:]
		if flags&4 != 0 {
			if len(rest) == 0 && !continued {
				return nil
			}
			return AudioInvalid
		}
	}
	return AudioInvalid
}

func ValidateMp4Boxes(rest []byte) error {
	movie, media := false, false
	for len(rest) > 0 {
		if len(rest) < 8 {
			return AudioInvalid
		}
		header := rest[:8]
		var size uint64
		var overhead uint64 = 8
		switch s := binary.BigEndian.Uint32(header[:4]); s {
		case 0:
			size = uint64(len(rest))
		case 1:
			if len(rest) < 16 {
				return AudioInvalid
			}
			size, overhead = binary.BigEndian.Uint64(rest[8:16]), 16
		default:
			size = uint64(s)
		}
		if size < overhead || size > uint64(len(rest)) {
			return AudioInvalid
		}
		switch string(header[4:8]) {
		case "moov":
			if movie {
				return AudioInvalid
			}
			movie = true
		case "mdat":
			if size > overhead {
				media = true
			}
		}
		rest = rest[size:]
	}
	if !movie || !media {
		return AudioInvalid
	}
	return nil
}

func ebmlVint(b []byte) (uint64, []byte, bool, bool) {
	if len(b) == 0 {
		return 0, nil, false, false
	}
	width := bits.LeadingZeros8(b[0]) + 1
	if width > 8 || len(b) < width {
		return 0, nil, false, false
	}
	value := uint64(b[0]) & (0xff >> width)
	for _, n := range b[1:width] {
		value = value<<8 | uint64(n)
	}
	return value, b[width:], value == (uint64(1)<<(7*width))-1, true
}

func ebmlElement(b []byte) (id []byte, width int, size int, unknown bool, data []byte, ok bool) {
	if len(b) == 0 {
		return
	}
	idLen := bits.LeadingZeros8(b[0]) + 1
	if idLen > 4 || len(b) < idLen {
		return
	}
	v, d, unk, ok2 := ebmlVint(b[idLen:])
	if !ok2 || v > math.MaxInt {
		return
	}
	return b[:idLen], len(b) - idLen - len(d), int(v), unk, d, true
}

var clusterStops = []string{"\x1f\x43\xb6\x75", "\x1c\x53\xbb\x6b", "\x15\x49\xa9\x66", "\x16\x54\xae\x6b", "\x11\x4d\x9b\x74", "\x12\x54\xc3\x67", "\x19\x41\xa4\x69", "\x10\x43\xa7\x70"}

func webmClusterLen(b []byte) (int, error) {
	rest := b
outer:
	for len(rest) > 0 {
		id, _, size, unknown, data, ok := ebmlElement(rest)
		if !ok {
			return 0, AudioInvalid
		}
		for _, s := range clusterStops {
			if string(id) == s {
				break outer
			}
		}
		if unknown {
			return 0, AudioDurationUnverified
		}
		if len(data) < size {
			return 0, AudioInvalid
		}
		rest = data[size:]
	}
	return len(b) - len(rest), nil
}

func patchEbmlSize(b []byte, offset, width, size int) error {
	marker := uint64(1) << (7 * width)
	if uint64(size) >= marker-1 {
		return AudioDurationUnverified
	}
	var enc [8]byte
	binary.BigEndian.PutUint64(enc[:], marker|uint64(size))
	copy(b[offset:offset+width], enc[8-width:])
	return nil
}

func CheckedWebm(b []byte) ([]byte, error) {
	sz, rest, unknown, ok := ebmlVint(b[4:])
	if !ok || unknown || sz > math.MaxInt || uint64(len(rest)) < sz {
		return nil, AudioInvalid
	}
	header, segment := rest[:sz], rest[sz:]
	webm := false
	for len(header) > 0 {
		id, _, size, unk, data, ok := ebmlElement(header)
		if !ok || unk || len(data) < size {
			return nil, AudioInvalid
		}
		value := data[:size]
		if string(id) == "\x42\x82" {
			if webm || string(value) != "webm" {
				return nil, AudioUnsupported
			}
			webm = true
		}
		header = data[size:]
	}
	if !webm || !bytes.HasPrefix(segment, []byte("\x18\x53\x80\x67")) {
		return nil, AudioInvalid
	}
	segSize, payload, segUnknown, ok := ebmlVint(segment[4:])
	if !ok || (!segUnknown && segSize != uint64(len(payload))) {
		return nil, AudioInvalid
	}
	patched := b
	copied := false
	mut := func() []byte {
		if !copied {
			patched = append([]byte(nil), b...)
			copied = true
		}
		return patched
	}
	if segUnknown {
		if err := patchEbmlSize(mut(), len(b)-len(segment)+4, len(segment)-4-len(payload), len(payload)); err != nil {
			return nil, err
		}
	}
	r := payload
	for len(r) > 0 {
		id, width, size, unk, data, ok := ebmlElement(r)
		if !ok {
			return nil, AudioInvalid
		}
		used := size
		if unk {
			if string(id) != "\x1f\x43\xb6\x75" {
				return nil, AudioDurationUnverified
			}
			n, err := webmClusterLen(data)
			if err != nil {
				return nil, err
			}
			if err := patchEbmlSize(mut(), len(b)-len(r)+len(id), width, n); err != nil {
				return nil, err
			}
			used = n
		}
		if len(data) < used {
			return nil, AudioInvalid
		}
		r = data[used:]
	}
	return patched, nil
}
