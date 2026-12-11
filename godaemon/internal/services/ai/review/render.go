package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const DiffTimeout = 150 * time.Second

type modelOut struct {
	Summary   []string `json:"summary"`
	Recommend string   `json:"recommend"`
	Watchlist []string `json:"watchlist"`
}

func lineOK(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= MaxLineChars
}

func allOK(xs []string) bool {
	for _, x := range xs {
		if !lineOK(x) {
			return false
		}
	}
	return true
}

func ValidateAndRender(text, kind, model string, withDiff, withTriage bool) (string, string) {
	var out modelOut
	if serdejson.UnmarshalWithOptions([]byte(strings.TrimSpace(text)), &out, serdejson.UnmarshalOptions{DenyUnknownFields: true}) != nil {
		return "", "schema"
	}
	if len(out.Summary) < 3 || len(out.Summary) > 5 || !allOK(out.Summary) {
		return "", "summary"
	}
	if !slices.Contains(Recommend, out.Recommend) {
		return "", "recommend"
	}
	if len(out.Watchlist) > 5 || !allOK(out.Watchlist) {
		return "", "watchlist"
	}
	var r strings.Builder
	for _, l := range out.Summary {
		r.WriteString(strings.TrimSpace(l))
		r.WriteByte('\n')
	}
	r.WriteString("建議：" + RecommendLabel(out.Recommend) + "\n")
	if len(out.Watchlist) > 0 {
		ws := make([]string, len(out.Watchlist))
		for i, w := range out.Watchlist {
			ws[i] = strings.TrimSpace(w)
		}
		r.WriteString("提防：" + strings.Join(ws, "；") + "\n")
	}
	basis := []string{"changelog"}
	if withDiff {
		basis = append(basis, "binary 差集")
	}
	if withTriage {
		basis = append(basis, "分診帳本")
	}
	r.WriteString("—— Claude API（" + model + "）依 " + strings.Join(basis, "＋") + " 判讀，**未實測**（沒有裝新版、沒有跑過）。")
	switch kind {
	case "herdr":
		r.WriteString("只做解析；驗證與升級窗口另請 AGM 處理。")
	case "codex":
		r.WriteString("需要實測時另行安排。")
	case "agy", "grok":
		r.WriteString("只做解析；升級由使用者在各主機自己執行，要實測再另請 AGM 處理。")
	}
	return r.String(), ""
}

type BinaryDiff struct {
	Script string
	Old    string
	New    string
}

type Job struct {
	Kind       string
	To         string
	From       *string
	Changelog  string
	SourceURL  string
	Criteria   string
	BinaryDiff *BinaryDiff
}

func RunBinaryDiff(ctx context.Context, d BinaryDiff) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, DiffTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-I", d.Script, d.Old, d.New, "--timeout", "120", "--max-bytes", strconv.Itoa(MaxDiffChars), "--max-lines", "300")
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(out), "�"))
	return text, text != ""
}

type FingerprintConfig struct {
	Model     *string
	Effort    *string
	Endpoint  string
	TimeoutMS uint64
	KeyFile   string
}

func Fingerprint(job Job, cfg FingerprintConfig) (string, error) {
	input := []any{job.Kind, job.From, job.To, job.Changelog, job.Criteria, System, cfg.Model, cfg.Effort, cfg.Endpoint, cfg.TimeoutMS, cfg.KeyFile, MaxTokens, OutputSchema()}
	b, err := serdejson.MarshalSorted(input)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func Load(dataDir, kind, version string) (Record, bool) {
	return loadPath(LedgerPath(dataDir, kind, version))
}

func LoadFingerprint(dataDir, fp string) (Record, bool) {
	p, ok := FingerprintPath(dataDir, fp)
	if !ok {
		return Record{}, false
	}
	return loadPath(p)
}

func LoadJob(dataDir string, job Job, cfg FingerprintConfig) (Record, bool) {
	if fp, err := Fingerprint(job, cfg); err == nil {
		if r, ok := LoadFingerprint(dataDir, fp); ok {
			return r, true
		}
	}
	r, ok := Load(dataDir, job.Kind, job.To)
	if ok && r.Fingerprint == "" {
		return r, true
	}
	return Record{}, false
}

func loadPath(p string) (Record, bool) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return Record{}, false
	}
	var r Record
	if json.Unmarshal(raw, &r) != nil {
		return Record{}, false
	}
	return r, true
}

func Save(ctx context.Context, dataDir string, r Record) error {
	if r.Fingerprint != "" && !ValidFingerprint(r.Fingerprint) {
		return errors.New("invalid review fingerprint")
	}
	if r.Fingerprint != "" {
		if err := savePath(ctx, filepath.Join(dataDir, LedgerDir, "fp-"+r.Fingerprint+".json"), r); err != nil {
			return err
		}
	}
	return savePath(ctx, LedgerPath(dataDir, r.Kind, r.Version), r)
}

func savePath(ctx context.Context, p string, r Record) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return err
	}
	return localfs.New().WriteFileAtomic(ctx, p, bytes.TrimSuffix(buf.Bytes(), []byte("\n")), 0o600)
}
