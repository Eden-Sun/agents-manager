package agy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	MaxSourceBytes    = 256 * 1024
	ChunkChars        = 5000
	KeepConversations = 200
	StateFile         = "agy-persona-state.json"
	HeaderNew         = "以下是 AG Man 為這顆 bot 設定的完整啟動指示（硬規則，效力同系統指示）。"
	HeaderReplace     = "以下是 AG Man 指示的新版本（人設或規則已更新）。這一版取代本對話先前注入的版本，以這一版為準。"
)

type Outcome struct {
	Reply    string
	HasReply bool
	Note     string
}

type stateEntry struct {
	Conversation string `json:"conversation"`
	Digest       string `json:"digest"`
}

type state struct {
	Conversations []stateEntry `json:"conversations"`
}

func LoadSource(path string) (string, bool, error) {
	if strings.TrimSpace(path) == "" {
		return "", false, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", false, fmt.Errorf("指示檔 %s 讀不到：%v", path, err)
	}
	if st.Size() > MaxSourceBytes {
		return "", false, fmt.Errorf("指示檔 %s 超過 256 KiB（%d bytes），未注入", path, st.Size())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false, fmt.Errorf("指示檔 %s 讀不到：%v", path, err)
	}
	text := string(b)
	if strings.TrimSpace(text) == "" {
		return "", false, nil
	}
	return text, true, nil
}

func Digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func Chunks(text string) []string {
	chars := []rune(text)
	var out []string
	start := 0
	for start < len(chars) {
		end := min(start+ChunkChars, len(chars))
		cut := end
		if end != len(chars) {
			for i := end - start - 1; i >= 0; i-- {
				if chars[start+i] == '\n' {
					if i >= ChunkChars/2 {
						cut = start + i + 1
					}
					break
				}
			}
		}
		out = append(out, string(chars[start:cut]))
		start = cut
	}
	return out
}

func step(text string) map[string]any {
	return map[string]any{"systemMessage": map[string]any{"systemMessage": text}}
}

func instructionSteps(header, text string) []any {
	steps := []any{step(header)}
	for _, c := range Chunks(text) {
		steps = append(steps, step(c))
	}
	return steps
}

func conversationID(payload map[string]any) (string, bool) {
	s, ok := payload["conversationId"].(string)
	s = strings.TrimSpace(s)
	return s, ok && s != ""
}

func stateFilePath(source string) string {
	return filepath.Join(filepath.Dir(source), StateFile)
}

func readState(path string) state {
	var s state
	b, err := os.ReadFile(path)
	if err != nil {
		return state{}
	}
	if json.Unmarshal(b, &s) != nil {
		return state{}
	}
	return s
}

func writeState(path string, s state) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%d", StateFile, os.Getpid()))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func remember(s *state, conversation, digest string) (string, bool) {
	var previous string
	had := false
	for i, e := range s.Conversations {
		if e.Conversation == conversation {
			previous = e.Digest
			had = true
			s.Conversations = append(s.Conversations[:i], s.Conversations[i+1:]...)
			break
		}
	}
	s.Conversations = append(s.Conversations, stateEntry{Conversation: conversation, Digest: digest})
	if excess := len(s.Conversations) - KeepConversations; excess > 0 {
		s.Conversations = s.Conversations[excess:]
	}
	return previous, had
}

func Reply(event string, payload map[string]any, source, model string) Outcome {
	switch event {
	case "SessionStart":
		return sessionStart(payload, source, model)
	case "PreInvocation":
		return preInvocation(payload, source)
	}
	return Outcome{}
}

func injectReply(steps []any) string {
	return encodeJSON(map[string]any{"injectSteps": steps})
}

func sessionStart(payload map[string]any, source, model string) Outcome {
	steps := []any{AttributionStep(model)}
	var note string
	text, ok, err := LoadSource(source)
	switch {
	case err != nil:
		note = fmt.Sprintf("%v；只注入 Co-Authored-By", err)
	case ok:
		if conv, hasConv := conversationID(payload); hasConv && source != "" {
			path := stateFilePath(source)
			s := readState(path)
			remember(&s, conv, Digest(text))
			if werr := writeState(path, s); werr != nil {
				note = fmt.Sprintf("agy 指示的注入紀錄寫不進去：%v", werr)
			}
		}
		steps = append(steps, instructionSteps(HeaderNew, text)...)
	}
	return Outcome{Reply: injectReply(steps), HasReply: true, Note: note}
}

func preInvocation(payload map[string]any, source string) Outcome {
	text, ok, err := LoadSource(source)
	if err != nil {
		return Outcome{Note: err.Error()}
	}
	if !ok {
		return Outcome{}
	}
	conv, hasConv := conversationID(payload)
	if !hasConv || source == "" {
		return Outcome{}
	}
	digest := Digest(text)
	path := stateFilePath(source)
	s := readState(path)
	for _, e := range s.Conversations {
		if e.Conversation == conv && e.Digest == digest {
			return Outcome{}
		}
	}
	_, had := remember(&s, conv, digest)
	if werr := writeState(path, s); werr != nil {
		return Outcome{Note: fmt.Sprintf("agy 指示的注入紀錄寫不進去，這一回合不注入：%v", werr)}
	}
	header := HeaderNew
	if had {
		header = HeaderReplace
	}
	return Outcome{Reply: injectReply(instructionSteps(header, text)), HasReply: true}
}
