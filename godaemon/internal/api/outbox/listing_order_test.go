package outbox

import "testing"

func TestWithAgyImagesTiesOrderByModifiedThenName(t *testing.T) {
	body := map[string]any{"files": []any{
		map[string]any{"name": "a.pdf", "landed": uint64(500), "modified": uint64(100)},
		map[string]any{"name": "b.pdf", "landed": uint64(500), "modified": uint64(200)},
	}}
	out, err := withAgyImages(body, nil)
	if err != nil {
		t.Fatal(err)
	}
	files := out["files"].([]any)
	if files[0].(map[string]any)["name"] != "b.pdf" || files[1].(map[string]any)["name"] != "a.pdf" {
		t.Fatalf("%v", files)
	}
}
