package turnclose

import "testing"

func TestIsDaemonNotice(t *testing.T) {
	for _, text := range []string{
		"[daemon 請求結果通知，不是新請求] request_id=x\nbody",
		"[daemon 請求結果通知（後續，第 2 則，最終：否），不是新請求] request_id=x",
		"[daemon 自動通知，不是 bot_request] hi",
		"[daemon 通知，不是新請求] hi",
		"  [daemon 請求結果通知，不是新請求] x",
	} {
		if !IsDaemonNotice(text) {
			t.Errorf("IsDaemonNotice(%q) = false", text)
		}
	}
	for _, text := range []string{"", "hello", "[daemon", "x [daemon 請求結果通知，不是新請求]"} {
		if IsDaemonNotice(text) {
			t.Errorf("IsDaemonNotice(%q) = true", text)
		}
	}
}
