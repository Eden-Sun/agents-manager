package pendingquestion

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func ask(id, question string) string {
	s, _ := serdejson.MarshalString(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{
		"type": "tool_use", "id": id, "name": "AskUserQuestion",
		"input": map[string]any{"questions": []any{map[string]any{"question": question, "header": "連線方式", "multiSelect": false,
			"options": []any{map[string]any{"label": "內網 http (Recommended)", "description": "流量留在 VPC"}, map[string]any{"label": "公網 https", "description": "拿掉白名單"}}}}},
	}}}})
	return s
}

func answer(id string) string {
	s, _ := serdejson.MarshalString(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "User answered"}}}})
	return s
}

func sidechain(entry string) string {
	v, _ := serdejson.DecodeAny(entry)
	m := v.(map[string]any)
	m["isSidechain"] = true
	s, _ := serdejson.MarshalString(m)
	return s
}

func question(t *testing.T, input any, ok bool) string {
	t.Helper()
	if !ok {
		t.Fatal("expected a pending question")
	}
	return input.(map[string]any)["questions"].([]any)[0].(map[string]any)["question"].(string)
}

func TestAnUnansweredQuestionIsReadFromTheTranscript(t *testing.T) {
	log := strings.Join([]string{"{broken first line cut by the tail read", ask("t1", "prod console 連 prod RPA 要走哪條路？")}, "\n")
	got, ok := PendingAsk(log)
	if question(t, got, ok) != "prod console 連 prod RPA 要走哪條路？" {
		t.Fatal(got)
	}
	label := got.(map[string]any)["questions"].([]any)[0].(map[string]any)["options"].([]any)[1].(map[string]any)["label"]
	if label != "公網 https" {
		t.Fatal(label)
	}
}

func TestAnAnsweredQuestionIsNotPending(t *testing.T) {
	if got, ok := PendingAsk(strings.Join([]string{ask("t1", "舊題"), answer("t1")}, "\n")); ok || got != nil {
		t.Fatal(got)
	}
	got, ok := PendingAsk(strings.Join([]string{ask("t1", "舊題"), answer("t1"), ask("t2", "新題")}, "\n"))
	if question(t, got, ok) != "新題" {
		t.Fatal(got)
	}
}

func TestTheEntryCarriesTheToolUseID(t *testing.T) {
	id, input, ok := PendingAskEntry(strings.Join([]string{ask("t1", "舊題"), answer("t1"), ask("t2", "舊題")}, "\n"))
	if id != "t2" {
		t.Fatal(id)
	}
	if question(t, input, ok) != "舊題" {
		t.Fatal(input)
	}
}

func TestAResultForAnotherToolDoesNotAnswerTheQuestion(t *testing.T) {
	if _, ok := PendingAsk(strings.Join([]string{ask("t1", "還在等"), answer("other-tool")}, "\n")); !ok {
		t.Fatal("still pending")
	}
}

func TestSidechainQuestionsDoNotReplaceOrAnswerMainlineQuestions(t *testing.T) {
	mainline := ask("main", "主線問題")
	got, ok := PendingAsk(strings.Join([]string{mainline, sidechain(ask("side", "旁支問題"))}, "\n"))
	if question(t, got, ok) != "主線問題" {
		t.Fatal(got)
	}
	got, ok = PendingAsk(strings.Join([]string{mainline, sidechain(answer("main"))}, "\n"))
	if question(t, got, ok) != "主線問題" {
		t.Fatal(got)
	}
}

func TestEmptyQuestionsAndOtherShapesAreNotPending(t *testing.T) {
	empty := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{"questions":[]}}]}}`
	other := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"questions":[1]}}]}}`
	summary := `{"type":"summary","message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{"questions":[1]}}]}}`
	for _, log := range []string{empty, other, summary, ""} {
		if _, _, ok := PendingAskEntry(log); ok {
			t.Fatalf("%q", log)
		}
	}
	if id, _, ok := PendingAskEntry(ask("t1", "q") + "\r\n"); !ok || id != "t1" {
		t.Fatal("CRLF lines are read like Rust str::lines")
	}
}

func TestASlowOrFailingRemoteReadIsNone(t *testing.T) {
	block := func(ctx context.Context) (string, bool, error) {
		<-ctx.Done()
		return "", false, ctx.Err()
	}
	if s, ok := Bounded(context.Background(), appstate.NewBackground(), 20*time.Millisecond, block); ok || s != "" {
		t.Fatal("timeout")
	}
	if s, ok := Bounded(context.Background(), appstate.NewBackground(), RemoteReadTimeout, func(context.Context) (string, bool, error) {
		return "", false, errors.New("ssh: connection reset")
	}); ok || s != "" {
		t.Fatal("error")
	}
	if s, ok := Bounded(context.Background(), appstate.NewBackground(), RemoteReadTimeout, func(context.Context) (string, bool, error) { return "x", true, nil }); !ok || s != "x" {
		t.Fatal(s)
	}
}

type fakeHost struct {
	host       string
	hostErr    error
	allowed    bool
	local      map[string]string
	remote     string
	remoteOK   bool
	remoteErr  error
	remoteMax  int64
	localMax   int64
	remoteCall int
	deadline   time.Duration
}

func (f *fakeHost) BotHost(context.Context, string) (string, error) { return f.host, f.hostErr }
func (f *fakeHost) LocalTranscriptAllowed(context.Context, db.Bot, string) bool {
	return f.allowed
}
func (f *fakeHost) ReadLocalTail(_ context.Context, path string, max int64) (string, bool) {
	f.localMax = max
	s, ok := f.local[path]
	return s, ok
}
func (f *fakeHost) RemotePendingTail(ctx context.Context, _ db.Bot, _ db.Run, _ string, max int64) (string, bool, error) {
	f.remoteCall++
	f.remoteMax = max
	if at, ok := ctx.Deadline(); ok {
		f.deadline = time.Until(at)
	}
	return f.remote, f.remoteOK, f.remoteErr
}

func TestQuestionPendingComparesTheUnansweredToolUseID(t *testing.T) {
	ctx := context.Background()
	path := "/t/s.jsonl"
	run := db.Run{ID: "r", TranscriptPath: &path}
	log := ask("t1", "q")
	local := &fakeHost{host: "local", allowed: true, local: map[string]string{path: log}}
	if !QuestionPending(ctx, appstate.NewBackground(), local, db.Bot{ID: "b"}, run, "t1") || local.localMax != TailBytes {
		t.Fatal("the local transcript tail carries the pending question")
	}
	if QuestionPending(ctx, appstate.NewBackground(), local, db.Bot{ID: "b"}, run, "t2") {
		t.Fatal("another tool use id is not pending")
	}
	local.allowed = false
	if QuestionPending(ctx, appstate.NewBackground(), local, db.Bot{ID: "b"}, run, "t1") {
		t.Fatal("a transcript outside the allowed roots is not read")
	}
	local.allowed = true
	if QuestionPending(ctx, appstate.NewBackground(), local, db.Bot{ID: "b"}, db.Run{ID: "r"}, "t1") {
		t.Fatal("no transcript path, no question")
	}
	for _, host := range []string{"local", "mac_builder"} {
		unknown := &fakeHost{host: host, hostErr: errors.New("db"), allowed: true, local: map[string]string{path: log}, remote: log, remoteOK: true}
		if QuestionPending(ctx, appstate.NewBackground(), unknown, db.Bot{ID: "b"}, run, "t1") || unknown.remoteCall != 0 || unknown.localMax != 0 {
			t.Fatalf("a bot whose host cannot be looked up is not pending and nothing is read: %s", host)
		}
	}
	remote := &fakeHost{host: "mac_builder", remote: log, remoteOK: true}
	if !QuestionPending(ctx, appstate.NewBackground(), remote, db.Bot{ID: "b"}, run, "t1") || remote.remoteMax != TailBytes {
		t.Fatal("a remote run reads the pending tail")
	}
	if remote.deadline <= 4*time.Second || remote.deadline > 5*time.Second {
		t.Fatalf("the remote read is bounded by REMOTE_READ_TIMEOUT so a request never hangs on ssh: %v", remote.deadline)
	}
	remote.remoteErr = errors.New("ssh")
	if QuestionPending(ctx, appstate.NewBackground(), remote, db.Bot{ID: "b"}, run, "t1") {
		t.Fatal("a failing remote read is not pending")
	}
	answered := &fakeHost{host: "local", allowed: true, local: map[string]string{path: log + "\n" + answer("t1")}}
	if QuestionPending(ctx, appstate.NewBackground(), answered, db.Bot{ID: "b"}, run, "t1") {
		t.Fatal("an answered question is not pending")
	}
}

func TestTheTailAndTimeoutMatchRust(t *testing.T) {
	if TailBytes != 512*1024 || RemoteReadTimeout != 5*time.Second {
		t.Fatalf("TAIL_BYTES is 512 KiB and REMOTE_READ_TIMEOUT is 5s: %d %v", TailBytes, RemoteReadTimeout)
	}
}

func TestAPIRequestRecordsAfterTheQuestionDoNotHideOrAnswerIt(t *testing.T) {
	raw, err := os.ReadFile("../../../crates/am-lifecycle/src/lifecycle/fixtures/claude_2.1.300_api_request.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	apiLog := strings.TrimSuffix(string(raw), "\n")
	if !strings.Contains(apiLog, `"type":"api-request-shape"`) {
		t.Fatal("fixture shape")
	}
	blob := func(entry string) string {
		v, _ := serdejson.DecodeAny(entry)
		s, _ := serdejson.MarshalString(map[string]any{"type": "api-request-blob", "hash": "h", "sessionId": "s", "message": v.(map[string]any)["message"]})
		return s
	}
	all := []string{ask("t1", "還在等")}
	for range 4 {
		all = append(all, strings.Split(apiLog, "\n")...)
	}
	all = append(all, blob(answer("t1")), blob(ask("t9", "副本")))
	log := strings.Join(all, "\n")
	if len(log) >= TailBytes {
		t.Fatalf("實測一回合遠小於檔尾：%d", len(log))
	}
	id, input, ok := PendingAskEntry(log)
	if question(t, input, ok) != "還在等" || id != "t1" {
		t.Fatal("題目還在等", id)
	}
	if _, ok := PendingAsk(log + "\n" + answer("t1")); ok {
		t.Fatal("answered")
	}
}

func TestNothingToShowWithoutARealQuestion(t *testing.T) {
	if _, ok := PendingAsk(""); ok {
		t.Fatal("empty")
	}
	if _, ok := PendingAsk(`{"message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{}}]}}`); ok {
		t.Fatal("bad input")
	}
}
