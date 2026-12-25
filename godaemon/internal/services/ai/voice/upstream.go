package voice

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ctxcut"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const (
	Endpoint           = "https://api.openai.com/v1/audio/transcriptions"
	Model              = "gpt-transcribe"
	Prompt             = "台灣軟體團隊的開發口述。中文以繁體書寫，英文名稱、指令與路徑保留原文。"
	UploadTimeout      = 30 * time.Second
	UpstreamTimeout    = 45 * time.Second
	MaxTranscriptBytes = 64 * 1024
)

type AudioFormat interface {
	Filename() string
	Mime() string
}

type UpstreamRequest struct {
	URL         string
	Key         string
	Body        []byte
	ContentType string
	Timeout     time.Duration
}

func NewUpstreamRequest(url, key string, audio []byte, format AudioFormat, keywords []string, lang Language) (UpstreamRequest, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	hint := lang.hint()
	fields := [][2]string{{"model", Model}, {"prompt", hint.prompt}}
	for _, code := range hint.codes {
		fields = append(fields, [2]string{"languages[]", code})
	}
	for _, f := range fields {
		if err := w.WriteField(f[0], f[1]); err != nil {
			return UpstreamRequest{}, ErrUpstream
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"; filename="`+format.Filename()+`"`)
	h.Set("Content-Type", format.Mime())
	part, err := w.CreatePart(h)
	if err != nil {
		return UpstreamRequest{}, ErrUpstream
	}
	if _, err := part.Write(audio); err != nil {
		return UpstreamRequest{}, ErrUpstream
	}
	for _, k := range keywords {
		if err := w.WriteField("keywords[]", k); err != nil {
			return UpstreamRequest{}, ErrUpstream
		}
	}
	if err := w.Close(); err != nil {
		return UpstreamRequest{}, ErrUpstream
	}
	return UpstreamRequest{URL: url, Key: key, Body: buf.Bytes(), ContentType: w.FormDataContentType(), Timeout: attemptTimeout}, nil
}

type sendOutcome struct {
	text    string
	err     error
	status  int
	billed  bool
	seconds *float64
}

func (u UpstreamRequest) Send(ctx context.Context, port ports.APIHTTPPort) (string, error) {
	out := u.send(ctx, port)
	return out.text, out.err
}

func (u UpstreamRequest) send(ctx context.Context, port ports.APIHTTPPort) sendOutcome {
	ctx, cancel := context.WithTimeout(ctx, u.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.URL, bytes.NewReader(u.Body))
	if err != nil {
		return sendOutcome{err: ErrUpstream}
	}
	req.Header.Set("Authorization", "Bearer "+u.Key)
	req.Header.Set("Content-Type", u.ContentType)
	resp, err := port.RoundTrip(req)
	if err != nil {
		return sendOutcome{err: transportError(ctx, err)}
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if resp.StatusCode == http.StatusTooManyRequests {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		if openai.ClassifyHTTP(resp.StatusCode, strings.ToValidUTF8(string(raw), "\uFFFD"), nil).Kind == openai.ErrClassInsufficientQuota {
			creditwatch.RecordExhausted(creditwatch.ProviderOpenAI)
			return sendOutcome{err: ErrNoCredits, status: status}
		}
		return sendOutcome{err: ErrRateLimited, status: status}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return sendOutcome{err: ErrUpstream, status: status}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxTranscriptBytes+1))
	if err != nil {
		return sendOutcome{err: transportError(ctx, err)}
	}
	if len(body) > MaxTranscriptBytes {
		return sendOutcome{err: ErrUpstream, status: status, billed: true}
	}
	var reply struct {
		Text  string `json:"text"`
		Usage *struct {
			Seconds *float64 `json:"seconds"`
		} `json:"usage"`
	}
	if serdejson.Unmarshal(body, &reply) != nil {
		return sendOutcome{err: ErrUpstream, status: status, billed: true}
	}
	out := sendOutcome{text: strings.TrimSpace(reply.Text), status: status, billed: true}
	if reply.Usage != nil {
		out.seconds = reply.Usage.Seconds
	}
	creditwatch.RecordSuccess(creditwatch.ProviderOpenAI)
	return out
}

func transportError(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctxcut.Err(ctx), context.DeadlineExceeded) {
		return ErrTimeout
	}
	return ErrUnconfirmed
}
