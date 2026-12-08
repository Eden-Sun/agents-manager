package auth

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeToken(t *testing.T, path, tok string) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func userResolver(t *testing.T, dir string) (Resolver, *FileToken) {
	t.Helper()
	ft, err := NewFileToken(filepath.Join(dir, "ui-token"))
	if err != nil {
		t.Fatal(err)
	}
	return Resolver{UIToken: ft, ServiceTokens: ServiceTokenSources(dir, "daemon-swap")}, ft
}

func TestUITokenRotationRevokesTheOldTokenWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ui-token")
	writeToken(t, path, "old-ui-token-0123456789abcdef00")
	rv, _ := userResolver(t, dir)

	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": "old-ui-token-0123456789abcdef00"}); rec.Code != http.StatusOK {
		t.Fatalf("old token before rotation: %d", rec.Code)
	}
	writeToken(t, path, "new-ui-token-0123456789abcdef00")
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": "old-ui-token-0123456789abcdef00"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old token after rotation: want 401, got %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": "new-ui-token-0123456789abcdef00"}); rec.Code != http.StatusOK {
		t.Fatalf("new token after rotation: want 200, got %d", rec.Code)
	}
}

func TestUITokenRewrittenInPlaceIsReread(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ui-token")
	writeToken(t, path, "aaaa-ui-token-0123456789abcdef0")
	rv, _ := userResolver(t, dir)
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": "aaaa-ui-token-0123456789abcdef0"}); rec.Code != http.StatusOK {
		t.Fatalf("first token: %d", rec.Code)
	}
	if err := os.WriteFile(path, []byte("bbbb-ui-token-0123456789abcdef0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, time.Now(), time.Now().Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": "aaaa-ui-token-0123456789abcdef0"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old token after in-place rewrite: want 401, got %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": "bbbb-ui-token-0123456789abcdef0"}); rec.Code != http.StatusOK {
		t.Fatalf("new token after in-place rewrite: want 200, got %d", rec.Code)
	}
}

func TestUnreadableUITokenFailsClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ui-token")
	const tok = "live-ui-token-0123456789abcdef00"
	writeToken(t, path, tok)
	rv, _ := userResolver(t, dir)
	hdr := map[string]string{"X-AM-Token": tok}
	if rec := call(rv, "GET", "/api/state", hdr); rec.Code != http.StatusOK {
		t.Fatalf("before the file disappears: %d", rec.Code)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if rec := call(rv, "GET", "/api/state", hdr); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing file: want 401, got %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": ""}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty header with missing file: want 401, got %d", rec.Code)
	}

	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := call(rv, "GET", "/api/state", hdr); rec.Code != http.StatusUnauthorized {
		t.Fatalf("blank file: want 401, got %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": ""}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty header with blank file: want 401, got %d", rec.Code)
	}

	writeToken(t, path, "next-ui-token-0123456789abcdef00")
	if rec := call(rv, "GET", "/api/state", hdr); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old token after file recovers with new content: want 401, got %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": "next-ui-token-0123456789abcdef00"}); rec.Code != http.StatusOK {
		t.Fatalf("new token after recovery: want 200, got %d", rec.Code)
	}
}

func TestEmptyPresentedTokenNeverMatchesAFixedEmptySource(t *testing.T) {
	rv := Resolver{UIToken: Token(fixedToken(""))}
	if rec := call(rv, "GET", "/api/state", map[string]string{"X-AM-Token": ""}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty token source: want 401, got %d", rec.Code)
	}
	if IsUserRequest(http.Header{"X-Am-Token": {""}}, Fixed("")) {
		t.Fatal("empty token must not count as a user request")
	}
}

func TestIsUserRequestFollowsRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ui-token")
	writeToken(t, path, "first-ui-token-0123456789abcdef0")
	ft, err := NewFileToken(path)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{"X-Am-Token": {"first-ui-token-0123456789abcdef0"}}
	if !IsUserRequest(h, ft) {
		t.Fatal("current token must be a user request")
	}
	writeToken(t, path, "second-ui-token-0123456789abcdef")
	if IsUserRequest(h, ft) {
		t.Fatal("revoked token must stop being a user request")
	}
}

func TestServiceTokenRotationRevokesTheOldToken(t *testing.T) {
	dir := t.TempDir()
	svcDir := filepath.Join(dir, serviceTokenDir)
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(svcDir, "daemon-swap.token")
	writeToken(t, path, "svc-old-0123456789abcdef00000000")
	rv := Resolver{ServiceTokens: ServiceTokenSources(dir, "daemon-swap")}
	svc := func(tok string) map[string]string {
		return map[string]string{"X-AM-Service-Id": "daemon-swap", "X-AM-Service-Token": tok}
	}
	if rec := call(rv, "GET", "/api/state", svc("svc-old-0123456789abcdef00000000")); rec.Code == http.StatusUnauthorized {
		t.Fatalf("old service token before rotation rejected: %d", rec.Code)
	}
	writeToken(t, path, "svc-new-0123456789abcdef00000000")
	if rec := call(rv, "GET", "/api/state", svc("svc-old-0123456789abcdef00000000")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old service token after rotation: want 401, got %d", rec.Code)
	}
	if rec := call(rv, "GET", "/api/state", svc("svc-new-0123456789abcdef00000000")); rec.Code == http.StatusUnauthorized {
		t.Fatalf("new service token after rotation rejected: %d", rec.Code)
	}
}
