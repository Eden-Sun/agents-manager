package voice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	MaxMultipartBytes  = MaxAudioBytes + 16*1024
	upstreamTimeout    = 45 * time.Second
	resultTTL          = 120 * time.Second
	maxTranscriptBytes = 64 * 1024
	Endpoint           = "https://api.openai.com/v1/audio/transcriptions"
	Model              = "gpt-transcribe"
	Prompt             = "台灣軟體團隊的開發口述。中文以繁體書寫，英文名稱、指令與路徑保留原文。"

	insertRequestSQL   = "INSERT INTO voice_transcription_requests (request_id, fingerprint) VALUES (?, ?) ON CONFLICT (request_id) DO NOTHING"
	completeRequestSQL = "UPDATE voice_transcription_requests SET completed=1 WHERE request_id=? AND fingerprint=? AND completed=0"
	storedRequestSQL   = "SELECT fingerprint, completed FROM voice_transcription_requests WHERE request_id=?"
	botSQL             = "SELECT name, project_id FROM bots WHERE id=? AND deleted_at IS NULL"
)

type Error struct {
	Status int
	Reason string
}

func (e *Error) Error() string { return e.Reason }

func (e *Error) Body() []byte {
	raw, _ := serdejson.Marshal(struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}{e.Reason, e.Reason})
	return raw
}

var (
	ErrInvalidUpload    = &Error{http.StatusBadRequest, "invalid_voice_upload"}
	ErrInvalidRequestID = &Error{http.StatusBadRequest, "invalid_request_id"}
	ErrAudioTooLarge    = &Error{http.StatusRequestEntityTooLarge, "audio_too_large"}
	ErrUserOnly         = &Error{http.StatusForbidden, "user_only"}
	ErrDisabled         = &Error{http.StatusServiceUnavailable, "voice_disabled"}
	ErrBusy             = &Error{http.StatusConflict, "voice_busy"}
	ErrInProgress       = &Error{http.StatusConflict, "transcription_in_progress"}
	ErrIDConflict       = &Error{http.StatusConflict, "request_id_conflict"}
	ErrUnconfirmed      = &Error{http.StatusConflict, "transcription_unconfirmed"}
	ErrExpired          = &Error{http.StatusGone, "transcription_expired"}
	ErrStorage          = &Error{http.StatusServiceUnavailable, "voice_storage_unavailable"}
	ErrKey              = &Error{http.StatusServiceUnavailable, "voice_key_unavailable"}
	ErrTimeout          = &Error{http.StatusGatewayTimeout, "transcription_timeout"}
	ErrUpstream         = &Error{http.StatusBadGateway, "transcription_upstream_error"}
	ErrRateLimited      = &Error{http.StatusTooManyRequests, "transcription_rate_limited"}
	ErrBotNotFound      = &Error{http.StatusNotFound, "bot_not_found"}
	errEmptyAudio       = &Error{http.StatusBadRequest, "empty_audio"}
	errInvalidAudio     = &Error{http.StatusBadRequest, "invalid_audio"}
	errUnsupportedAudio = &Error{http.StatusUnsupportedMediaType, "unsupported_audio_format"}
	errAudioTooLong     = &Error{http.StatusUnprocessableEntity, "audio_too_long"}
	errAudioUnverified  = &Error{http.StatusUnprocessableEntity, "audio_duration_unverified"}
)

func audioError(e AudioError) *Error {
	switch e {
	case AudioOK:
		return nil
	case AudioEmpty:
		return errEmptyAudio
	case AudioTooLarge:
		return ErrAudioTooLarge
	case AudioInvalid:
		return errInvalidAudio
	case AudioUnsupported:
		return errUnsupportedAudio
	case AudioTooLong:
		return errAudioTooLong
	case AudioDurationUnverified:
		return errAudioUnverified
	}
	return errInvalidAudio
}

type Transcript struct {
	RequestID string `json:"request_id"`
	Text      string `json:"text"`
}

type Settings struct {
	Enabled bool
	KeyFile string
}

type Keys interface {
	ReadKey(ctx context.Context, path string) (string, error)
}

type outcome struct {
	transcript Transcript
	err        *Error
}

type cached struct {
	fingerprint [32]byte
	expires     time.Time
	outcome     outcome
}

type admission struct {
	id          string
	fingerprint [32]byte
}

type Service struct {
	Store    *db.CoreStore
	HTTP     ports.APIHTTPPort
	Settings func(ctx context.Context) Settings
	Keys     Keys
	Validate func(audio []byte) (Format, AudioError)
	Spawn    func(run func(ctx context.Context))
	Closed   func() bool
	Endpoint string
	Timeout  time.Duration

	uploads sync.Mutex
	mu      sync.Mutex
	active  *admission
	results map[string]cached
}

func Unverified(audio []byte) (Format, AudioError) {
	format, _, err := Container(audio)
	if err != AudioOK {
		return format, err
	}
	return format, AudioDurationUnverified
}

func (s *Service) closed() bool { return s.Closed != nil && s.Closed() }

func (s *Service) replay(id string, fingerprint [32]byte) (outcome, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, c := range s.results {
		if !c.expires.After(now) {
			delete(s.results, key)
		}
	}
	if c, ok := s.results[id]; ok {
		if c.fingerprint == fingerprint {
			return c.outcome, true
		}
		return outcome{err: ErrIDConflict}, true
	}
	if s.active != nil && s.active.id == id {
		if s.active.fingerprint == fingerprint {
			return outcome{err: ErrInProgress}, true
		}
		return outcome{err: ErrIDConflict}, true
	}
	return outcome{}, false
}

func (s *Service) stored(ctx context.Context, id string, fingerprint [32]byte) (*Error, *Error) {
	var saved []byte
	var completed, found bool
	err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, storedRequestSQL, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(&saved, &completed); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	switch {
	case err != nil:
		return nil, ErrStorage
	case !found:
		return nil, nil
	case !bytes.Equal(saved, fingerprint[:]):
		return ErrIDConflict, nil
	case completed:
		return ErrExpired, nil
	}
	return ErrUnconfirmed, nil
}

func (s *Service) exec(ctx context.Context, query string, args ...any) (int64, error) {
	var n int64
	err := s.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func (s *Service) Transcribe(ctx context.Context, user bool, botID string, upload func(ctx context.Context) (string, []byte, *Error)) (Transcript, *Error) {
	if !user {
		return Transcript{}, ErrUserOnly
	}
	if !s.Settings(ctx).Enabled {
		return Transcript{}, ErrDisabled
	}
	if !s.uploads.TryLock() {
		return Transcript{}, ErrBusy
	}
	release := sync.OnceFunc(s.uploads.Unlock)
	defer release()
	botName, projectLabel, lookup := s.subject(ctx, botID)
	if lookup != nil {
		return Transcript{}, lookup
	}
	id, audio, bad := upload(ctx)
	if bad != nil {
		return Transcript{}, bad
	}
	hash := sha256.New()
	hash.Write([]byte(botID))
	hash.Write([]byte{0})
	hash.Write(audio)
	var fingerprint [32]byte
	copy(fingerprint[:], hash.Sum(nil))

	if out, ok := s.replay(id, fingerprint); ok {
		return out.transcript, out.err
	}
	saved, failed := s.stored(ctx, id, fingerprint)
	if failed != nil {
		return Transcript{}, failed
	}
	if saved != nil {
		if out, ok := s.replay(id, fingerprint); ok {
			return out.transcript, out.err
		}
		return Transcript{}, saved
	}
	s.mu.Lock()
	if s.active != nil {
		s.mu.Unlock()
		return Transcript{}, ErrBusy
	}
	s.active = &admission{id: id, fingerprint: fingerprint}
	s.mu.Unlock()
	words := Keywords(botName, projectLabel)
	release()
	done := make(chan outcome, 1)
	s.Spawn(func(ctx context.Context) {
		transcript, err := s.run(ctx, id, fingerprint, audio, words)
		s.mu.Lock()
		s.active = nil
		s.mu.Unlock()
		done <- outcome{transcript, err}
	})
	select {
	case out := <-done:
		return out.transcript, out.err
	case <-ctx.Done():
		return Transcript{}, ErrUnconfirmed
	}
}

func (s *Service) subject(ctx context.Context, botID string) (string, string, *Error) {
	var name, projectID, label string
	found := false
	err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, botSQL, botID)
		if err != nil {
			return err
		}
		if rows.Next() {
			found = true
			err = rows.Scan(&name, &projectID)
		}
		if err = errors.Join(err, rows.Err(), rows.Close()); err != nil || !found {
			return err
		}
		project, err := db.ProjectByID(ctx, q, projectID)
		if found = err == nil && project != nil && project.DeletedAt == nil; found {
			label = project.Label
		}
		return err
	})
	if err != nil {
		return "", "", ErrStorage
	}
	if !found {
		return "", "", ErrBotNotFound
	}
	return name, label, nil
}

func (s *Service) cache(id string, fingerprint [32]byte, out outcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.results == nil {
		s.results = map[string]cached{}
	}
	s.results[id] = cached{fingerprint: fingerprint, expires: time.Now().Add(resultTTL), outcome: out}
}

func (s *Service) run(ctx context.Context, id string, fingerprint [32]byte, audio []byte, words []string) (Transcript, *Error) {
	validate := s.Validate
	if validate == nil {
		validate = Unverified
	}
	format, invalid := validate(audio)
	if invalid != AudioOK {
		return Transcript{}, audioError(invalid)
	}
	settings := s.Settings(ctx)
	if !settings.Enabled {
		return Transcript{}, ErrDisabled
	}
	key, err := s.Keys.ReadKey(ctx, settings.KeyFile)
	if err != nil {
		return Transcript{}, ErrKey
	}
	body, contentType, err := upstreamBody(audio, format, words)
	if err != nil {
		return Transcript{}, ErrUpstream
	}
	if s.closed() {
		return Transcript{}, ErrDisabled
	}
	inserted, err := s.exec(ctx, insertRequestSQL, id, fingerprint[:])
	if err != nil {
		return Transcript{}, ErrStorage
	}
	if inserted == 0 {
		saved, failed := s.stored(ctx, id, fingerprint)
		if failed != nil {
			return Transcript{}, failed
		}
		if saved == nil {
			saved = ErrStorage
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if c, ok := s.results[id]; ok && c.expires.After(time.Now()) {
			if c.fingerprint == fingerprint {
				return c.outcome.transcript, c.outcome.err
			}
			return Transcript{}, ErrIDConflict
		}
		return Transcript{}, saved
	}
	if s.closed() {
		return Transcript{}, ErrUnconfirmed
	}
	out := outcome{}
	text, failed := s.send(ctx, key, body, contentType)
	if failed != nil {
		out.err = failed
	} else if updated, err := s.exec(ctx, completeRequestSQL, id, fingerprint[:]); err != nil || updated != 1 {
		out.err = ErrStorage
	} else {
		out.transcript = Transcript{RequestID: id, Text: text}
	}
	s.cache(id, fingerprint, out)
	return out.transcript, out.err
}

func upstreamBody(audio []byte, format Format, words []string) ([]byte, string, error) {
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	fields := [][2]string{{"model", Model}, {"prompt", Prompt}, {"languages[]", "zh-tw"}, {"languages[]", "en"}}
	for _, f := range fields {
		if err := form.WriteField(f[0], f[1]); err != nil {
			return nil, "", err
		}
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, format.Filename()))
	header.Set("Content-Type", format.Mime())
	part, err := form.CreatePart(header)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(audio); err != nil {
		return nil, "", err
	}
	for _, word := range words {
		if err := form.WriteField("keywords[]", word); err != nil {
			return nil, "", err
		}
	}
	if err := form.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), form.FormDataContentType(), nil
}

func transport(err error) *Error {
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return ErrTimeout
	}
	return ErrUnconfirmed
}

func (s *Service) send(ctx context.Context, key string, body []byte, contentType string) (string, *Error) {
	limit := s.Timeout
	if limit == 0 {
		limit = upstreamTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	endpoint := s.Endpoint
	if endpoint == "" {
		endpoint = Endpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", ErrUpstream
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", contentType)
	resp, err := s.HTTP.RoundTrip(req)
	if err != nil {
		return "", transport(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return "", ErrRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", ErrUpstream
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTranscriptBytes+1))
	if err != nil {
		return "", transport(err)
	}
	if len(raw) > maxTranscriptBytes {
		return "", ErrUpstream
	}
	var reply struct {
		Text *string `json:"text"`
	}
	if serdejson.Unmarshal(raw, &reply) != nil || reply.Text == nil {
		return "", ErrUpstream
	}
	return strings.TrimSpace(*reply.Text), nil
}

func ReadUpload(r *http.Request) (string, []byte, *Error) {
	r.Body = http.MaxBytesReader(nil, r.Body, MaxMultipartBytes)
	form, err := r.MultipartReader()
	if err != nil {
		return "", nil, ErrInvalidUpload
	}
	failure := func(err error) *Error {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return ErrAudioTooLarge
		}
		return ErrInvalidUpload
	}
	var id string
	var audio []byte
	var haveID, haveAudio bool
	for {
		part, err := form.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", nil, failure(err)
		}
		switch name := part.FormName(); {
		case name == "request_id" && !haveID && part.FileName() == "":
			raw, err := io.ReadAll(io.LimitReader(part, 37))
			if err != nil {
				return "", nil, failure(err)
			}
			parsed, ok := ParseID(raw)
			if !ok {
				return "", nil, ErrInvalidRequestID
			}
			id, haveID = parsed, true
		case name == "audio" && !haveAudio && part.FileName() != "":
			raw, err := io.ReadAll(io.LimitReader(part, MaxAudioBytes+1))
			if err != nil {
				return "", nil, failure(err)
			}
			if len(raw) > MaxAudioBytes {
				return "", nil, ErrAudioTooLarge
			}
			audio, haveAudio = raw, true
		default:
			return "", nil, ErrInvalidUpload
		}
	}
	if !haveID || !haveAudio {
		return "", nil, ErrInvalidUpload
	}
	return id, audio, nil
}

func hexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func ParseID(raw []byte) (string, bool) {
	if len(raw) != 36 || raw[14] != '4' || !strings.ContainsRune("89ab", rune(raw[19]|0x20)) {
		return "", false
	}
	for i, c := range raw {
		dash := i == 8 || i == 13 || i == 18 || i == 23
		if dash != (c == '-') || (!dash && !hexDigit(c)) {
			return "", false
		}
	}
	return strings.ToLower(string(raw)), true
}

func asciiLower(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'A' && c <= 'Z' {
			return c + 'a' - 'A'
		}
		return c
	}, s)
}

func Keywords(bot, project string) []string {
	var words []string
	for _, name := range []string{bot, project, "herdr", "AG Man", "SQLite", "m4p"} {
		word := strings.TrimSpace(name)
		lower := asciiLower(word)
		secret := slices.ContainsFunc([]string{"sk-", "api_key", "token=", "bearer ", "password", "secret"}, func(s string) bool { return strings.Contains(lower, s) })
		if word == "" || len([]rune(word)) > 48 || strings.ContainsFunc(name, unicode.IsControl) || strings.ContainsAny(word, `<>/\`) || secret ||
			slices.ContainsFunc(words, func(w string) bool { return asciiLower(w) == lower }) {
			continue
		}
		words = append(words, word)
	}
	return words
}
