package composerdraft

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	DraftShownChars = 500
	clearSettleMS   = 700
	dialogMessage   = "bot 停在一個要人回答的對話框或選單，不是輸入框裡的草稿；請到「終端」處理（或重新啟動這顆 bot）。AG Man 不會替你按鍵。"
)

type Read struct {
	PaneID    string
	Source    string
	Format    string
	Text      string
	Revision  uint64
	Truncated bool
}

type Pane interface {
	ReadSnapshot(ctx context.Context, pane, source string, lines uint32) (Read, error)
	SendKeys(ctx context.Context, pane string, keys []string) error
	PaneSize(ctx context.Context, pane string) (cols uint32, ok bool, err error)
}

type Dialogs interface {
	AgentPromptReason(kind, plain string) (string, bool)
}

type Host interface {
	ProjectHostIsLocal(ctx context.Context, projectID string) (bool, error)
	LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool
	CodexHome(ctx context.Context, bot db.Bot) (string, bool)
}

type Service struct {
	Store       *db.CoreStore
	Files       ports.LocalFS
	Clock       ports.Clock
	Host        Host
	Dialogs     Dialogs
	Recognizers delivery.Recognizers
	OnRace      func(point, botID string)
}

func (s Service) race(point, botID string) {
	if s.OnRace != nil {
		s.OnRace(point, botID)
	}
}

func ClearKeysFor(kind string) []string {
	return clearKeys(kind)
}

func clearKeys(kind string) []string {
	switch kinds.Harness(kind) {
	case "claude", "codex", "grok":
		return []string{"ctrl+c"}
	}
	return nil
}

func canSubmit(kind string) bool {
	return kinds.Harness(kind) == "claude" || kind == "codex" || kind == "grok"
}

func Actions(kind string) []string {
	out := []string{}
	if canSubmit(kind) {
		out = append(out, "submit")
	}
	if clearKeys(kind) != nil {
		out = append(out, "clear")
	}
	return out
}

func Shown(draft string) (string, bool) {
	if utf8.RuneCountInString(draft) <= DraftShownChars {
		return draft, false
	}
	n := 0
	for i := range draft {
		if n == DraftShownChars {
			return draft[:i], true
		}
		n++
	}
	return draft, true
}

func DraftToken(runID, pane, draft string) string {
	h := sha256.New()
	h.Write([]byte("agents-manager:composer-draft:v1\x00"))
	var n [8]byte
	for _, part := range []string{runID, pane, draft} {
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		h.Write(n[:])
		h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sameDraft(expectToken, runID, pane, now string) bool {
	return DraftToken(runID, pane, now) == expectToken
}

func sameDraftPtr(expectToken, runID, pane string, now *string) bool {
	return now != nil && sameDraft(expectToken, runID, pane, *now)
}

func PaneOf(run db.Run) (string, bool) {
	if run.PaneID == nil {
		return "", false
	}
	p := strings.TrimSpace(*run.PaneID)
	return p, p != ""
}

func tokenFields(kind string, run db.Run, text string, truncated bool, full string) map[string]any {
	out := map[string]any{"draft": text, "draft_truncated": truncated, "draft_token": nil, "draft_actions": []string{}}
	if pane, ok := PaneOf(run); ok {
		out["draft_token"] = DraftToken(run.ID, pane, full)
		out["draft_actions"] = Actions(kind)
	}
	return out
}

func DraftFields(kind string, run db.Run, draft *string) map[string]any {
	if draft == nil {
		return map[string]any{"draft": nil, "draft_truncated": false, "draft_token": nil, "draft_actions": []string{}}
	}
	text, truncated := Shown(*draft)
	return tokenFields(kind, run, text, truncated, *draft)
}

func FullFields(kind string, run db.Run, draft string) map[string]any {
	return tokenFields(kind, run, draft, false, draft)
}

func stripLines(text string) string {
	lines := composer.Lines(text)
	for i, l := range lines {
		lines[i] = composer.StripANSI(l)
	}
	return strings.Join(lines, "\n")
}

func (s Service) BlockingDialog(kind, screen string) (code, message string, ok bool) {
	scoped := screen
	if kind == "codex" {
		scoped = composer.CodexMainConversation(screen)
	}
	plain := stripLines(scoped)
	if kind == "codex" {
		if code, hint, ok := CodexDialog(plain); ok {
			return code, hint, true
		}
	}
	if s.Dialogs == nil {
		return "dialog_open", dialogMessage, true
	}
	reason, ok := s.Dialogs.AgentPromptReason(kind, plain)
	if !ok {
		return "", "", false
	}
	return reason, dialogMessage, true
}

func notAttempted(runID, reason string, retry bool) *ports.LcError {
	if retry {
		return ports.NewLcConflict(reason, map[string]any{"run_id": runID, "reason": reason, "retryable": true, "sent": false})
	}
	return &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{"error": "delivery_unprovable", "reason": reason, "run_id": runID, "sent": false}}
}

func Unreadable(run db.Run) *ports.LcError {
	return notAttempted(run.ID, "composer_unreadable", true)
}

func Refusal(reason string, run db.Run, retryable bool, kind string, draft *string) *ports.LcError {
	extra := map[string]any{"run_id": run.ID, "retryable": retryable, "sent": false}
	for k, v := range DraftFields(kind, run, draft) {
		extra[k] = v
	}
	return ports.NewLcConflict(reason, extra)
}

func (s Service) notAComposer(kind string, run db.Run, read Read) *ports.LcError {
	code, message, ok := s.BlockingDialog(kind, read.Text)
	if !ok {
		return Unreadable(run)
	}
	return ports.NewLcConflict("dialog_open", map[string]any{"run_id": run.ID, "retryable": false, "sent": false, "dialog": code, "message": message})
}

func (s Service) ReadDraft(ctx context.Context, p Pane, pane, kind string) (composer.BoxState, *string, Read, error) {
	read, err := p.ReadSnapshot(ctx, pane, delivery.ScanSource, delivery.DeliverScanLines)
	if err != nil {
		return 0, nil, Read{}, err
	}
	if read.PaneID != pane || read.Source != delivery.ScanSource {
		return 0, nil, read, errors.New("pane.read returned pane " + read.PaneID + " while reading " + pane)
	}
	state := composer.BoxUnready
	if _, _, dialog := s.BlockingDialog(kind, read.Text); !dialog {
		state = s.Recognizers.BoxState(kind, read.Text)
	}
	var text *string
	if state == composer.BoxNonEmpty {
		if t, ok := composer.ComposerTextWhole(kind, read.Text); ok {
			text = &t
		}
	}
	return state, text, read, nil
}

func (s Service) Snapshot(ctx context.Context, p Pane, run db.Run, bot db.Bot) (map[string]any, error) {
	pane, ok := PaneOf(run)
	if !ok {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "pane"}
	}
	state, draft, read, err := s.ReadDraft(ctx, p, pane, bot.Kind)
	if err != nil {
		return nil, Unreadable(run)
	}
	code, text, dialog := s.BlockingDialog(bot.Kind, read.Text)
	label, fields := "unready", DraftFields(bot.Kind, run, nil)
	switch {
	case dialog:
		label = "dialog"
	case state == composer.BoxNonEmpty && draft != nil:
		label, fields = "draft", FullFields(bot.Kind, run, *draft)
	case state == composer.BoxEmpty:
		label = "empty"
	}
	body := map[string]any{"bot_id": bot.ID, "run_id": run.ID, "state": label, "busy": run.AgentStatus == "working"}
	for k, v := range fields {
		body[k] = v
	}
	if dialog {
		body["dialog"] = map[string]any{"code": code, "text": text}
	}
	return body, nil
}

func (s Service) WithDraft(ctx context.Context, p Pane, run db.Run, bot db.Bot, err error) error {
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "composer_busy" {
		return err
	}
	var draft *string
	if pane, ok := PaneOf(run); ok {
		if _, d, _, rerr := s.ReadDraft(ctx, p, pane, bot.Kind); rerr == nil {
			draft = d
		}
	}
	body := make(map[string]any, len(lc.Body)+4)
	for k, v := range lc.Body {
		body[k] = v
	}
	for k, v := range DraftFields(bot.Kind, run, draft) {
		body[k] = v
	}
	out := *lc
	out.Body = body
	return &out
}

func SameDraft(expectToken, runID, pane string, now *string) bool {
	return sameDraftPtr(expectToken, runID, pane, now)
}

func (s Service) NotAComposer(kind string, run db.Run, read Read) *ports.LcError {
	return s.notAComposer(kind, run, read)
}
