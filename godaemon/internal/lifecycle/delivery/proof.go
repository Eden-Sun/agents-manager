package delivery

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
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

func ChooseProof(ctx context.Context, files ports.LocalFS, i ProofInputs, text string) (Proof, *Delivered) {
	if utf8.RuneCountInString(text) > MaxProvableChars {
		return Proof{}, &Delivered{Kind: NotAttempted, Reason: "prompt_too_long_to_prove"}
	}
	session, path := trimmed(i.SessionID), trimmed(i.TranscriptPath)
	if i.HostIsLocal {
		switch i.Kind {
		case "claude", kinds.MuseClaude, "agy":
			if session != "" && path != "" && isFile(ctx, files, path) {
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
