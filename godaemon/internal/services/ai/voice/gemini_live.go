package voice

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const GeminiLiveEndpointBase = "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.Glob"

const GeminiLiveVoiceModel = "gemini-transcribe-live-1"

var ErrLiveUnavailable = errors.New("voice live unavailable")

func GeminiLiveURL(key string) string {
	return GeminiLiveEndpointBase + "?key=" + url.QueryEscape(key)
}

type LiveConn interface {
	WriteText(ctx context.Context, text string) error
	ReadText(ctx context.Context) (string, error)
	Close() error
}

type liveWSConn struct{ c *websocket.Conn }

func (l liveWSConn) WriteText(ctx context.Context, text string) error {
	return l.c.Write(ctx, websocket.MessageText, []byte(text))
}

func (l liveWSConn) ReadText(ctx context.Context) (string, error) {
	typ, data, err := l.c.Read(ctx)
	if err != nil {
		return "", err
	}
	if typ != websocket.MessageText {
		return "", ErrLiveUnavailable
	}
	return string(data), nil
}

func (l liveWSConn) Close() error { return l.c.CloseNow() }

func dialGeminiLive(ctx context.Context, url string) (LiveConn, error) {
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(geminiReplyBodyCap)
	return liveWSConn{c: conn}, nil
}

func geminiPromptText(keywords []string) string {
	text := GeminiPrompt
	if len(keywords) > 0 {
		text += "\n關鍵字提示：" + strings.Join(keywords, "、")
	}
	return text
}

func liveSetupMessage(keywords []string) (string, error) {
	raw, err := serdejson.Marshal(map[string]any{
		"setup": map[string]any{
			"model": "models/" + GeminiLiveVoiceModel,
			"generationConfig": map[string]any{
				"responseModalities": []string{"TEXT"},
				"temperature":        0,
			},
			"systemInstruction": map[string]any{
				"parts": []any{map[string]any{"text": geminiPromptText(keywords)}},
			},
		},
	})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func liveAudioMessage(mime string, chunk []byte) (string, error) {
	raw, err := serdejson.Marshal(map[string]any{
		"realtimeInput": map[string]any{
			"audio": map[string]any{
				"mimeType": mime,
				"data":     base64.StdEncoding.EncodeToString(chunk),
			},
		},
	})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

const liveAudioStreamEndMessage = `{"realtimeInput":{"audioStreamEnd":true}}`

type liveUsage struct {
	PromptTokenCount     int64 `json:"promptTokenCount" serde:"default"`
	CandidatesTokenCount int64 `json:"candidatesTokenCount" serde:"default"`
	ThoughtsTokenCount   int64 `json:"thoughtsTokenCount" serde:"default"`
}

type liveServerMessage struct {
	SetupComplete *struct{} `json:"setupComplete" serde:"default"`
	Error         *struct {
		Code    int    `json:"code" serde:"default"`
		Message string `json:"message" serde:"default"`
	} `json:"error" serde:"default"`
	ServerContent *struct {
		ModelTurn *struct {
			Parts []struct {
				Text    string `json:"text" serde:"default"`
				Thought bool   `json:"thought" serde:"default"`
			} `json:"parts" serde:"default"`
		} `json:"modelTurn" serde:"default"`
		OutputTranscription *struct {
			Text string `json:"text" serde:"default"`
		} `json:"outputTranscription" serde:"default"`
		TurnComplete bool `json:"turnComplete" serde:"default"`
	} `json:"serverContent" serde:"default"`
	UsageMetadata *liveUsage `json:"usageMetadata" serde:"default"`
}

func (s *Service) StreamLive(ctx context.Context, mime string, keywords []string, chunks <-chan []byte) (string, error) {
	if s.LiveEndpoint == nil {
		return "", ErrLiveUnavailable
	}
	if strings.TrimSpace(mime) == "" {
		mime = "audio/webm"
	}
	url, _, err := s.LiveEndpoint(ctx)
	if err != nil {
		for range chunks {
		}
		return "", ErrLiveUnavailable
	}
	dial := s.LiveDial
	if dial == nil {
		dial = dialGeminiLive
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn, err := dial(ctx, url)
	if err != nil {
		for range chunks {
		}
		return "", ErrLiveUnavailable
	}
	defer func() { _ = conn.Close() }()
	setup, err := liveSetupMessage(keywords)
	if err != nil {
		for range chunks {
		}
		return "", ErrLiveUnavailable
	}
	if err := conn.WriteText(ctx, setup); err != nil {
		for range chunks {
		}
		return "", ErrLiveUnavailable
	}
	type readOut struct {
		text string
		err  error
	}
	reads := make(chan readOut, 1)
	go func() {
		for {
			text, err := conn.ReadText(ctx)
			select {
			case reads <- readOut{text: text, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	writerDone := make(chan struct{})
	startWriter := func() {
		go func() {
			defer close(writerDone)
			for chunk := range chunks {
				msg, merr := liveAudioMessage(mime, chunk)
				if merr != nil || conn.WriteText(ctx, msg) != nil {
					return
				}
			}
			_ = conn.WriteText(ctx, liveAudioStreamEndMessage)
		}()
	}
	var text strings.Builder
	var usage *liveUsage
	ready := false
readLoop:
	for {
		select {
		case out := <-reads:
			if out.err != nil {
				return "", ErrLiveUnavailable
			}
			var msg liveServerMessage
			if serdejson.Unmarshal([]byte(out.text), &msg) != nil {
				continue
			}
			if msg.Error != nil {
				return "", ErrLiveUnavailable
			}
			if msg.UsageMetadata != nil {
				usage = msg.UsageMetadata
			}
			if !ready {
				if msg.SetupComplete == nil && msg.ServerContent == nil {
					continue
				}
				ready = true
				startWriter()
			}
			if msg.ServerContent == nil {
				continue
			}
			sc := msg.ServerContent
			if sc.ModelTurn != nil {
				for _, part := range sc.ModelTurn.Parts {
					if !part.Thought {
						text.WriteString(part.Text)
					}
				}
			} else if sc.OutputTranscription != nil {
				text.WriteString(sc.OutputTranscription.Text)
			}
			if sc.TurnComplete {
				break readLoop
			}
		case <-ctx.Done():
			return "", ErrLiveUnavailable
		}
	}
	<-writerDone
	result := strings.TrimSpace(text.String())
	if result == "" || len(result) > MaxTranscriptBytes {
		return "", ErrLiveUnavailable
	}
	if usage != nil && s.Spend != nil {
		if usage.PromptTokenCount > 0 || usage.CandidatesTokenCount > 0 || usage.ThoughtsTokenCount > 0 {
			in := usage.PromptTokenCount
			out := usage.CandidatesTokenCount + usage.ThoughtsTokenCount
			s.Spend.Record(ctx, "voice_input", GeminiLiveVoiceModel, &claudeapi.Usage{InputTokens: &in, OutputTokens: &out})
		}
	}
	creditwatch.RecordSuccess(creditwatch.ProviderGemini)
	return result, nil
}
