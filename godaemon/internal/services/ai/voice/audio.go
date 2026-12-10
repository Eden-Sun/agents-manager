package voice

import (
	"bytes"
	"encoding/binary"
	"math/bits"
)

const MaxAudioBytes = 4 * 1024 * 1024

type Format int

const (
	Webm Format = iota
	Mp4
	Ogg
)

func (f Format) Mime() string {
	switch f {
	case Webm:
		return "audio/webm"
	case Mp4:
		return "audio/mp4"
	case Ogg:
		return "audio/ogg"
	}
	return ""
}

func (f Format) Filename() string {
	switch f {
	case Webm:
		return "audio.webm"
	case Mp4:
		return "audio.mp4"
	case Ogg:
		return "audio.ogg"
	}
	return ""
}

type AudioError string

const (
	AudioOK                 AudioError = ""
	AudioEmpty              AudioError = "empty"
	AudioTooLarge           AudioError = "too_large"
	AudioInvalid            AudioError = "invalid"
	AudioUnsupported        AudioError = "unsupported"
	AudioTooLong            AudioError = "too_long"
	AudioDurationUnverified AudioError = "duration_unverified"
)

var (
	oggMagic     = []byte("OggS")
	webmMagic    = []byte{0x1a, 0x45, 0xdf, 0xa3}
	segmentID    = []byte{0x18, 0x53, 0x80, 0x67}
	clusterID    = []byte{0x1f, 0x43, 0xb6, 0x75}
	docTypeID    = []byte{0x42, 0x82}
	clusterStops = [][]byte{
		{0x1f, 0x43, 0xb6, 0x75}, {0x1c, 0x53, 0xbb, 0x6b}, {0x15, 0x49, 0xa9, 0x66}, {0x16, 0x54, 0xae, 0x6b},
		{0x11, 0x4d, 0x9b, 0x74}, {0x12, 0x54, 0xc3, 0x67}, {0x19, 0x41, 0xa4, 0x69}, {0x10, 0x43, 0xa7, 0x70},
	}
	oggCRC = func() (table [256]uint32) {
		for i := range table {
			c := uint32(i) << 24
			for range 8 {
				if c&0x80000000 != 0 {
					c = c<<1 ^ 0x04c11db7
				} else {
					c <<= 1
				}
			}
			table[i] = c
		}
		return table
	}()
)

func Container(data []byte) (Format, []byte, AudioError) {
	if len(data) == 0 {
		return 0, nil, AudioEmpty
	}
	if len(data) > MaxAudioBytes {
		return 0, nil, AudioTooLarge
	}
	switch {
	case bytes.HasPrefix(data, oggMagic):
		return Ogg, data, validateOggPages(data)
	case len(data) >= 8 && string(data[4:8]) == "ftyp":
		return Mp4, data, validateMP4Boxes(data)
	case bytes.HasPrefix(data, webmMagic):
		checked, err := checkedWebM(data)
		return Webm, checked, err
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
	default:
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
					continue
				}
				padding += int(n)
				break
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
				sizes, remaining = sizes+size, rest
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

func opusFrameLength(data []byte) (int, []byte, bool) {
	if len(data) == 0 {
		return 0, nil, false
	}
	first, tail := data[0], data[1:]
	if first < 252 {
		return int(first), tail, true
	}
	if len(tail) == 0 {
		return 0, nil, false
	}
	return int(first) + 4*int(tail[0]), tail[1:], true
}

func oggChecksum(crc uint32, data []byte) uint32 {
	for _, b := range data {
		crc = crc<<8 ^ oggCRC[byte(crc>>24)^b]
	}
	return crc
}

func validateOggPages(rest []byte) AudioError {
	var serial []byte
	sequence := uint32(0)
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
		crc := oggChecksum(oggChecksum(oggChecksum(0, page[:22]), make([]byte, 4)), page[26:])
		if crc != binary.LittleEndian.Uint32(header[22:26]) {
			return AudioInvalid
		}
		rest = rest[pageLen:]
		if flags&4 != 0 {
			if len(rest) == 0 && !continued {
				return AudioOK
			}
			return AudioInvalid
		}
	}
	return AudioInvalid
}

func validateMP4Boxes(rest []byte) AudioError {
	movie, media := false, false
	for len(rest) > 0 {
		if len(rest) < 8 {
			return AudioInvalid
		}
		header := rest[:8]
		size, overhead := uint64(binary.BigEndian.Uint32(header[:4])), uint64(8)
		switch size {
		case 0:
			size = uint64(len(rest))
		case 1:
			if len(rest) < 16 {
				return AudioInvalid
			}
			size, overhead = binary.BigEndian.Uint64(rest[8:16]), 16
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
	return AudioOK
}

func ebmlVint(data []byte) (value uint64, rest []byte, unknown, ok bool) {
	if len(data) == 0 {
		return 0, nil, false, false
	}
	width := bits.LeadingZeros8(data[0]) + 1
	if width > 8 || len(data) < width {
		return 0, nil, false, false
	}
	value = uint64(data[0]) & (0xff >> width)
	for _, n := range data[1:width] {
		value = value<<8 | uint64(n)
	}
	return value, data[width:], value == 1<<(7*width)-1, true
}

type ebmlElement struct {
	id      []byte
	width   int
	size    uint64
	unknown bool
	data    []byte
}

func readEBMLElement(data []byte) (ebmlElement, bool) {
	if len(data) == 0 {
		return ebmlElement{}, false
	}
	idLen := bits.LeadingZeros8(data[0]) + 1
	if idLen > 4 || len(data) < idLen {
		return ebmlElement{}, false
	}
	size, body, unknown, ok := ebmlVint(data[idLen:])
	if !ok {
		return ebmlElement{}, false
	}
	return ebmlElement{id: data[:idLen], width: len(data) - idLen - len(body), size: size, unknown: unknown, data: body}, true
}

func patchEBMLSize(data []byte, offset, width int, size uint64) AudioError {
	marker := uint64(1) << (7 * width)
	if size >= marker-1 {
		return AudioDurationUnverified
	}
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], marker|size)
	copy(data[offset:offset+width], encoded[8-width:])
	return AudioOK
}

func webmClusterLen(data []byte) (uint64, AudioError) {
	rest := data
	for len(rest) > 0 {
		el, ok := readEBMLElement(rest)
		if !ok {
			return 0, AudioInvalid
		}
		stop := false
		for _, id := range clusterStops {
			stop = stop || bytes.Equal(el.id, id)
		}
		if stop {
			break
		}
		if el.unknown {
			return 0, AudioDurationUnverified
		}
		if el.size > uint64(len(el.data)) {
			return 0, AudioInvalid
		}
		rest = el.data[el.size:]
	}
	return uint64(len(data) - len(rest)), AudioOK
}

func checkedWebM(data []byte) ([]byte, AudioError) {
	size, rest, unknown, ok := ebmlVint(data[4:])
	if !ok || unknown || size > uint64(len(rest)) {
		return nil, AudioInvalid
	}
	header, segment := rest[:size], rest[size:]
	webm := false
	for len(header) > 0 {
		el, ok := readEBMLElement(header)
		if !ok || el.unknown || el.size > uint64(len(el.data)) {
			return nil, AudioInvalid
		}
		if bytes.Equal(el.id, docTypeID) {
			if webm || string(el.data[:el.size]) != "webm" {
				return nil, AudioUnsupported
			}
			webm = true
		}
		header = el.data[el.size:]
	}
	if !webm || !bytes.HasPrefix(segment, segmentID) {
		return nil, AudioInvalid
	}
	size, payload, unknown, ok := ebmlVint(segment[4:])
	if !ok || (!unknown && size != uint64(len(payload))) {
		return nil, AudioInvalid
	}
	patched := data
	patch := func(offset, width int, size uint64) AudioError {
		if &patched[0] == &data[0] {
			patched = bytes.Clone(data)
		}
		return patchEBMLSize(patched, offset, width, size)
	}
	if unknown {
		if err := patch(len(data)-len(segment)+4, len(segment)-4-len(payload), uint64(len(payload))); err != AudioOK {
			return nil, err
		}
	}
	for rest := payload; len(rest) > 0; {
		el, ok := readEBMLElement(rest)
		if !ok {
			return nil, AudioInvalid
		}
		used := el.size
		if el.unknown {
			if !bytes.Equal(el.id, clusterID) {
				return nil, AudioDurationUnverified
			}
			length, err := webmClusterLen(el.data)
			if err != AudioOK {
				return nil, err
			}
			if err := patch(len(data)-len(rest)+len(el.id), el.width, length); err != AudioOK {
				return nil, err
			}
			used = length
		}
		if used > uint64(len(el.data)) {
			return nil, AudioInvalid
		}
		rest = el.data[used:]
	}
	return patched, AudioOK
}
