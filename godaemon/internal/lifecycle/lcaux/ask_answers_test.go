package lcaux

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func testQuestions() []any {
	return []any{
		map[string]any{
			"question":    "拋單怎麼處理？",
			"header":      "拋單倉庫",
			"multiSelect": false,
			"options": []any{
				map[string]any{"label": "保留拋單"},
				map[string]any{"label": "拿掉拋單"},
			},
		},
		map[string]any{
			"question":    "go API 放哪？",
			"header":      "go API",
			"multiSelect": false,
			"options": []any{
				map[string]any{"label": "stock-server"},
			},
		},
	}
}

func mustJSONLine(t *testing.T, v any) string {
	t.Helper()
	s, err := serdejson.MarshalSortedString(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return s
}

func askLine(t *testing.T, id string, qs []any) string {
	return mustJSONLine(t, map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"content": []any{
				map[string]any{
					"type":  "tool_use",
					"id":    id,
					"name":  "AskUserQuestion",
					"input": map[string]any{"questions": qs},
				},
			},
		},
	})
}

func answeredLine(t *testing.T, id, at string, answers map[string]any) string {
	return mustJSONLine(t, map[string]any{
		"type":      "user",
		"timestamp": at,
		"message": map[string]any{
			"content": []any{
				map[string]any{
					"type":        "tool_result",
					"tool_use_id": id,
					"content":     "Your questions have been answered: …",
				},
			},
		},
		"toolUseResult": map[string]any{
			"questions":   testQuestions(),
			"answers":     answers,
			"annotations": map[string]any{},
		},
	})
}

func TestAnswersComeFromTheStructuredToolUseResultInQuestionOrder(t *testing.T) {
	log := strings.Join([]string{
		askLine(t, "t1", testQuestions()),
		answeredLine(t, "t1", "2026-10-02T08:34:54.635Z", map[string]any{
			"go API 放哪？": "自己寫的：放 gateway\n第二行",
			"拋單怎麼處理？":    "拿掉拋單",
		}),
	}, "\n")
	got := AsksFromTranscript(log)
	if len(got) != 1 {
		t.Fatalf("len=%d, want 1", len(got))
	}
	if got[0].ID != "t1" {
		t.Fatalf("id=%q, want t1", got[0].ID)
	}
	if got[0].At == nil || *got[0].At != "2026-10-02T08:34:54.635Z" {
		t.Fatalf("at=%v", got[0].At)
	}
	if !got[0].Answered() {
		t.Fatal("expected answered=true")
	}
	if len(got[0].Items) != 2 {
		t.Fatalf("items=%d, want 2", len(got[0].Items))
	}
	if *got[0].Items[0].Header != "拋單倉庫" || got[0].Items[0].Question != "拋單怎麼處理？" || *got[0].Items[0].Answer != "拿掉拋單" {
		t.Fatalf("item[0]=%+v", got[0].Items[0])
	}
	if *got[0].Items[1].Header != "go API" || got[0].Items[1].Question != "go API 放哪？" || *got[0].Items[1].Answer != "自己寫的：放 gateway\n第二行" {
		t.Fatalf("item[1]=%+v", got[0].Items[1])
	}
}

func TestAPIRequestBlobCopiesDoNotProduceRecords(t *testing.T) {
	fixtureLog := strings.TrimRight(readLifecycleFixture(t, "claude_2.1.300_api_request.jsonl"), "\r\n")
	wrapBlob := func(line string) string {
		var m map[string]any
		if err := serdejson.UnmarshalString(line, &m); err != nil {
			t.Fatal(err)
		}
		return mustJSONLine(t, map[string]any{
			"type":      "api-request-blob",
			"hash":      "h",
			"sessionId": "s",
			"message":   m["message"],
		})
	}
	reply := answeredLine(t, "t1", "2026-10-14T18:57:30.000Z", map[string]any{"拋單怎麼處理？": "拿掉拋單"})
	onlyBlobs := strings.Join([]string{fixtureLog, wrapBlob(askLine(t, "t1", testQuestions())), wrapBlob(reply)}, "\n")
	if got := AsksFromTranscript(onlyBlobs); len(got) != 0 {
		t.Fatalf("expected empty from blobs, got %d", len(got))
	}
	mixed := strings.Join([]string{
		askLine(t, "t1", testQuestions()),
		fixtureLog,
		wrapBlob(askLine(t, "t1", testQuestions())),
		wrapBlob(reply),
		reply,
	}, "\n")
	got := AsksFromTranscript(mixed)
	if len(got) != 1 || !got[0].Answered() {
		t.Fatalf("expected 1 answered record, got %+v", got)
	}
}

func TestACancelledQuestionIsRecordedAsNotAnswered(t *testing.T) {
	declined := mustJSONLine(t, map[string]any{
		"type":      "user",
		"timestamp": "2026-10-02T08:40:00.000Z",
		"message": map[string]any{
			"content": []any{
				map[string]any{
					"type":        "tool_result",
					"tool_use_id": "t1",
					"content":     "The user did not answer the questions.",
				},
			},
		},
		"toolUseResult": map[string]any{"questions": testQuestions()},
	})
	rejected := mustJSONLine(t, map[string]any{
		"type":      "user",
		"timestamp": "2026-10-02T08:41:00.000Z",
		"message": map[string]any{
			"content": []any{
				map[string]any{
					"type":        "tool_result",
					"is_error":    true,
					"tool_use_id": "t2",
					"content":     "The user doesn't want to proceed with this tool use.",
				},
			},
		},
		"toolUseResult": "User rejected tool use",
	})
	got := AsksFromTranscript(strings.Join([]string{
		askLine(t, "t1", testQuestions()),
		declined,
		askLine(t, "t2", testQuestions()),
		rejected,
	}, "\n"))
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	for _, r := range got {
		if r.Answered() {
			t.Fatalf("expected answered=false for %s", r.ID)
		}
		if len(r.Items) != 2 {
			t.Fatalf("items=%d, want 2", len(r.Items))
		}
		for _, it := range r.Items {
			if it.Answer != nil {
				t.Fatalf("expected nil answer, got %v", *it.Answer)
			}
		}
	}
	var parsed map[string]any
	if err := serdejson.UnmarshalString(got[0].Content(), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["answered"] != false {
		t.Fatalf("content answered=%v, want false", parsed["answered"])
	}
}

func TestAPartlyAnsweredSetKeepsTheGapsAndTheNotes(t *testing.T) {
	entry := mustJSONLine(t, map[string]any{
		"type":      "user",
		"timestamp": "2026-10-02T08:34:54.635Z",
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "x"},
			},
		},
		"toolUseResult": map[string]any{
			"questions": testQuestions(),
			"answers":   map[string]any{"拋單怎麼處理？": "保留拋單"},
			"annotations": map[string]any{
				"拋單怎麼處理？": map[string]any{"notes": "先保留，之後再議"},
			},
		},
	})
	got := AsksFromTranscript(strings.Join([]string{askLine(t, "t1", testQuestions()), entry}, "\n"))
	if len(got) != 1 {
		t.Fatalf("len=%d, want 1", len(got))
	}
	if got[0].Items[0].Answer == nil || *got[0].Items[0].Answer != "保留拋單" {
		t.Fatalf("item[0].Answer=%v", got[0].Items[0].Answer)
	}
	if got[0].Items[0].Notes == nil || *got[0].Items[0].Notes != "先保留，之後再議" {
		t.Fatalf("item[0].Notes=%v", got[0].Items[0].Notes)
	}
	if got[0].Items[1].Answer != nil {
		t.Fatalf("item[1].Answer=%v, want nil", got[0].Items[1].Answer)
	}
	if !got[0].Answered() {
		t.Fatal("expected answered=true")
	}
}

func TestPendingForeignOrUnrecognisedResultsAreNotRecorded(t *testing.T) {
	if got := AsksFromTranscript(askLine(t, "t1", testQuestions())); len(got) != 0 {
		t.Fatalf("pending ask should not be recorded: %+v", got)
	}
	other := answeredLine(t, "other-tool", "2026-10-02T08:34:54.635Z", map[string]any{"拋單怎麼處理？": "x"})
	if got := AsksFromTranscript(strings.Join([]string{askLine(t, "t1", testQuestions()), other}, "\n")); len(got) != 0 {
		t.Fatalf("foreign tool should not be recorded: %+v", got)
	}
	odd := mustJSONLine(t, map[string]any{
		"type": "user",
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "something new claude says"},
			},
		},
	})
	if got := AsksFromTranscript(strings.Join([]string{askLine(t, "t1", testQuestions()), odd}, "\n")); len(got) != 0 {
		t.Fatalf("unrecognised result should not be recorded: %+v", got)
	}
	if got := AsksFromTranscript("{cut off first line\n"); len(got) != 0 {
		t.Fatalf("truncated line should be ignored: %+v", got)
	}
}

func TestPostToolUseNeedsARecognisableAnswer(t *testing.T) {
	p := map[string]any{
		"hook_event_name": "PostToolUse",
		"tool_name":       "AskUserQuestion",
		"tool_use_id":     "t1",
		"tool_input":      map[string]any{"questions": testQuestions()},
		"tool_response": map[string]any{
			"questions": testQuestions(),
			"answers":   map[string]any{"拋單怎麼處理？": "拿掉拋單"},
		},
	}
	rec := AskFromPostToolUse(p)
	if rec == nil {
		t.Fatal("expected non-nil record")
	}
	if rec.ID != "t1" || len(rec.Items) != 2 || *rec.Items[0].Answer != "拿掉拋單" || rec.Items[1].Answer != nil {
		t.Fatalf("unexpected rec=%+v", rec)
	}
	noAnswers := map[string]any{
		"tool_name":     "AskUserQuestion",
		"tool_use_id":   "t1",
		"tool_input":    map[string]any{"questions": testQuestions()},
		"tool_response": "The user did not answer the questions.",
	}
	if AskFromPostToolUse(noAnswers) != nil {
		t.Fatal("expected nil for non-object tool_response")
	}
	empty := map[string]any{
		"tool_name":     "AskUserQuestion",
		"tool_use_id":   "t1",
		"tool_input":    map[string]any{"questions": testQuestions()},
		"tool_response": map[string]any{"questions": testQuestions(), "answers": map[string]any{}},
	}
	if AskFromPostToolUse(empty) != nil {
		t.Fatal("expected nil for empty answers")
	}
	bash := map[string]any{
		"tool_name":     "Bash",
		"tool_use_id":   "t1",
		"tool_input":    map[string]any{"questions": testQuestions()},
		"tool_response": map[string]any{"questions": testQuestions(), "answers": map[string]any{"拋單怎麼處理？": "拿掉拋單"}},
	}
	if AskFromPostToolUse(bash) != nil {
		t.Fatal("expected nil for Bash tool")
	}
}

func TestCarriedRecordsSkipMalformedEntries(t *testing.T) {
	p := map[string]any{
		"agm_asks": []any{
			map[string]any{
				"id": "t1",
				"at": "2026-10-02T08:34:54Z",
				"items": []any{
					map[string]any{"header": "h", "question": "q", "answer": "a"},
				},
			},
			map[string]any{
				"id": "",
				"items": []any{
					map[string]any{"question": "q", "answer": nil},
				},
			},
			map[string]any{"nonsense": true},
		},
	}
	got := AskCarried(p)
	if len(got) != 1 || got[0].Items[0].Answer == nil || *got[0].Items[0].Answer != "a" {
		t.Fatalf("unexpected carried=%+v", got)
	}
	if len(AskCarried(map[string]any{})) != 0 {
		t.Fatal("expected empty carried for missing key")
	}
}

func TestAskFromLocalTranscriptAndRecordOnTurn(t *testing.T) {
	ctx := context.Background()
	fs := portstest.NewFakeLocalFS(nil)
	log := strings.Join([]string{
		askLine(t, "t1", testQuestions()),
		answeredLine(t, "t1", "2026-10-02T08:34:54.635Z", map[string]any{"拋單怎麼處理？": "拿掉拋單"}),
	}, "\n")
	fs.Seed("/tmp/transcript.jsonl", []byte(log), 0o600)
	recs := AskFromLocalTranscript(ctx, fs, "/tmp/transcript.jsonl")
	if len(recs) != 1 || recs[0].ID != "t1" {
		t.Fatalf("unexpected local recs=%+v", recs)
	}

	store := openTestCoreStore(t, "")
	convID := seedProjectBotConv(t, store, "p1", "/tmp/p1", "b1", "bot1", "claude", "user", nil, nil)
	runID := "run-1"
	turnID := "turn-1"
	err := store.Write(ctx, func(q db.CoreConn) error {
		run := db.NewRun(runID, "b1", "running", "2026-10-02T08:30:00.000Z")
		if err := db.Insert(ctx, q, &run); err != nil {
			return err
		}
		turn := db.NewTurn(turnID, convID, "web", "in_flight", "2026-10-02T08:34:50.000Z")
		turn.RunID = &runID
		return db.Insert(ctx, q, &turn)
	})
	if err != nil {
		t.Fatal(err)
	}

	clock := portstest.NewFakeClock(time.Date(2026, 10, 2, 8, 35, 0, 0, time.UTC).UnixMilli())
	sink := portstest.NewFakeEventSink(nil)
	added, err := RecordAskInFlight(ctx, store, sink, clock, "b1", convID, recs)
	if err != nil || added != 1 {
		t.Fatalf("RecordAskInFlight added=%d err=%v", added, err)
	}
	addedAgain, err := RecordAskForTurn(ctx, store, sink, clock, "b1", convID, &runID, turnID, recs)
	if err != nil || addedAgain != 0 {
		t.Fatalf("idempotent RecordAskForTurn added=%d err=%v", addedAgain, err)
	}
	events := sink.EventsSnapshot()
	if len(events) != 1 {
		t.Fatalf("emitted events=%d, want 1", len(events))
	}
	var emitted map[string]any
	if err := serdejson.UnmarshalString(events[0].PayloadJSON, &emitted); err != nil {
		t.Fatalf("unmarshal message_added: %v", err)
	}
	wireMsg, ok := emitted["message"].(map[string]any)
	if !ok {
		t.Fatalf("message payload missing: %+v", emitted)
	}
	if _, isBool := wireMsg["keep_warm"].(bool); !isBool {
		t.Fatalf("keep_warm must be bool (WireMessage), got %T (%v)", wireMsg["keep_warm"], wireMsg["keep_warm"])
	}
	for _, forbidden := range []string{"group_id", "relay_turn_id", "relay_auth", "reply_quote_json"} {
		if _, exists := wireMsg[forbidden]; exists {
			t.Fatalf("unexpected non-wire field %q in message_added payload", forbidden)
		}
	}

	stale := []AskRecord{{ID: "t-old", At: strPtr("2026-10-02T08:00:00.000Z"), Items: recs[0].Items}}
	addedStale, err := RecordAskForTurn(ctx, store, sink, clock, "b1", convID, &runID, turnID, stale)
	if err != nil || addedStale != 0 {
		t.Fatalf("stale ask should be filtered, added=%d err=%v", addedStale, err)
	}

	oldAsk := strings.Join([]string{
		askLine(t, "t-far", testQuestions()),
		answeredLine(t, "t-far", "2026-10-02T08:30:00.000Z", map[string]any{"拋單怎麼處理？": "保留拋單"}),
	}, "\n")
	padding := strings.Repeat("{\"type\":\"progress\",\"pad\":\"xxxxxxxxxx\"}\n", (askTailBytes/32)+200)
	tailAsk := strings.Join([]string{
		askLine(t, "t-tail", testQuestions()),
		answeredLine(t, "t-tail", "2026-10-02T08:34:54.635Z", map[string]any{"拋單怎麼處理？": "拿掉拋單"}),
	}, "\n")
	fs.Seed("/tmp/large.jsonl", []byte(oldAsk+"\n"+padding+tailAsk+"\n"), 0o600)
	tailRecs := AskFromLocalTranscript(ctx, fs, "/tmp/large.jsonl")
	if len(tailRecs) != 1 || tailRecs[0].ID != "t-tail" {
		t.Fatalf("expected only tail record within 512 KiB, got %+v", tailRecs)
	}
}
