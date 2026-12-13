package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const GeminiVoiceModel = "gemini-4-hydrogen"

const GeminiPrompt = "台灣軟體團隊的開發口述。中文以繁體書寫，英文名稱、指令與路徑保留原文。只輸出轉錄文字，不要加任何說明。"

func geminiAudio(format AudioFormat, audio []byte) ([]byte, string, error) {
	f, ok := format.(Format)
	if !ok {
		return nil, "", FromAudio(AudioUnsupported)
	}
	switch f {
	case FormatOgg:
		return audio, "audio/ogg", nil
	case FormatWebm:
		ogg, err := remuxWebmToOgg(audio)
		if err != nil {
			return nil, "", err
		}
		return ogg, "audio/ogg", nil
	case FormatMp4:
		return nil, "", FromAudio(AudioUnsupported)
	}
	return nil, "", FromAudio(AudioUnsupported)
}

func remuxWebmToOgg(audio []byte) ([]byte, error) {
	_, patched, err := Sniff(audio)
	if err != nil {
		return nil, FromAudio(AudioInvalid)
	}
	d, err := demuxWebm(patched)
	if err != nil {
		return nil, FromAudio(AudioInvalid)
	}
	if d.tail != nil || len(d.tracks) != 1 {
		return nil, FromAudio(AudioUnsupported)
	}
	track := d.tracks[0]
	if !track.audio || track.codec != codecOpus {
		return nil, FromAudio(AudioUnsupported)
	}
	channels := track.channels
	if channels == 0 {
		channels = 1
	}
	if channels > 2 {
		return nil, FromAudio(AudioUnsupported)
	}
	head := make([]byte, 0, 19)
	head = append(head, []byte("OpusHead")...)
	head = append(head, 1, byte(channels))
	var u16 [2]byte
	binary.LittleEndian.PutUint16(u16[:], 0)
	head = append(head, u16[:]...)
	var u32 [4]byte
	binary.LittleEndian.PutUint32(u32[:], OpusRate)
	head = append(head, u32[:]...)
	head = append(head, 0, 0, 0)
	tags := make([]byte, 0, 12)
	tags = append(tags, []byte("OpusTags")...)
	tags = append(tags, make([]byte, 8)...)
	packets := []oggPacket{{data: head}, {data: tags}}
	for _, p := range d.packets {
		if p.track != track.id {
			return nil, FromAudio(AudioUnsupported)
		}
		samples, ok := OpusSamples(p.data)
		if !ok {
			return nil, FromAudio(AudioInvalid)
		}
		packets = append(packets, oggPacket{data: p.data, samples: samples})
	}
	return oggMux(packets), nil
}

type oggPacket struct {
	data    []byte
	samples uint64
}

func oggMux(packets []oggPacket) []byte {
	const serial = 0x41476d76
	type seg struct {
		data    []byte
		end     bool
		samples uint64
	}
	var segs []seg
	for _, p := range packets {
		rest := p.data
		for len(rest) >= 255 {
			segs = append(segs, seg{data: rest[:255]})
			rest = rest[255:]
		}
		segs = append(segs, seg{data: rest, end: true, samples: p.samples})
	}
	var out bytes.Buffer
	var pageSegs []seg
	var granule int64
	sequence := uint32(0)
	continued := false
	flush := func(last bool) {
		var flags byte
		if sequence == 0 {
			flags |= 2
		}
		if continued {
			flags |= 1
		}
		if last {
			flags |= 4
		}
		g := granule
		if len(pageSegs) == 0 || !pageSegs[len(pageSegs)-1].end {
			g = -1
		}
		header := make([]byte, 27)
		copy(header, []byte("OggS"))
		header[4] = 0
		header[5] = flags
		binary.LittleEndian.PutUint64(header[8:16], uint64(g))
		binary.LittleEndian.PutUint32(header[14:18], serial)
		binary.LittleEndian.PutUint32(header[18:22], sequence)
		table := make([]byte, len(pageSegs))
		var payload bytes.Buffer
		for i, s := range pageSegs {
			table[i] = byte(len(s.data))
			payload.Write(s.data)
		}
		header[26] = byte(len(pageSegs))
		crc := oggCRC(0, header[:22])
		crc = oggCRC(crc, []byte{0, 0, 0, 0})
		crc = oggCRC(crc, header[26:])
		crc = oggCRC(crc, table)
		crc = oggCRC(crc, payload.Bytes())
		binary.LittleEndian.PutUint32(header[22:26], crc)
		out.Write(header)
		out.Write(table)
		out.Write(payload.Bytes())
		sequence++
		continued = len(pageSegs) > 0 && len(pageSegs[len(pageSegs)-1].data) == 255
		pageSegs = pageSegs[:0]
	}
	for _, s := range segs {
		pageSegs = append(pageSegs, s)
		if s.end {
			granule += int64(s.samples)
		}
		if len(pageSegs) == 255 {
			flush(false)
		}
	}
	flush(true)
	return out.Bytes()
}

type geminiRequest struct {
	URL  string
	Key  string
	Body []byte
}

func newGeminiRequest(url, key string, audio []byte, mime string, keywords []string) (geminiRequest, error) {
	text := GeminiPrompt
	if len(keywords) > 0 {
		text += "\n關鍵字提示：" + strings.Join(keywords, "、")
	}
	body, err := serdejson.Marshal(map[string]any{
		"contents": []any{
			map[string]any{
				"parts": []any{
					map[string]any{"text": text},
					map[string]any{"inlineData": map[string]any{
						"mimeType": mime,
						"data":     base64.StdEncoding.EncodeToString(audio),
					}},
				},
			},
		},
	})
	if err != nil {
		return geminiRequest{}, ErrUpstream
	}
	return geminiRequest{URL: url, Key: key, Body: body}, nil
}

func (g geminiRequest) send(ctx context.Context, port ports.APIHTTPPort) sendOutcome {
	ctx, cancel := context.WithTimeout(ctx, UpstreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.URL, bytes.NewReader(g.Body))
	if err != nil {
		return sendOutcome{err: ErrUpstream}
	}
	req.Header.Set("x-goog-api-key", g.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := port.RoundTrip(req)
	if err != nil {
		return sendOutcome{err: transportError(ctx, err)}
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status == http.StatusTooManyRequests {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		text := strings.ToLower(strings.ToValidUTF8(string(raw), "�"))
		if strings.Contains(text, "resource_exhausted") || strings.Contains(text, "quota") {
			creditwatch.RecordExhausted(creditwatch.ProviderGemini)
			return sendOutcome{err: ErrNoCredits, status: status}
		}
		return sendOutcome{err: ErrRateLimited, status: status}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return sendOutcome{err: ErrKey, status: status}
	}
	if status == http.StatusBadRequest {
		return sendOutcome{err: FromAudio(AudioInvalid), status: status}
	}
	if status < 200 || status > 299 {
		return sendOutcome{err: ErrUpstream, status: status}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxTranscriptBytes+4096))
	if err != nil {
		return sendOutcome{err: transportError(ctx, err)}
	}
	var reply struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if serdejson.Unmarshal(body, &reply) != nil || len(reply.Candidates) == 0 {
		return sendOutcome{err: ErrUpstream, status: status}
	}
	var sb strings.Builder
	for _, part := range reply.Candidates[0].Content.Parts {
		sb.WriteString(part.Text)
	}
	text := strings.TrimSpace(sb.String())
	if len(text) > MaxTranscriptBytes {
		return sendOutcome{err: ErrUpstream, status: status}
	}
	creditwatch.RecordSuccess(creditwatch.ProviderGemini)
	return sendOutcome{text: text, status: status}
}
