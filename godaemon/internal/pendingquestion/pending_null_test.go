package pendingquestion

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func withField(t *testing.T, entry string, set func(m map[string]any)) string {
	t.Helper()
	v, err := serdejson.DecodeAny(entry)
	if err != nil {
		t.Fatal(err)
	}
	set(v.(map[string]any))
	s, err := serdejson.MarshalString(v)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func firstBlock(m map[string]any) map[string]any {
	return m["message"].(map[string]any)["content"].([]any)[0].(map[string]any)
}

func TestANullFieldIsNotAString(t *testing.T) {
	nullType := withField(t, ask("toolu_1", "要用哪個？"), func(m map[string]any) { m["type"] = nil })
	id, input, ok := PendingAskEntry(nullType)
	if id != "toolu_1" || question(t, input, ok) != "要用哪個？" {
		t.Fatalf("a null outer type still reads the content: %q %v", id, input)
	}
	noID := withField(t, ask("", "缺 id"), func(m map[string]any) { firstBlock(m)["id"] = nil })
	nullAnswer := withField(t, answer(""), func(m map[string]any) { firstBlock(m)["tool_use_id"] = nil })
	id, _, ok = PendingAskEntry(strings.Join([]string{noID, nullAnswer}, "\n"))
	if !ok || id != "" {
		t.Fatalf("a null tool_use_id does not answer a question without an id: %q %v", id, ok)
	}
}
