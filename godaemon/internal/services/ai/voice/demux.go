package voice

import (
	"math"
	"math/big"
)

type codec int

const (
	codecOther codec = iota
	codecOpus
	codecAAC
)

type demuxTrack struct {
	id        uint64
	audio     bool
	codec     codec
	timeNumer uint64
	timeDenom uint64
	aacFrames uint64
	aacRate   uint32
	aacOK     bool
	channels  uint64
}

type demuxPacket struct {
	track uint64
	pts   int64
	dur   uint64
	data  []byte
}

type demuxed struct {
	tracks  []demuxTrack
	packets []demuxPacket
	tail    error
}

func ValidateAudio(b []byte) (Format, error) {
	format, patched, err := Sniff(b)
	if err != nil {
		return 0, err
	}
	var d demuxed
	switch format {
	case FormatOgg:
		d, err = demuxOgg(patched)
	case FormatMp4:
		d, err = demuxMp4(patched)
	case FormatWebm:
		d, err = demuxWebm(patched)
	}
	if err != nil {
		return 0, err
	}
	return format, checkDuration(format, d)
}

func checkDuration(format Format, d demuxed) error {
	if len(d.tracks) != 1 {
		return AudioUnsupported
	}
	track := d.tracks[0]
	want := codecOpus
	if format == FormatMp4 {
		want = codecAAC
	}
	if !track.audio || track.codec != want {
		return AudioUnsupported
	}
	if track.timeNumer == 0 || track.timeDenom == 0 {
		return AudioDurationUnverified
	}
	if want == codecAAC && !track.aacOK {
		return AudioUnsupported
	}
	limit := MaxPackets
	if want == codecAAC {
		limit = MaxAACPackets
	}
	var total uint64
	var rate uint32
	start, end := big.NewInt(math.MaxInt64), big.NewInt(math.MinInt64)
	numer := new(big.Int).SetUint64(track.timeNumer)
	maxSpan := new(big.Int).Mul(new(big.Int).SetUint64(track.timeDenom), big.NewInt(MaxAudioSeconds))
	for n, p := range d.packets {
		if n+1 > limit {
			return AudioDurationUnverified
		}
		if p.track != track.id {
			return AudioUnsupported
		}
		var samples uint64
		var r uint32
		if want == codecAAC {
			if len(p.data) == 0 {
				return AudioInvalid
			}
			samples, r = track.aacFrames, track.aacRate
		} else {
			s, ok := OpusSamples(p.data)
			if !ok {
				return AudioInvalid
			}
			samples, r = s, OpusRate
		}
		if r == 0 || (rate != 0 && rate != r) {
			return AudioDurationUnverified
		}
		rate = r
		total += samples
		pts := big.NewInt(p.pts)
		if pts.Cmp(start) < 0 {
			start = pts
		}
		if e := new(big.Int).Add(pts, new(big.Int).SetUint64(p.dur)); e.Cmp(end) > 0 {
			end = e
		}
		span := new(big.Int).Mul(new(big.Int).Sub(end, start), numer)
		if total > MaxAudioSeconds*uint64(r) || span.Cmp(maxSpan) > 0 {
			return AudioTooLong
		}
	}
	if d.tail != nil {
		return d.tail
	}
	if total == 0 {
		return AudioEmpty
	}
	return nil
}

func ValidateFormat(b []byte) (AudioFormat, error) {
	f, err := ValidateAudio(b)
	if err != nil {
		return nil, err
	}
	return f, nil
}
