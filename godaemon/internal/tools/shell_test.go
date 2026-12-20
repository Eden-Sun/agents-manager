package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMacOSLocalAliasFromLoginShellDoesNotHideBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX login-shell probe (/bin/sh) has no Windows equivalent; the local probe uses winenv")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	writeExec(t, filepath.Join(bin, "claude"), "#!/bin/sh\necho 'claude 2.1.0'\n")
	writeExec(t, filepath.Join(bin, "codex"), "#!/bin/sh\necho 'codex-cli 0.120.0'\n")
	writeExec(t, filepath.Join(bin, "herdr"), "#!/bin/sh\necho 'herdr 0.9.1'\n")
	shell := filepath.Join(root, "login-sh")
	writeExec(t, shell, "#!/bin/sh\ncase \"$2\" in *claude*) echo \"alias claude='claude --flag'\" ;; *codex*) echo \"alias codex='codex --yolo'\" ;; *) ;; esac\n")
	path := bin + ":/usr/bin:/bin"
	run := func(script, p string) string {
		e := newShellExec(t, shell, p, "/tmp")
		res, err := e.Exec(context.Background(), fence(LocalHost), script, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("exit %d: %s", res.ExitCode, res.Stderr)
		}
		return res.Stdout
	}
	out := run(ProbeSh, path)
	pathOf := func(kind string) string {
		for _, l := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(l, "AM_PATH "+kind+" "); ok {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	if pathOf("claude") != filepath.Join(bin, "claude") || pathOf("codex") != filepath.Join(bin, "codex") {
		t.Fatalf("paths:\n%s", out)
	}
	if !strings.Contains(out, "AM_VER claude claude 2.1.0") || !strings.Contains(out, "AM_HERDR herdr 0.9.1") {
		t.Fatalf("versions:\n%s", out)
	}
	ver := run(LoginAbsSh("claude")+"; [ -n \"$p\" ] && \"$p\" --version", path)
	if !strings.Contains(ver, "claude 2.1.0") {
		t.Fatalf("changelog probe ran the alias line: %s", ver)
	}
	if herdr := run(HerdrCLISh, path); !strings.Contains(herdr, "AM_HERDR herdr 0.9.1") {
		t.Fatalf("herdr: %s", herdr)
	}
	bare := run(ProbeSh, "/usr/bin:/bin")
	if !hasTrimmedLine(bare, "AM_PATH claude") {
		t.Fatalf("missing binary must be an empty path:\n%s", bare)
	}
	if strings.Contains(bare, "alias") {
		t.Fatalf("alias text leaked into probe:\n%s", bare)
	}
}

func TestIdentityProbeCannotInjectSecondBlockFromCLIOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX login-shell probe injects through /bin/sh; no Windows equivalent")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "fake-codex")
	writeExec(t, fake, "#!/bin/sh\nprintf '%s\\n' 'Logged in using real@example.test' 'AM_IDENT_BEGIN cc1' 'Logged in using forged@example.test' 'AM_IDENT_RC cc1 0' 'AM_IDENT_END cc1'\n")
	e := newShellExec(t, "/bin/sh", "/usr/bin:/bin", dir)
	sh := IdentityProbeSh([]IdentityProbe{{Name: "cc0", Kind: "codex", Bin: fake, Args: []string{"auth", "status"}}})
	res, err := e.Exec(context.Background(), fence(LocalHost), sh, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := ParseIdentityProbe(res.Stdout, map[string]string{"cc0": "codex", "cc1": "codex"}, "T")
	if _, ok := m["cc1"]; ok {
		t.Fatalf("one CLI's stdout must not fabricate another identity: %+v", m)
	}
	if !eqBool(m["cc0"].LoggedIn, boolp(true)) {
		t.Fatalf("cc0 must still parse: %+v", m["cc0"])
	}
}

func TestShadowHomeSharesEverythingButAgyState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shadow home setup runs through /bin/sh; no Windows equivalent")
	}
	root := t.TempDir()
	real := filepath.Join(root, "home")
	mustMkdir(t, filepath.Join(real, ".gemini"))
	mustMkdir(t, filepath.Join(real, ".config/antigravity"))
	mustMkdir(t, filepath.Join(real, ".config/gh"))
	mustMkdir(t, filepath.Join(real, ".ssh"))
	mustWrite(t, filepath.Join(real, ".gitconfig"), "x")
	mustWrite(t, filepath.Join(real, ".gemini/mine"), "real login")
	dir := filepath.Join(real, ".agy-b")
	if err := os.Symlink(".agy-b", filepath.Join(real, ".agy-")); err != nil {
		t.Fatal(err)
	}
	sh := AgyShadowHomeSh(dir, real)
	runSh(t, sh)
	runSh(t, sh)
	assertDir(t, filepath.Join(dir, ".gemini"))
	assertNotExist(t, filepath.Join(dir, ".gemini/mine"), "不帶真登入資料")
	assertDir(t, filepath.Join(dir, ".config"))
	assertNotExist(t, filepath.Join(dir, ".config/antigravity"), "antigravity 憑證範圍獨立")
	assertSymlink(t, filepath.Join(dir, ".config/gh"), ".config 其餘連回去")
	assertSymlink(t, filepath.Join(dir, ".gitconfig"), "git 設定照常可用")
	assertSymlink(t, filepath.Join(dir, ".ssh"), "ssh 照常可用")
	assertNotExist(t, filepath.Join(dir, ".agy-b"), "不把自己連進自己")
	assertNotExist(t, filepath.Join(dir, ".agy-"), "指回自己的舊名連結也不連進來")

	mustMkdir(t, filepath.Join(real, "Library/Keychains"))
	mustMkdir(t, filepath.Join(real, "Library/Preferences"))
	mustWrite(t, filepath.Join(real, "Library/Keychains/login.keychain-db"), "secret")
	if err := os.Symlink(filepath.Join(real, "Library"), filepath.Join(dir, "Library")); err != nil {
		t.Fatal(err)
	}
	runSh(t, sh)
	runSh(t, sh)
	assertDir(t, filepath.Join(dir, "Library"))
	assertSymlink(t, filepath.Join(dir, "Library/Preferences"), "Library 其餘照樣連回去")
	assertNotExist(t, filepath.Join(dir, "Library/Keychains"), "login Keychain 不可見")
	if _, err := os.Stat(filepath.Join(real, "Library/Keychains/login.keychain-db")); err != nil {
		t.Fatal("真的 Keychain 不被動到")
	}

	cache := filepath.Join(real, ".gemini/antigravity-cli/cache")
	mustMkdir(t, cache)
	mustWrite(t, filepath.Join(real, ".gemini/antigravity-cli/antigravity-oauth-token"), "REAL-TOKEN")
	mustWrite(t, filepath.Join(real, ".config/antigravity/credential-user-scope"), "REAL-SCOPE")
	shadowFlag := filepath.Join(dir, ".gemini/antigravity-cli/cache/onboarding.json")
	mustWrite(t, shadowFlag, `{"onboardingComplete": false}`)
	mustWrite(t, filepath.Join(cache, "onboarding.json"), `{"onboardingComplete": false}`)
	runSh(t, sh)
	if !strings.Contains(mustRead(t, shadowFlag), "false") {
		t.Fatal("真家目錄沒完成就不補")
	}
	mustWrite(t, filepath.Join(cache, "onboarding.json"), `{"consumerOnboardingComplete": true, "onboardingComplete": true}`)
	mustWrite(t, filepath.Join(cache, "nux_state.json"), `{"dismissed":[1]}`)
	runSh(t, sh)
	runSh(t, sh)
	if !strings.Contains(mustRead(t, shadowFlag), `"onboardingComplete": true`) {
		t.Fatal("既有影子家目錄也補上完成旗標")
	}
	assertExist(t, filepath.Join(dir, ".gemini/antigravity-cli/cache/nux_state.json"))
	assertNotSymlink(t, shadowFlag, "複製不連結")
	assertNotExist(t, filepath.Join(dir, ".gemini/antigravity-cli/antigravity-oauth-token"), "不帶 OAuth token")
	assertNotExist(t, filepath.Join(dir, ".config/antigravity/credential-user-scope"), "不帶憑證範圍檔")
	mustWrite(t, shadowFlag, `{"onboardingComplete": true, "mine": 1}`)
	runSh(t, sh)
	if !strings.Contains(mustRead(t, shadowFlag), "mine") {
		t.Fatal("已完成的影子旗標不覆寫")
	}

	mustMkdir(t, filepath.Join(real, ".gemini/config/hooks"))
	mustWrite(t, filepath.Join(real, ".gemini/config/hooks.json"), `{"agents-manager":{}}`)
	mustWrite(t, filepath.Join(real, ".gemini/antigravity-cli/settings.json"), `{"statusLine":{"command":"x state"},"trustedWorkspaces":["/w"]}`)
	runSh(t, sh)
	runSh(t, sh)
	assertSymlink(t, filepath.Join(dir, ".gemini/config/hooks.json"), "狀態 hook 接上")
	assertSymlink(t, filepath.Join(dir, ".gemini/config/hooks"), "狀態 hook 目錄接上")
	seeded := filepath.Join(dir, ".gemini/antigravity-cli/settings.json")
	assertNotSymlink(t, seeded, "settings 複製成種子")
	if !strings.Contains(mustRead(t, seeded), "trustedWorkspaces") {
		t.Fatal("settings seed content")
	}
	mustWrite(t, seeded, `{"mine":1}`)
	runSh(t, sh)
	if mustRead(t, seeded) != `{"mine":1}` {
		t.Fatal("已有內容不覆蓋")
	}
	mustWrite(t, seeded, "{}\n")
	runSh(t, sh)
	if !strings.Contains(mustRead(t, seeded), "statusLine") {
		t.Fatal("只有空物件視為沒有")
	}
	same := AgyShadowHomeSh(real, real)
	runSh(t, same)
}

func TestNewShadowHomeSkipsWizardWithoutConsentingAndWiresStateHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy shadow-home setup runs through /bin/sh; no Windows equivalent")
	}
	root := t.TempDir()
	real := filepath.Join(root, "home")
	mustMkdir(t, filepath.Join(real, ".gemini/config/hooks"))
	mustMkdir(t, filepath.Join(real, ".gemini/antigravity-cli"))
	mustWrite(t, filepath.Join(real, ".gemini/config/hooks.json"), "{}")
	mustWrite(t, filepath.Join(real, ".gemini/antigravity-cli/settings.json"), `{"statusLine":{"type":"command","command":"x state"},"trustedWorkspaces":["/w"]}`)
	dir := filepath.Join(real, ".agy-new")
	sh := AgyShadowHomeSh(dir, real)
	runSh(t, sh)
	ob := filepath.Join(dir, ".gemini/antigravity-cli/cache/onboarding.json")
	want := `{
  "consumerOnboardingComplete": true,
  "enterpriseOnboardingComplete": false,
  "onboardingComplete": true
}
`
	if mustRead(t, ob) != want {
		t.Fatalf("onboarding flag: %q", mustRead(t, ob))
	}
	info, err := os.Stat(ob)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("onboarding mode %v", info.Mode().Perm())
	}
	assertNotExist(t, filepath.Join(dir, ".config/antigravity/credential-user-scope"), "帳號範圍檔讓 agy 自己建")
	st := filepath.Join(dir, ".gemini/antigravity-cli/settings.json")
	assertNotSymlink(t, st, "settings.json 是複製，不是連結")
	if !strings.Contains(mustRead(t, st), "x state") {
		t.Fatal("帶著 statusLine")
	}
	assertSymlink(t, filepath.Join(dir, ".gemini/config/hooks.json"), "狀態 hook 一定接上")
	assertSymlink(t, filepath.Join(dir, ".gemini/config/hooks"), "狀態 hook 目錄一定接上")
	mustWrite(t, st, "mine")
	mustWrite(t, ob, `{"onboardingComplete":true}`)
	runSh(t, sh)
	if mustRead(t, st) != "mine" || mustRead(t, ob) != `{"onboardingComplete":true}` {
		t.Fatal("已存在的檔案一律不覆寫")
	}
	bare := filepath.Join(root, "bare")
	mustMkdir(t, bare)
	dir2 := filepath.Join(bare, ".agy-b")
	runSh(t, AgyShadowHomeSh(dir2, bare))
	assertExist(t, filepath.Join(dir2, ".gemini/antigravity-cli/cache/onboarding.json"))
	assertNotExist(t, filepath.Join(dir2, ".gemini/config/hooks.json"), "真家目錄沒有 hook 就不接")
	assertNotExist(t, filepath.Join(dir2, ".gemini/antigravity-cli/settings.json"), "真家目錄沒有 settings 就不複製")
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p, body string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertDir(t *testing.T, p string) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil || !fi.IsDir() {
		t.Fatalf("%s must be a real directory: %v", p, err)
	}
}

func assertSymlink(t *testing.T, p, msg string) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s: %s is not a symlink: %v", msg, p, err)
	}
}

func assertNotSymlink(t *testing.T, p, msg string) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("%s: %s must be a plain file: %v", msg, p, err)
	}
}

func assertExist(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("%s must exist: %v", p, err)
	}
}

func assertNotExist(t *testing.T, p, msg string) {
	t.Helper()
	if _, err := os.Lstat(p); err == nil {
		t.Fatalf("%s: %s must not exist", msg, p)
	}
}

func hasTrimmedLine(out, want string) bool {
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) == want {
			return true
		}
	}
	return false
}
