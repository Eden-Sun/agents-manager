package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/openai"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ctxcut"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const (
	Endpoint        = "https://api.openai.com/v1/audio/speech"
	Instructions    = "用台灣口音的繁體中文自然朗讀；英文名稱、指令與路徑照原文念。"
	UpstreamTimeout = 90 * time.Second
	MaxAudioBytes   = 16 << 20
	instructModel   = "gpt-4o-mini-tts"
)

type request struct {
	Model          string  `json:"model"`
	Input          string  `json:"input"`
	Voice          string  `json:"voice"`
	Speed          float64 `json:"speed"`
	ResponseFormat string  `json:"response_format"`
	Instructions   string  `json:"instructions,omitempty"`
}

func send(ctx context.Context, port ports.APIHTTPPort, url, key string, cfg Settings, text string) ([]byte, bool, error) {
	body := request{Model: cfg.Model, Input: text, Voice: cfg.Voice, Speed: cfg.Speed, ResponseFormat: "mp3"}
	if cfg.Model == instructModel {
		body.Instructions = Instructions
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, false, ErrUpstream
	}
	ctx, cancel := context.WithTimeout(ctx, UpstreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, false, ErrUpstream
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	transport := func(err error) error {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctxcut.Err(ctx), context.DeadlineExceeded) {
			return ErrTimeout
		}
		return ErrUpstream
	}
	resp, err := port.RoundTrip(req)
	if err != nil {
		return nil, true, transport(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		if openai.ClassifyHTTP(resp.StatusCode, strings.ToValidUTF8(string(raw), "�"), nil).Kind == openai.ErrClassInsufficientQuota {
			creditwatch.RecordExhausted(creditwatch.ProviderOpenAI)
			return nil, false, ErrNoCredits
		}
		return nil, false, ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, false, ErrUpstream
	}
	audio, err := io.ReadAll(io.LimitReader(resp.Body, MaxAudioBytes+1))
	if err != nil {
		return nil, true, transport(err)
	}
	if len(audio) == 0 || len(audio) > MaxAudioBytes {
		return nil, true, ErrUpstream
	}
	creditwatch.RecordSuccess(creditwatch.ProviderOpenAI)
	return audio, true, nil
}
