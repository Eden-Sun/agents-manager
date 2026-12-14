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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const GeminiVoiceModel = "gemini-4-hydrogen"

const GeminiPrompt = "台灣軟體團隊的開發口述。中文以繁體書寫，英文名稱、指令與路徑保留原文。只輸出轉錄文字，不要加任何說明。"

const geminiReplyBodyCap = MaxTranscriptBytes + 1024*1024

var attemptTimeout = UpstreamTimeout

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
		aac, err := mp4ToAacADTS(audio)
		if err != nil {
			return nil, "", err
		}
		return aac, "audio/aac", nil
	}
	return nil, "", FromAudio(AudioUnsupported)
}

func mp4ToAacADTS(audio []byte) ([]byte, error) {
	_, patched, err := Sniff(audio)
	if err != nil {
		return nil, FromAudio(AudioInvalid)
	}
	d, err := demuxMp4(patched)
	if err != nil {
		return nil, FromAudio(AudioInvalid)
	}
	if d.tail != nil || len(d.tracks) != 1 {
		return nil, FromAudio(AudioUnsupported)
	}
	track := d.tracks[0]
	if !track.audio || track.codec != codecAAC || !track.aacOK {
		return nil, FromAudio(AudioUnsupported)
	}
	return aacToADTS(track, d.packets)
}

func aacToADTS(track demuxTrack, packets []demuxPacket) ([]byte, error) {
	rateIndex := -1
	for i, rate := range aacRates {
		if rate == track.aacRate {
			rateIndex = i
		}
	}
	if rateIndex < 0 || track.channels == 0 || track.channels > 7 {
		return nil, FromAudio(AudioUnsupported)
	}
	channels := byte(track.channels)
	profile := byte(1)
	var out bytes.Buffer
	for _, p := range packets {
		if p.track != track.id {
			return nil, FromAudio(AudioUnsupported)
		}
		frameLen := len(p.data) + 7
		if len(p.data) == 0 || frameLen > 8191 {
			return nil, FromAudio(AudioUnsupported)
		}
		header := []byte{
			0xFF, 0xF1,
			(profile << 6) | byte(rateIndex<<2) | (channels >> 2),
			((channels & 3) << 6) | byte((frameLen>>11)&1),
			byte((frameLen >> 3) & 0xFF),
			byte(((frameLen & 7) << 5) | 0x1F),
			0xFC,
		}
		out.Write(header)
		out.Write(p.data)
	}
	if out.Len() == 0 {
		return nil, FromAudio(AudioUnsupported)
	}
	return out.Bytes(), nil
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
	packets := []oggPacket{{data: head, flushAfter: true}, {data: tags, flushAfter: true}}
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
	data       []byte
	samples    uint64
	flushAfter bool
}

func oggMux(packets []oggPacket) []byte {
	const serial = 0x41476d76
	type seg struct {
		data    []byte
		end     bool
		samples uint64
	}
	var out bytes.Buffer
	var pageSegs []seg
	var granule int64
	sequence := uint32(0)
	continued := false
	flush := func(last bool) {
		if len(pageSegs) == 0 {
			return
		}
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
		if !pageSegs[len(pageSegs)-1].end {
			g = -1
		}
		header := make([]byte, 27)
		copy(header, []byte("OggS"))
		header[4] = 0
		header[5] = flags
		binary.LittleEndian.PutUint64(header[6:14], uint64(g))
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
		continued = len(pageSegs[len(pageSegs)-1].data) == 255
		pageSegs = pageSegs[:0]
	}
	for pi, p := range packets {
		rest := p.data
		for len(rest) >= 255 {
			pageSegs = append(pageSegs, seg{data: rest[:255]})
			rest = rest[255:]
			if len(pageSegs) == 255 {
				flush(false)
			}
		}
		pageSegs = append(pageSegs, seg{data: rest, end: true, samples: p.samples})
		if len(pageSegs) == 255 {
			flush(false)
		}
		granule += int64(p.samples)
		if p.flushAfter && pi < len(packets)-1 {
			flush(false)
		}
	}
	flush(true)
	return out.Bytes()
}

type geminiRequest struct {
	URL    string
	Key    string
	Body   []byte
	Record func(model string, usage *claudeapi.Usage)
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
		"generationConfig": map[string]any{
			"temperature": 0,
			"thinkingConfig": map[string]any{
				"thinkingBudget": 0,
			},
		},
	})
	if err != nil {
		return geminiRequest{}, ErrUpstream
	}
	return geminiRequest{URL: url, Key: key, Body: body}, nil
}

func (g geminiRequest) send(ctx context.Context, port ports.APIHTTPPort) sendOutcome {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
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
	if status < 200 || status > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		failure := claudeapi.GeminiFailure(status, resp.Header.Get("Retry-After"), raw)
		switch failure.Kind {
		case claudeapi.KindNoCredits:
			return sendOutcome{err: ErrNoCredits, status: status}
		case claudeapi.KindRateLimited:
			return sendOutcome{err: ErrRateLimited, status: status}
		case claudeapi.KindAuth:
			return sendOutcome{err: ErrKey, status: status}
		case claudeapi.KindDisabled, claudeapi.KindNoKey, claudeapi.KindBudget, claudeapi.KindServer,
			claudeapi.KindTimeout, claudeapi.KindNetwork, claudeapi.KindRejected, claudeapi.KindBadResponse,
			claudeapi.KindOpenAINotConfigured, claudeapi.KindGeminiNotConfigured, claudeapi.KindBadConfig,
			claudeapi.KindCancelled:
			if status == http.StatusBadRequest {
				return sendOutcome{err: FromAudio(AudioInvalid), status: status}
			}
			return sendOutcome{err: ErrUpstream, status: status}
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, geminiReplyBodyCap+1))
	if err != nil {
		return sendOutcome{err: transportError(ctx, err)}
	}
	if len(body) > geminiReplyBodyCap {
		return sendOutcome{err: ErrUpstream}
	}
	var reply struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text" serde:"default"`
					Thought bool   `json:"thought" serde:"default"`
				} `json:"parts" serde:"default"`
			} `json:"content" serde:"default"`
			FinishReason string `json:"finishReason" serde:"default"`
		} `json:"candidates" serde:"default"`
		UsageMetadata struct {
			PromptTokenCount     int64 `json:"promptTokenCount" serde:"default"`
			CandidatesTokenCount int64 `json:"candidatesTokenCount" serde:"default"`
			ThoughtsTokenCount   int64 `json:"thoughtsTokenCount" serde:"default"`
		} `json:"usageMetadata" serde:"default"`
	}
	if serdejson.Unmarshal(body, &reply) != nil {
		return sendOutcome{err: ErrUpstream}
	}
	if g.Record != nil {
		md := reply.UsageMetadata
		if md.PromptTokenCount > 0 || md.CandidatesTokenCount > 0 || md.ThoughtsTokenCount > 0 {
			in := md.PromptTokenCount
			out := md.CandidatesTokenCount + md.ThoughtsTokenCount
			g.Record(GeminiVoiceModel, &claudeapi.Usage{InputTokens: &in, OutputTokens: &out})
		}
	}
	if len(reply.Candidates) == 0 {
		return sendOutcome{err: ErrUpstream}
	}
	cand := reply.Candidates[0]
	if cand.FinishReason != "STOP" {
		return sendOutcome{err: ErrUpstream}
	}
	var sb strings.Builder
	for _, part := range cand.Content.Parts {
		if part.Thought {
			continue
		}
		sb.WriteString(part.Text)
	}
	text := strings.TrimSpace(sb.String())
	if text == "" || len(text) > MaxTranscriptBytes {
		return sendOutcome{err: ErrUpstream}
	}
	creditwatch.RecordSuccess(creditwatch.ProviderGemini)
	return sendOutcome{text: text, status: status}
}
