package persona

import "testing"

func TestHashMatchesTheRustFnv1a(t *testing.T) {
	if got, want := Hash("內嵌版 v1"), "fnv1a64:8ba2a87f106d8adb"; got != want {
		t.Fatalf("Hash = %s, want %s", got, want)
	}
	if got, want := Hash(""), "fnv1a64:cbf29ce484222325"; got != want {
		t.Fatalf("Hash(empty) = %s, want %s", got, want)
	}
}
