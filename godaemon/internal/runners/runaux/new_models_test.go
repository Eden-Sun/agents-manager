package runaux

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

var _ PushSink = (*webpush.Service)(nil)

func setOf(ids ...string) IDSet {
	return idSetOf(ids...)
}

func TestFirstSuccessOnlyRecordsThenANewIDPushesOnce(t *testing.T) {
	seen := Seen{}
	f1 := Fetched{Codex: setOf("gpt-6.2", "gpt-6.2-mini")}
	if pushes := scanNewModels(seen, f1, true); len(pushes) != 0 {
		t.Fatal("first success only records")
	}
	f2 := Fetched{Codex: setOf("gpt-6.2", "gpt-6.2-mini", "gpt-6.3-sol")}
	pushes := scanNewModels(seen, f2, true)
	if len(pushes) != 1 || pushes[0]["body"] != "Codex：gpt-6.3-sol" || pushes[0]["title"] != "新模型上線" ||
		pushes[0]["tag"] != "new-model:codex:gpt-6.3-sol" || pushes[0]["url"] != "/" {
		t.Fatalf("%v", pushes)
	}
	if again := scanNewModels(seen, f2, true); len(again) != 0 {
		t.Fatal("same batch must not repush")
	}
}

func TestEachKindPushesItsOwnNoticeAndTheBodyJoinsIDs(t *testing.T) {
	seen := Seen{}
	scanNewModels(seen, Fetched{Codex: setOf("a"), Claude: setOf("claude-opus-5-5")}, true)
	f := Fetched{Codex: setOf("a", "b", "c"), Claude: setOf("claude-opus-5-5", "claude-opus-5-6")}
	pushes := scanNewModels(seen, f, true)
	if len(pushes) != 2 {
		t.Fatalf("%v", pushes)
	}
	if pushes[0]["body"] != "Codex：b、c" || pushes[0]["tag"] != "new-model:codex:b,c" {
		t.Fatalf("%v", pushes[0])
	}
	if pushes[1]["body"] != "Claude：claude-opus-5-6" || pushes[1]["tag"] != "new-model:claude:claude-opus-5-6" {
		t.Fatalf("%v", pushes[1])
	}
}

func TestFailedFetchLeavesSeenUntouched(t *testing.T) {
	seen := Seen{}
	scanNewModels(seen, Fetched{Codex: setOf("a")}, true)
	before := Seen{"codex": setOf("a")}
	if pushes := scanNewModels(seen, Fetched{}, true); len(pushes) != 0 || !reflect.DeepEqual(seen, before) {
		t.Fatalf("seen=%v", seen)
	}
	pushes := scanNewModels(seen, Fetched{Codex: setOf("a", "z")}, true)
	if len(pushes) != 1 || pushes[0]["body"] != "Codex：z" {
		t.Fatalf("%v", pushes)
	}
}

func TestSwitchOffPushesNothingButStillUpdatesSeen(t *testing.T) {
	seen := Seen{}
	scanNewModels(seen, Fetched{Codex: setOf("a")}, false)
	if pushes := scanNewModels(seen, Fetched{Codex: setOf("a", "new1")}, false); len(pushes) != 0 {
		t.Fatal("switch off pushes nothing")
	}
	if !reflect.DeepEqual(seen["codex"], setOf("a", "new1")) {
		t.Fatal("seen still updates")
	}
	if len(scanNewModels(seen, Fetched{Codex: setOf("a", "new1")}, true)) != 0 {
		t.Fatal("no push later for the same ids")
	}
}

func TestIDsThatDisappearStaySeen(t *testing.T) {
	seen := Seen{}
	scanNewModels(seen, Fetched{Codex: setOf("a", "b")}, true)
	if len(scanNewModels(seen, Fetched{Codex: setOf("a")}, true)) != 0 {
		t.Fatal("disappearing is not new")
	}
	if !reflect.DeepEqual(seen["codex"], setOf("a", "b")) {
		t.Fatal("seen keeps b")
	}
	if len(scanNewModels(seen, Fetched{Codex: setOf("a", "b")}, true)) != 0 {
		t.Fatal("returning id is not repushed")
	}
}

func TestSeenRoundtripsThroughThePrivateFile(t *testing.T) {
	dir := t.TempDir()
	files := localfs.New()
	ctx := context.Background()
	if len(loadSeen(ctx, files, dir)) != 0 {
		t.Fatal("no file is empty")
	}
	seen := Seen{"claude": setOf("claude-opus-5-5")}
	saveSeen(ctx, files, dir, seen)
	text, _ := files.ReadFile(ctx, dir+"/"+newModelsSeenFile, 1<<20)
	if !strings.Contains(string(text), `"claude":["claude-opus-5-5"]`) {
		t.Fatalf("%s", text)
	}
	if !reflect.DeepEqual(loadSeen(ctx, files, dir), seen) {
		t.Fatal("roundtrip")
	}
}

func TestCodexUnionSkipsFailingHostsAndIsNoneWhenAllFail(t *testing.T) {
	ctx := context.Background()
	ok := func(ids ...string) any {
		list := []any{}
		for _, id := range ids {
			list = append(list, map[string]any{"id": id})
		}
		return map[string]any{"models": list}
	}
	got := codexUnion(ctx, []string{"local", "m4p", "bad"}, func(_ context.Context, host string) (any, error) {
		switch host {
		case "local":
			return ok("gpt-6.2", "gpt-6.3-sol"), nil
		case "m4p":
			return ok("gpt-6.3-sol", "gpt-6.4"), nil
		default:
			return nil, errors.New("ssh 不通")
		}
	})
	if !reflect.DeepEqual(got, setOf("gpt-6.2", "gpt-6.3-sol", "gpt-6.4")) {
		t.Fatalf("%v", got)
	}
	if none := codexUnion(ctx, []string{"bad"}, func(context.Context, string) (any, error) { return nil, errors.New("x") }); none != nil {
		t.Fatal("all failing is nil, not an empty set")
	}
	if codexUnion(ctx, nil, nil) != nil {
		t.Fatal("no hosts is nil")
	}
}

func TestClaudePagesFollowHasMoreWithAfterID(t *testing.T) {
	var calls []string
	got, err := collectClaudePages(context.Background(), func(_ context.Context, after *string) (ModelsPage, error) {
		if after == nil {
			calls = append(calls, "<nil>")
			return ModelsPage{IDs: []string{"claude-a"}, HasMore: true, LastID: strPtrOf("claude-a")}, nil
		}
		calls = append(calls, *after)
		return ModelsPage{IDs: []string{"claude-b"}, HasMore: false, LastID: strPtrOf("claude-b")}, nil
	})
	if err != nil || !reflect.DeepEqual(got, setOf("claude-a", "claude-b")) {
		t.Fatalf("%v %v", got, err)
	}
	if !reflect.DeepEqual(calls, []string{"<nil>", "claude-a"}) {
		t.Fatalf("calls=%v", calls)
	}
}

func TestClaudePagesStopOnAStuckCursorAndOnTooManyPages(t *testing.T) {
	ctx := context.Background()
	if _, err := collectClaudePages(ctx, func(context.Context, *string) (ModelsPage, error) {
		return ModelsPage{IDs: []string{"x"}, HasMore: true}, nil
	}); err == nil {
		t.Fatal("has_more without last_id fails")
	}
	if _, err := collectClaudePages(ctx, func(context.Context, *string) (ModelsPage, error) {
		return ModelsPage{HasMore: true, LastID: strPtrOf("same")}, nil
	}); err == nil {
		t.Fatal("a cursor that does not advance fails")
	}
	n := 0
	if _, err := collectClaudePages(ctx, func(context.Context, *string) (ModelsPage, error) {
		n++
		return ModelsPage{HasMore: true, LastID: strPtrOf("p" + strconv.Itoa(n))}, nil
	}); err == nil {
		t.Fatal("too many pages fails")
	}
}

func TestParseModelsPageReadsDataHasMoreAndLastID(t *testing.T) {
	got, err := parseModelsPage(mustJSONValue(t, `{"data": [{"id": "claude-x"}, {"nope": 1}], "has_more": true, "last_id": "claude-x"}`))
	if err != nil || !reflect.DeepEqual(got, ModelsPage{IDs: []string{"claude-x"}, HasMore: true, LastID: strPtrOf("claude-x")}) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := parseModelsPage(mustJSONValue(t, `{"has_more": false}`)); err == nil {
		t.Fatal("missing data is an error")
	}
}

type fakeKeys struct {
	file  string
	key   string
	err   error
	reads int
}

func (k *fakeKeys) ClaudeKeyFile(context.Context) string { return k.file }

func (k *fakeKeys) ReadKey(_ context.Context, path string) (string, error) {
	k.reads++
	if k.err != nil {
		return "", k.err
	}
	return k.key, nil
}

func TestMissingKeyMeansClaudeIsSkippedWithoutError(t *testing.T) {
	s := &NewModelsScanner{Keys: &fakeKeys{file: "/nope", err: errors.New("no such file")}}
	if ids := s.fetchClaude(context.Background()); ids != nil {
		t.Fatal("no key means skip")
	}
}

type fakeClaudeAPI struct {
	pages []any
	calls int
}

func (f *fakeClaudeAPI) ModelsPage(context.Context, string, *string) (any, error) {
	f.calls++
	return f.pages[0], nil
}

type fakeList struct {
	byHost map[string]map[string]any
}

func (f fakeList) List(_ context.Context, host, kind string, _ *string, _ bool) (map[string]any, error) {
	v, ok := f.byHost[host]
	if !ok {
		return nil, errors.New("down")
	}
	return v, nil
}

type fakeHostsList []string

func (h fakeHostsList) Names(context.Context) []string { return h }

type recordingPush struct {
	enabled  bool
	payloads []map[string]any
}

func (p *recordingPush) SettingEnabled(context.Context, string) bool { return p.enabled }

func (p *recordingPush) SendPlain(_ context.Context, payload map[string]any) {
	p.payloads = append(p.payloads, payload)
}

func TestScannerRunRecordsThenPushesOnlyTheNewIDs(t *testing.T) {
	dir := t.TempDir()
	push := &recordingPush{enabled: true}
	codexList := func(ids ...string) map[string]any {
		list := []any{}
		for _, id := range ids {
			list = append(list, map[string]any{"id": id})
		}
		return map[string]any{"models": list}
	}
	lists := fakeList{byHost: map[string]map[string]any{"local": codexList("gpt-6.2")}}
	s := &NewModelsScanner{
		Files:     localfs.New(),
		DataDir:   dir,
		Hosts:     fakeHostsList{"local"},
		Models:    lists,
		ClaudeAPI: &fakeClaudeAPI{pages: []any{map[string]any{"data": []any{}}}},
		Keys:      &fakeKeys{file: "/k", key: "sk-test"},
		Push:      push,
	}
	ctx := context.Background()
	s.Run(ctx)
	if len(push.payloads) != 0 {
		t.Fatalf("first run only records: %v", push.payloads)
	}
	lists.byHost["local"] = codexList("gpt-6.2", "gpt-6.3-sol")
	s.Run(ctx)
	if len(push.payloads) != 1 || push.payloads[0]["body"] != "Codex：gpt-6.3-sol" {
		t.Fatalf("%v", push.payloads)
	}
}

func TestModelIDsReadsTheModelsArrayOnly(t *testing.T) {
	if got := modelIDs(mustJSONValue(t, `{"models": [{"id": "a"}, {"x": 1}, {"id": "b"}]}`)); !reflect.DeepEqual(got, setOf("a", "b")) {
		t.Fatalf("%v", got)
	}
	if len(modelIDs(mustJSONValue(t, `{}`))) != 0 {
		t.Fatal("no models is empty")
	}
}

func mustJSONValue(t *testing.T, text string) any {
	t.Helper()
	v, ok := decodeJSON(text)
	if !ok {
		t.Fatalf("bad fixture %s", text)
	}
	return v
}
