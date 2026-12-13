package hookproc

import "testing"

const daemonNoticeText = "[daemon 請求結果通知，不是新請求] request_id=01M9R3NSN667796T0KECFMFZ01\nanswer body\n\n結果通知結束"

func TestAgyStopEchoingADaemonNoticeDoesNotDuplicateItAsAUserMessage(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.agyProcess(agyStopPayload(map[string]any{"lastAssistantMessage": "OK", "lastUserMessage": daemonNoticeText}))
	if n := e.one("SELECT COUNT(*) FROM messages WHERE role = 'user' AND content LIKE '[daemon %'"); n != "0" {
		t.Fatalf("the daemon notice was recorded as a plain user message %s times", n)
	}
	e.agyProcess(agyStopPayload(map[string]any{"lastAssistantMessage": "OK2", "lastUserMessage": "say something real"}))
	if n := e.one("SELECT COUNT(*) FROM messages WHERE role = 'user' AND content = 'say something real'"); n != "1" {
		t.Fatalf("a real terminal prompt is still recorded once, got %s", n)
	}
}
