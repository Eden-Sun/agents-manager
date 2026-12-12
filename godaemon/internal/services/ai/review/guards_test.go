package review

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func TestSafePartAndFingerprintShape(t *testing.T) {
	if got := safePart("aZ09.-+_ /é`{"); got != "aZ09.-+______" {
		t.Fatal(got)
	}
	hex64 := strings.Repeat("0123456789abcdef", 4)
	for fp, want := range map[string]bool{hex64: true, strings.ToUpper(hex64): true, hex64[:63]: false, hex64 + "0": false, hex64[:63] + "g": false, hex64[:63] + "G": false, hex64[:63] + "/": false, hex64[:63] + ":": false, hex64[:63] + "@": false, hex64[:63] + "`": false} {
		if fingerprintOK(fp) != want {
			t.Fatal(fp, want)
		}
	}
}

func TestBrokenOrIncompleteRecordsAreNotLoaded(t *testing.T) {
	dir, files := t.TempDir(), localfs.New()
	path := LedgerPath(dir, "claude", "1")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	full := map[string]string{"kind": "claude", "version": "1", "status": "pending", "asked_at": "t"}
	for _, drop := range []string{"", "kind", "version", "status", "asked_at"} {
		rec := map[string]string{}
		for k, v := range full {
			if k != drop {
				rec[k] = v
			}
		}
		raw, _ := json.Marshal(rec)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := Load(bg, files, dir, "claude", "1"); ok != (drop == "") {
			t.Fatal(drop, ok)
		}
	}
	if err := os.WriteFile(path, []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := Load(bg, files, dir, "claude", "1"); ok {
		t.Fatal("壞掉的 JSON")
	}
	short := filepath.Join(dir, LedgerDir, "fp-short.json")
	raw, _ := json.Marshal(full)
	if err := os.WriteFile(short, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadFingerprint(bg, files, dir, "short"); ok {
		t.Fatal("不是 64 位 hex 的指紋不拿來拼路徑")
	}
}

func TestSaveFailsWhenEitherLedgerFileCannotBeWritten(t *testing.T) {
	dir, files := t.TempDir(), localfs.New()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := Record{Kind: "claude", Version: "1", Status: "pending", AskedAt: "t"}
	if Save(bg, files, blocker, rec) == nil {
		t.Fatal("目錄建不起來")
	}
	rec.Fingerprint = strings.Repeat("a", 64)
	if err := os.MkdirAll(fingerprintPath(dir, rec.Fingerprint), 0o755); err != nil {
		t.Fatal(err)
	}
	if Save(bg, files, dir, rec) == nil {
		t.Fatal("指紋帳本寫不進去")
	}
	if _, err := os.Stat(LedgerPath(dir, "claude", "1")); err == nil {
		t.Fatal("指紋帳本失敗就不寫版本帳本")
	}
}

func TestRustLinesAndCriteriaNeedBothWords(t *testing.T) {
	for in, want := range map[string][]string{"a\nb": {"a", "b"}, "a\n": {"a"}, "a\r\n": {"a"}, "\n": {""}} {
		if got := rustLines(in); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q → %q", in, got)
		}
	}
	if len(rustLines("")) != 0 {
		t.Fatal(rustLines(""))
	}
	got := CriteriaOf("用得上的東西\n標準以外\n判斷用得上的標準\n- x\n回報\n")
	if got != "判斷用得上的標準\n- x" {
		t.Fatal(got)
	}
}

func TestTheTriageDigestStopsAtFortyLines(t *testing.T) {
	var items []string
	for i := 0; i < maxTriageLines+5; i++ {
		items = append(items, fmt.Sprintf(`{"entry_id":"e","verdict":"guard","reason":"r%d"}`, i))
	}
	got := TriageDigest(&triageledger.Row{Verdicts: json.RawMessage("[" + strings.Join(items, ",") + "]")})
	if lines := strings.Split(got, "\n"); len(lines) != maxTriageLines || lines[maxTriageLines-1] != "[guard]  — r39" {
		t.Fatal(len(lines))
	}
}

func TestTheFingerprintIsTheRustInputHashed(t *testing.T) {
	str := func(s string) string { out, _ := serdejson.MarshalString(s); return out }
	schema := `{"additionalProperties":false,"properties":{"recommend":{"enum":["upgrade_now","can_wait","hold","unknown"],"type":"string"},"summary":{"items":{"type":"string"},"type":"array"},"watchlist":{"items":{"type":"string"},"type":"array"}},"required":["summary","recommend","watchlist"],"type":"object"}`
	hash := func(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
	cfg := Config{Enabled: true, UseKnown: true, Model: "claude-opus-5-5", Effort: "low", Endpoint: "https://api.anthropic.com/v1/messages", TimeoutMS: 60000, KeyFile: "/k"}
	j := Job{Kind: "codex", To: "2", From: "1", Changelog: "c\n", Criteria: "標準"}
	want := `["codex","1","2","c\n","標準",` + str(System) + `,"claude-opus-5-5","low","https://api.anthropic.com/v1/messages",60000,"/k",1500,` + schema + `]`
	if Fingerprint(j, cfg) != hash(want) {
		t.Fatal("指紋輸入要跟 Rust 的 json!([...]).to_string() 一致")
	}
	j.From, cfg.UseKnown = "", false
	want = `["codex",null,"2","c\n","標準",` + str(System) + `,null,null,"https://api.anthropic.com/v1/messages",60000,"/k",1500,` + schema + `]`
	if Fingerprint(j, cfg) != hash(want) {
		t.Fatal("沒有舊版與沒有用途設定都是 null")
	}
}

func TestReadyNeedsTheUseCaseConfigured(t *testing.T) {
	r := newRig(t)
	r.cfg.UseKnown = false
	if r.Ready(bg) {
		t.Fatal("用途沒設定")
	}
}

func TestStartReportsABrokenFingerprintRecordAndAnUnwritableLedger(t *testing.T) {
	r := newRig(t, reply(okJSON(), "end_turn"))
	fp := Fingerprint(job(), r.cfg)
	if err := os.MkdirAll(filepath.Join(r.DataDir, LedgerDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fingerprintPath(r.DataDir, fp), []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(bg, job(), false); err == nil || len(r.pending) != 0 {
		t.Fatal("壞掉的指紋帳本要回錯")
	}
	blocked := newRig(t, reply(okJSON(), "end_turn"))
	blocked.DataDir = filepath.Join(blocked.DataDir, "file")
	if err := os.WriteFile(blocked.DataDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := blocked.Start(bg, job(), false); err == nil || len(blocked.pending) != 0 {
		t.Fatal("占位寫不進去就不跑")
	}
}

func TestAMissingDiffRunnerOnlySkipsTheDiffAndTheRunKeepsTheReservation(t *testing.T) {
	r := newRig(t, reply(okJSON(), "end_turn"))
	j := job()
	j.BinaryDiff = &BinaryDiff{Script: "s", Old: "o", New: "n"}
	if _, err := r.Start(bg, j, false); err != nil {
		t.Fatal(err)
	}
	rec, _ := LoadFingerprint(bg, r.Files, r.DataDir, Fingerprint(j, r.cfg))
	rec.AskedAt = "2000-01-01T00:00:00.000Z"
	if err := Save(bg, r.Files, r.DataDir, rec); err != nil {
		t.Fatal(err)
	}
	r.settle()
	done, _ := r.LoadJob(bg, j)
	if done.Status != "completed" || done.AskedAt != "2000-01-01T00:00:00.000Z" || strings.Contains(r.api.prompts[0], diffLabel) {
		t.Fatal(done)
	}
	gone := newRig(t, reply(okJSON(), "end_turn"))
	if _, err := gone.Start(bg, job(), false); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(gone.DataDir, LedgerDir)); err != nil {
		t.Fatal(err)
	}
	gone.settle()
	if rec, ok := gone.LoadJob(bg, job()); !ok || rec.Status != "completed" || rec.AskedAt == "" || rec.AskedAt > db.Now() {
		t.Fatal("占位不見了也照樣落帳", rec)
	}
}
