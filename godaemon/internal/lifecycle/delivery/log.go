package delivery

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/pastedcontent"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func LogUserText(format LogFormat, line string) (string, bool) {
	switch format {
	case LogClaude:
		return transcriptread.UserText(line)
	case LogCodex:
		return codexrollout.CodexUserText(line)
	case LogAgy:
		return agy.UserText(line)
	}
	return "", false
}

func TranscriptLen(ctx context.Context, files ports.LocalFS, path string) (uint64, error) {
	st, err := files.Stat(ctx, path)
	if err != nil {
		return 0, err
	}
	return uint64(st.Size()), nil
}

func LogHitsSince(ctx context.Context, files ports.LocalFS, format LogFormat, path string, offset uint64, text string) (int, error) {
	buf, err := transcriptread.ReadSince(ctx, files, path, int64(offset), "transcript")
	if err != nil {
		return 0, err
	}
	hits := 0
	for _, line := range rustLines(string(buf)) {
		t, ok := LogUserText(format, line)
		if !ok {
			continue
		}
		var ours bool
		switch format {
		case LogClaude:
			ours = pastedcontent.IsSent(t, text)
		case LogCodex:
			ours = t == text
		case LogAgy:
			ours = strings.TrimSpace(t) == strings.TrimSpace(text)
		}
		if ours {
			hits++
		}
	}
	return hits, nil
}

func ProofHits(ctx context.Context, files ports.LocalFS, proof Proof, offset uint64, text string) (int, error) {
	hits, err := LogHitsSince(ctx, files, proof.Format, proof.Path, offset, text)
	if proof.AbsentAtBaseline && errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	return hits, err
}

type SessionMatch int

const (
	SessionSame SessionMatch = iota
	SessionChanged
	SessionUnavailable
)

func SameSession(ctx context.Context, store *db.CoreStore, runID string, proof Proof) SessionMatch {
	if proof.Kind != ProofTranscript {
		return SessionSame
	}
	var run *db.Run
	if err := store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil {
		return SessionUnavailable
	}
	if run == nil {
		return SessionChanged
	}
	sameID := run.NativeSessionID != nil && *run.NativeSessionID == proof.SessionID
	samePath := true
	if proof.Format != LogCodex {
		samePath = run.TranscriptPath != nil && *run.TranscriptPath == proof.Path
	}
	if sameID && samePath {
		return SessionSame
	}
	return SessionChanged
}
