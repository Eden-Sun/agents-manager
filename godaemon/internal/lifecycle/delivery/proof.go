package delivery

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type ProofInputs struct {
	Kind           string
	HostIsLocal    bool
	Hooks          bool
	SessionID      *string
	TranscriptPath *string
	CodexLog       *string
	WaitedForLog   bool
	PaneCols       *uint32
	FreshRun       bool
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func isFile(ctx context.Context, files ports.LocalFS, path string) bool {
	st, err := files.Stat(ctx, path)
	return err == nil && st.Mode().IsRegular()
}

func freshClaudeLog(ctx context.Context, files ports.LocalFS, path, session string) (Proof, *Delivered) {
	proof := Proof{Kind: ProofTranscript, Format: LogClaude, Path: path, SessionID: session}
	st, err := files.Stat(ctx, path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		proof.AbsentAtBaseline = true
		return proof, nil
	case err != nil:
		return Proof{}, &Delivered{Kind: NotAttempted, Reason: "transcript_unreadable", Retry: true}
	case !st.Mode().IsRegular():
		return Proof{}, nil
	}
	return proof, nil
}

func ChooseProof(ctx context.Context, files ports.LocalFS, i ProofInputs, text string) (Proof, *Delivered) {
	if utf8.RuneCountInString(text) > MaxProvableChars {
		return Proof{}, &Delivered{Kind: NotAttempted, Reason: "prompt_too_long_to_prove"}
	}
	session, path := trimmed(i.SessionID), trimmed(i.TranscriptPath)
	if i.HostIsLocal {
		switch kinds.Harness(i.Kind) {
		case "claude", "agy":
			if i.FreshRun && kinds.Harness(i.Kind) == "claude" && session != "" && path != "" {
				proof, refused := freshClaudeLog(ctx, files, path, session)
				if refused != nil {
					return Proof{}, refused
				}
				if proof.Kind == ProofTranscript {
					return proof, nil
				}
			} else if session != "" && path != "" && isFile(ctx, files, path) {
				format := LogClaude
				if i.Kind == "agy" {
					format = LogAgy
				}
				return Proof{Kind: ProofTranscript, Format: format, Path: path, SessionID: session}, nil
			}
		case "codex":
			if session != "" {
				switch {
				case i.CodexLog != nil && isFile(ctx, files, *i.CodexLog):
					return Proof{Kind: ProofTranscript, Format: LogCodex, Path: *i.CodexLog, SessionID: session}, nil
				case !i.WaitedForLog:
					return Proof{}, &Delivered{Kind: NotAttempted, Reason: "codex_log_not_ready", Retry: true}
				}
			}
		}
	}
	markerCols := 0
	if m := EchoMarkers(i.Kind); len(m) > 0 {
		markerCols = utf8.RuneCountInString(m[0])
	}
	if markerCols > 0 && ProvableByEchoRow(text, markerCols, i.PaneCols) {
		return Proof{Kind: ProofEchoRow}, nil
	}
	if kinds.Harness(i.Kind) == "claude" && i.HostIsLocal && i.Hooks && (session == "" || path == "") {
		return Proof{}, &Delivered{Kind: NotAttempted, Reason: "transcript_not_ready", Retry: true}
	}
	return Proof{Kind: ProofUnverified}, nil
}

func ShouldRepaste(p Proof, boxEmpty, evidenceGrew bool) bool {
	return p.Kind != ProofUnverified && boxEmpty && !evidenceGrew
}
