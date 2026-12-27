package voice

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const GeminiLiveEndpointBase = "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"

const GeminiLiveVoiceModel = "gemini-transcribe-live-1"

var ErrLiveUnavailable = errors.New("voice live unavailable")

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
	if typ != websocket.MessageText && typ != websocket.MessageBinary {
		return "", ErrLiveUnavailable
	}
	return string(data), nil
}

func (l liveWSConn) Close() error { return l.c.CloseNow() }

func liveDialError(resp *http.Response, err error) error {
	var networkErr net.Error
	switch {
	case resp != nil:
		return fmt.Errorf("%w: dial: http %d", ErrLiveUnavailable, resp.StatusCode)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%w: dial: canceled", ErrLiveUnavailable)
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkErr) && networkErr.Timeout()):
		return fmt.Errorf("%w: dial: timeout", ErrLiveUnavailable)
	default:
		return fmt.Errorf("%w: dial: network", ErrLiveUnavailable)
	}
}

func dialGeminiLive(ctx context.Context, url, key string) (LiveConn, error) {
	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"X-Goog-Api-Key": {key}}})
	if err != nil {
		return nil, liveDialError(resp, err)
	}
	conn.SetReadLimit(geminiReplyBodyCap)
	return liveWSConn{c: conn}, nil
}

func liveSetupMessage(keywords []string, lang Language) (string, error) {
	raw, err := serdejson.Marshal(map[string]any{
		"setup": map[string]any{
			"model": "models/" + GeminiLiveVoiceModel,
			"generationConfig": map[string]any{
				"responseModalities": []string{"TEXT"},
				"temperature":        0,
			},
			"inputAudioTranscription": map[string]any{},
			"systemInstruction": map[string]any{
				"parts": []any{map[string]any{"text": lang.geminiPrompt(keywords)}},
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

const (
	liveDrainTimeout      = 1500 * time.Millisecond
	liveSilenceChunkBytes = 9600
	liveSilenceChunkCount = 2
	liveWriterFinishGrace = 2 * time.Second
)

func isPcmMime(mime string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mime)), "audio/pcm")
}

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
		InputTranscription *struct {
			Text string `json:"text" serde:"default"`
		} `json:"inputTranscription" serde:"default"`
		InterimInputTranscription *struct {
			Text string `json:"text" serde:"default"`
		} `json:"interimInputTranscription" serde:"default"`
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
	url, key, err := s.LiveEndpoint(ctx)
	if err != nil {
		for range chunks {
		}
		if errors.Is(err, ErrKey) {
			return "", fmt.Errorf("%w: endpoint: key", ErrLiveUnavailable)
		}
		return "", fmt.Errorf("%w: endpoint", ErrLiveUnavailable)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var conn LiveConn
	if s.LiveDial == nil {
		conn, err = dialGeminiLive(ctx, url, key)
	} else {
		conn, err = s.LiveDial(ctx, url, key)
		if err != nil {
			err = liveDialError(nil, err)
		}
	}
	if err != nil {
		for range chunks {
		}
		return "", err
	}
	defer func() { _ = conn.Close() }()
	var lang Language
	if s.Settings != nil {
		lang = s.Settings(ctx).Language
	}
	setup, err := liveSetupMessage(keywords, lang)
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
		defer func() {
			select {
			case reads <- readOut{err: ErrLiveUnavailable}:
			case <-ctx.Done():
			}
		}()
		defer gosafe.Recover("voice.StreamLive.read")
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
			defer gosafe.Recover("voice.StreamLive.write")
			for chunk := range chunks {
				msg, merr := liveAudioMessage(mime, chunk)
				if merr != nil || conn.WriteText(ctx, msg) != nil {
					return
				}
			}
			if isPcmMime(mime) {
				silence := make([]byte, liveSilenceChunkBytes)
				for i := 0; i < liveSilenceChunkCount; i++ {
					msg, merr := liveAudioMessage(mime, silence)
					if merr != nil || conn.WriteText(ctx, msg) != nil {
						return
					}
				}
			}
			_ = conn.WriteText(ctx, liveAudioStreamEndMessage)
		}()
	}
	var text strings.Builder
	var latestInterim string
	var usage *liveUsage
	ready := false
	streamEnded := false
	endedCh := writerDone
	var drainTimer *time.Timer
	var drainC <-chan time.Time
	armDrain := func() {
		if drainTimer == nil {
			drainTimer = time.NewTimer(liveDrainTimeout)
			drainC = drainTimer.C
			return
		}
		if !drainTimer.Stop() {
			select {
			case <-drainTimer.C:
			default:
			}
		}
		drainTimer.Reset(liveDrainTimeout)
	}
	defer func() {
		if drainTimer != nil {
			drainTimer.Stop()
		}
		if usage != nil && s.Spend != nil {
			if usage.PromptTokenCount > 0 || usage.CandidatesTokenCount > 0 || usage.ThoughtsTokenCount > 0 {
				in := usage.PromptTokenCount
				out := usage.CandidatesTokenCount + usage.ThoughtsTokenCount
				s.Spend.Record(context.WithoutCancel(ctx), "voice_input", GeminiLiveVoiceModel, &claudeapi.Usage{InputTokens: &in, OutputTokens: &out})
			}
		}
	}()
	hasText := func() bool {
		return strings.TrimSpace(text.String()) != "" || strings.TrimSpace(latestInterim) != ""
	}
readLoop:
	for {
		select {
		case <-endedCh:
			endedCh = nil
			streamEnded = true
			armDrain()
		case <-drainC:
			break readLoop
		case out := <-reads:
			if out.err != nil {
				if hasText() {
					break readLoop
				}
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
				endedCh = writerDone
			}
			if msg.ServerContent == nil {
				continue
			}
			sc := msg.ServerContent
			gotFinalInput := false
			gotTranscription := false
			if sc.ModelTurn != nil {
				for _, part := range sc.ModelTurn.Parts {
					if !part.Thought {
						text.WriteString(part.Text)
					}
				}
			} else if sc.OutputTranscription != nil {
				text.WriteString(sc.OutputTranscription.Text)
			}
			if sc.InputTranscription != nil {
				text.WriteString(sc.InputTranscription.Text)
				gotFinalInput = true
				gotTranscription = true
			}
			if sc.InterimInputTranscription != nil {
				latestInterim = sc.InterimInputTranscription.Text
				gotTranscription = true
			}
			if streamEnded && gotTranscription {
				armDrain()
			}
			if sc.TurnComplete || (streamEnded && gotFinalInput) {
				break readLoop
			}
		case <-ctx.Done():
			if hasText() {
				break readLoop
			}
			return "", ErrLiveUnavailable
		}
	}
	select {
	case <-writerDone:
	case <-time.After(liveWriterFinishGrace):
	}
	result := strings.TrimSpace(text.String())
	if result == "" {
		result = strings.TrimSpace(latestInterim)
	}
	if result == "" || len(result) > MaxTranscriptBytes {
		return "", ErrLiveUnavailable
	}
	creditwatch.RecordSuccess(creditwatch.ProviderGemini)
	return result, nil
}
