package transcript

import "testing"

func TestTranscriptDoesNotRecordADaemonNoticeAsAPlainUserMessage(t *testing.T) {
	f := newGrokFixture(t, nil)
	notice := "[daemon 請求結果通知，不是新請求] request_id=01M9R3NSN667796T0KECFMFZ01\nanswer body"
	got := f.sync(t, "sid-1", Exchange{Prompt: notice, PromptIndex: u64p(0), Reply: reply("答一"), Closed: true})
	if got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE role = 'user' AND content LIKE '[daemon %'`); n != 0 {
		t.Fatalf("the daemon notice was recorded as a plain user message %d times", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE role = 'assistant' AND content = '答一'`); n != 1 {
		t.Fatalf("the reply is still imported: %d", n)
	}
	got = f.sync(t, "sid-1", Exchange{Prompt: "真的問題", PromptIndex: u64p(1), Reply: reply("答二"), Closed: true})
	if got.Imported != 1 {
		t.Fatalf("%+v", got)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM messages WHERE role = 'user' AND content = '真的問題'`); n != 1 {
		t.Fatalf("a real prompt is still recorded once: %d", n)
	}
}
