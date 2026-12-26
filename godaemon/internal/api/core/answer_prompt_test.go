package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

type answerTerm struct {
	mu   sync.Mutex
	text string
}

func (f *answerTerm) ClientForRun(_ context.Context, _ db.Run) (TerminalClient, bool) {
	return f, true
}

func (f *answerTerm) PaneRead(_, _ string, _ uint32) (herdr.PaneRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return herdr.PaneRead{Text: f.text}, nil
}

func (f *answerTerm) PaneReadANSI(_, _ string, _ uint32) (herdr.PaneRead, error) {
	return f.PaneRead("", "", 0)
}

func (f *answerTerm) PaneSize(string) (herdr.LayoutPane, bool, error) {
	return herdr.LayoutPane{}, false, nil
}

func (f *answerTerm) set(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.text = text
}

type answerTypist struct {
	mu    sync.Mutex
	calls [][]string
	err   error
}

func (f *answerTypist) SendKeys(_ context.Context, _ string, keys []string, _ *string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.calls = append(f.calls, append([]string{}, keys...))
	return nil
}

func (f *answerTypist) SendTextRecorded(context.Context, string, string, bool, *string, bool) (*db.Message, error) {
	return nil, nil
}

type answerNotes struct {
	texts []string
}

func (f *answerNotes) InsertSystemNote(_ context.Context, _, text string) error {
	f.texts = append(f.texts, text)
	return nil
}

const answerScreen = "◇ Request user input Color — running (3s)\n\nWhich color do you prefer?\n\n⟩ 1. Red\n  2. Green\n  3. Blue\n  4. None of the above\n\n  Enter to select · ↑/↓ to move\n"

func answerEnv(t *testing.T, screen string) (*coreEnv, *answerTerm, *answerTypist, *answerNotes) {
	t.Helper()
	answers = newAnswerBook()
	e := newCoreEnv(t)
	e.bot("mgr", "ManagerBot", "mgr-tok")
	e.bot("exe", "ExecBot", "exe-tok")
	e.exec("UPDATE bots SET kind='muse' WHERE id='exe'")
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES ('conv-exe', 'exe', 't')")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('run-exe', 'exe', 'running', 'blocked', 'pane-exe', 'exe', 't')")
	term := &answerTerm{text: screen}
	typist := &answerTypist{}
	notes := &answerNotes{}
	e.rt.Terminal = term
	e.rt.Typist = typist
	e.rt.AnswerNotes = notes
	return e, term, typist, notes
}

func answerRequest(t *testing.T, e *coreEnv, method, body, botID string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/api/bots/"+botID+"/answer-prompt", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("id", botID)
	ctx := withPrincipal(r.Context(), auth.Principal{Kind: auth.Bot, BotID: "mgr"})
	w := httptest.NewRecorder()
	if method == http.MethodGet {
		answerPromptRoute(w, r.WithContext(ctx), e.rt)
	} else {
		answerPromptWrite(w, r.WithContext(ctx), e.rt)
	}
	return w
}

func answerFingerprint(t *testing.T, e *coreEnv) string {
	t.Helper()
	w := answerRequest(t, e, http.MethodGet, "", "exe")
	if w.Code != http.StatusOK {
		t.Fatalf("GET answer-prompt: %d %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["supported"] != true {
		t.Fatalf("not supported: %v", body)
	}
	fp, _ := body["fingerprint"].(string)
	if fp == "" {
		t.Fatalf("no fingerprint: %v", body)
	}
	return fp
}

func TestManagerAnswerSendsArrowsAndNotesOnce(t *testing.T) {
	e, _, typist, notes := answerEnv(t, answerScreen)
	fp := answerFingerprint(t, e)
	body, _ := json.Marshal(map[string]any{"option": 3, "fingerprint": fp})
	w := answerRequest(t, e, http.MethodPost, string(body), "exe")
	if w.Code != http.StatusOK {
		t.Fatalf("POST: %d %s", w.Code, w.Body.String())
	}
	if len(typist.calls) != 1 || strings.Join(typist.calls[0], ",") != "down,down,enter" {
		t.Fatalf("keys sent = %v", typist.calls)
	}
	if len(notes.texts) != 1 || !strings.Contains(notes.texts[0], "ManagerBot") || !strings.Contains(notes.texts[0], "Blue") {
		t.Fatalf("note = %v", notes.texts)
	}
	w = answerRequest(t, e, http.MethodPost, string(body), "exe")
	if w.Code != http.StatusConflict {
		t.Fatalf("repeat POST: %d %s", w.Code, w.Body.String())
	}
	if len(typist.calls) != 1 {
		t.Fatalf("repeat sent keys again: %v", typist.calls)
	}
}

func TestOnlyTheUserAnswersDuringAPhoneCall(t *testing.T) {
	e, _, typist, _ := answerEnv(t, answerScreen)
	e.rt.OnPhone = func(bot string) bool { return bot == "exe" }
	body, _ := json.Marshal(map[string]any{"option": 2, "fingerprint": answerFingerprint(t, e)})
	if w := answerRequest(t, e, http.MethodPost, string(body), "exe"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "phone_mode") || len(typist.calls) != 0 {
		t.Fatalf("%d %s, keys %v", w.Code, w.Body.String(), typist.calls)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/bots/exe/answer-prompt", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("id", "exe")
	w := httptest.NewRecorder()
	answerPromptWrite(w, r.WithContext(withPrincipal(r.Context(), auth.Principal{Kind: auth.User})), e.rt)
	if w.Code != http.StatusOK || len(typist.calls) != 1 {
		t.Fatalf("the user: %d %s, keys %v", w.Code, w.Body.String(), typist.calls)
	}
}

func TestManagerAnswerChangedQuestionSendsNothing(t *testing.T) {
	e, term, typist, _ := answerEnv(t, answerScreen)
	fp := answerFingerprint(t, e)
	term.set(strings.Replace(answerScreen, "Which color do you prefer?", "Which fruit do you prefer?", 1))
	body, _ := json.Marshal(map[string]any{"option": 1, "fingerprint": fp})
	w := answerRequest(t, e, http.MethodPost, string(body), "exe")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "question_changed") {
		t.Fatalf("changed: %d %s", w.Code, w.Body.String())
	}
	if len(typist.calls) != 0 {
		t.Fatalf("keys sent after change: %v", typist.calls)
	}
}

func TestManagerAnswerTextOptionAndRefusedScreenSendNothing(t *testing.T) {
	e, term, typist, _ := answerEnv(t, answerScreen)
	fp := answerFingerprint(t, e)
	body, _ := json.Marshal(map[string]any{"option": 4, "fingerprint": fp})
	w := answerRequest(t, e, http.MethodPost, string(body), "exe")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "option_requires_text") {
		t.Fatalf("text option: %d %s", w.Code, w.Body.String())
	}
	term.set("Please sign in\n❯ 1. Continue with Google\n  2. Continue with GitHub\n")
	w = answerRequest(t, e, http.MethodPost, string(body), "exe")
	if w.Code != http.StatusConflict {
		t.Fatalf("refused screen POST: %d %s", w.Code, w.Body.String())
	}
	w = answerRequest(t, e, http.MethodGet, "", "exe")
	if !strings.Contains(w.Body.String(), `"supported":false`) {
		t.Fatalf("refused screen GET: %s", w.Body.String())
	}
	if len(typist.calls) != 0 {
		t.Fatalf("keys sent: %v", typist.calls)
	}
}

func TestManagerAnswerRetryAfterSendFailureAndSameQuestionLater(t *testing.T) {
	e, term, typist, _ := answerEnv(t, answerScreen)
	fp := answerFingerprint(t, e)
	body, _ := json.Marshal(map[string]any{"option": 1, "fingerprint": fp})
	typist.err = errAnswerSendBoom
	w := answerRequest(t, e, http.MethodPost, string(body), "exe")
	if w.Code == http.StatusOK {
		t.Fatalf("failed send must not succeed: %s", w.Body.String())
	}
	typist.err = nil
	w = answerRequest(t, e, http.MethodPost, string(body), "exe")
	if w.Code != http.StatusOK || len(typist.calls) != 1 {
		t.Fatalf("retry after failure: %d keys=%v %s", w.Code, typist.calls, w.Body.String())
	}
	term.set("❯ hello\n")
	answerRequest(t, e, http.MethodGet, "", "exe")
	term.set(answerScreen)
	w = answerRequest(t, e, http.MethodPost, string(body), "exe")
	if w.Code != http.StatusOK || len(typist.calls) != 2 {
		t.Fatalf("same question in a later round: %d keys=%v %s", w.Code, typist.calls, w.Body.String())
	}
}

var errAnswerSendBoom = errors.New("send boom")

func TestManagerAnswerConcurrentCallsSendOnce(t *testing.T) {
	e, _, typist, _ := answerEnv(t, answerScreen)
	fp := answerFingerprint(t, e)
	menu, refusal := tuiprompts.ParseAnswerableMenu(answerScreen, "muse")
	if refusal != nil || menu.Fingerprint() != fp {
		t.Fatalf("fixture fingerprint mismatch: %v", refusal)
	}
	body, _ := json.Marshal(map[string]any{"option": 2, "fingerprint": fp})
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = answerRequest(t, e, http.MethodPost, string(body), "exe").Code
		}(i)
	}
	wg.Wait()
	okCount := 0
	for _, c := range codes {
		if c == http.StatusOK {
			okCount++
		}
	}
	if okCount != 1 || len(typist.calls) != 1 {
		t.Fatalf("codes=%v keys=%v", codes, typist.calls)
	}
}

func answerStateSizes() (locks, consumed int) {
	answers.mu.Lock()
	defer answers.mu.Unlock()
	return len(answers.locks), len(answers.consumed)
}

func TestManagerAnswerStateIsDroppedWhenRunsEnd(t *testing.T) {
	e, _, typist, _ := answerEnv(t, answerScreen)
	e.bot("other", "OtherBot", "other-tok")
	e.exec("UPDATE bots SET kind='muse' WHERE id='other'")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('run-other', 'other', 'running', 'blocked', 'pane-other', 'other', 't')")
	fp := answerFingerprint(t, e)
	body, _ := json.Marshal(map[string]any{"option": 1, "fingerprint": fp})
	for _, bot := range []string{"exe", "other"} {
		if w := answerRequest(t, e, http.MethodPost, string(body), bot); w.Code != http.StatusOK {
			t.Fatalf("POST %s: %d %s", bot, w.Code, w.Body.String())
		}
	}
	if w := answerRequest(t, e, http.MethodPost, string(body), "exe"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already_answered") {
		t.Fatalf("repeat POST must stay deduplicated: %d %s", w.Code, w.Body.String())
	}
	if locks, consumed := answerStateSizes(); locks != 0 || consumed != 2 {
		t.Fatalf("while runs live: locks=%d consumed=%d, want 0 and 2", locks, consumed)
	}
	e.exec("UPDATE runs SET state='exited', ended_at='t2' WHERE id='run-other'")
	if w := answerRequest(t, e, http.MethodPost, string(body), "exe"); w.Code != http.StatusConflict {
		t.Fatalf("repeat POST after another run ended: %d %s", w.Code, w.Body.String())
	}
	if locks, consumed := answerStateSizes(); locks != 0 || consumed != 1 {
		t.Fatalf("after run-other ended: locks=%d consumed=%d, want 0 and 1", locks, consumed)
	}
	e.exec("UPDATE runs SET state='exited', ended_at='t2' WHERE id='run-exe'")
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, agent_name, started_at) VALUES ('run-exe-2', 'exe', 'running', 'blocked', 'pane-exe', 'exe', 't3')")
	if w := answerRequest(t, e, http.MethodGet, "", "other"); w.Code != http.StatusNotFound {
		t.Fatalf("GET for a bot without a run: %d %s", w.Code, w.Body.String())
	}
	if locks, consumed := answerStateSizes(); locks != 0 || consumed != 0 {
		t.Fatalf("after every answered run ended: locks=%d consumed=%d, want 0 and 0", locks, consumed)
	}
	if w := answerRequest(t, e, http.MethodPost, string(body), "exe"); w.Code != http.StatusOK || len(typist.calls) != 3 {
		t.Fatalf("same question in the new run: %d keys=%v %s", w.Code, typist.calls, w.Body.String())
	}
}
