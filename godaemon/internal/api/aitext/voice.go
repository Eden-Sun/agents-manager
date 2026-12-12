package aitext

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/voice"
)

const maxRequestIDBytes = 36

func postTranscription(rt *Runtime, user bool, w http.ResponseWriter, r *http.Request) {
	out := rt.Voice.Transcribe(r.Context(), user, r.PathValue("id"), func(context.Context) (string, []byte, error) {
		return readUpload(w, r)
	})
	if out.Err != nil {
		var failed voice.Error
		if !errors.As(out.Err, &failed) {
			failed = voice.ErrUpstream
		}
		writeSorted(w, failed.Status, failed.Body())
		return
	}
	raw, err := serdejson.Marshal(out.Transcript)
	writeRaw(w, http.StatusOK, raw, err)
}

func readUpload(w http.ResponseWriter, r *http.Request) (string, []byte, error) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
		return "", nil, voice.ErrInvalidUpload
	}
	conn := http.NewResponseController(w)
	if conn.SetReadDeadline(time.Now().Add(voice.UploadTimeout)) == nil {
		defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	}
	return readForm(multipart.NewReader(http.MaxBytesReader(w, r.Body, voice.MaxMultipartBytes), params["boundary"]))
}

func readForm(form *multipart.Reader) (string, []byte, error) {
	var id string
	var audio []byte
	hasID, hasAudio := false, false
	for {
		part, err := form.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", nil, formError(err)
		}
		name, file, hasFile := partNames(part)
		switch {
		case name == "request_id" && !hasID && !hasFile:
			raw, err := readPart(part, maxRequestIDBytes, voice.ErrInvalidRequestID)
			if err != nil {
				return "", nil, err
			}
			if id, err = voice.ParseID(raw); err != nil {
				return "", nil, err
			}
			hasID = true
		case name == "audio" && !hasAudio && file != "":
			if audio, err = readPart(part, voice.MaxAudioBytes, voice.ErrAudioTooLarge); err != nil {
				return "", nil, err
			}
			hasAudio = true
		default:
			return "", nil, voice.ErrInvalidUpload
		}
	}
	if !hasID || !hasAudio {
		return "", nil, voice.ErrInvalidUpload
	}
	return id, audio, nil
}

func partNames(part *multipart.Part) (name, file string, hasFile bool) {
	disposition, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil || disposition != "form-data" {
		return "", "", false
	}
	file, hasFile = params["filename"]
	return params["name"], file, hasFile
}

func readPart(part *multipart.Part, limit int, tooLarge voice.Error) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(part, int64(limit)+1))
	switch {
	case len(raw) > limit:
		return nil, tooLarge
	case err != nil:
		return nil, formError(err)
	}
	return raw, nil
}

func formError(err error) error {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		return voice.ErrAudioTooLarge
	}
	return voice.ErrInvalidUpload
}
