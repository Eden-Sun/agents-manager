package review

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	LedgerDir    = "changelog-review"
	pendingStale = 900 * time.Second
	ledgerCap    = 4 << 20
)

type Record struct {
	Fingerprint  string  `json:"fingerprint"`
	Kind         string  `json:"kind"`
	Version      string  `json:"version"`
	FromVersion  *string `json:"from_version"`
	Status       string  `json:"status"`
	AskedAt      string  `json:"asked_at"`
	AnsweredAt   *string `json:"answered_at"`
	Model        *string `json:"model"`
	Result       *string `json:"result"`
	ErrorKind    *string `json:"error_kind"`
	FellBack     bool    `json:"fell_back"`
	InputTokens  *int64  `json:"input_tokens"`
	OutputTokens *int64  `json:"output_tokens"`
}

func safePart(s string) string {
	return strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '+' {
			return c
		}
		return '_'
	}, s)
}

func LedgerPath(dataDir, kind, version string) string {
	return filepath.Join(dataDir, LedgerDir, safePart(kind)+"-"+safePart(version)+".json")
}

func fingerprintOK(fp string) bool {
	if len(fp) != 64 {
		return false
	}
	for i := 0; i < len(fp); i++ {
		c := fp[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func fingerprintPath(dataDir, fp string) string {
	return filepath.Join(dataDir, LedgerDir, "fp-"+fp+".json")
}

func parseRecord(raw []byte) (Record, error) {
	var rec Record
	if err := serdejson.UnmarshalWithOptions(raw, &rec, serdejson.UnmarshalOptions{DefaultMissingFields: true}); err != nil {
		return Record{}, err
	}
	if rec.Kind == "" || rec.Version == "" || rec.Status == "" || rec.AskedAt == "" {
		return Record{}, errors.New("review record is missing a required field")
	}
	return rec, nil
}

func readRecord(ctx context.Context, files ports.LocalFS, path string) (Record, bool) {
	raw, err := files.ReadFile(ctx, path, ledgerCap)
	if err != nil {
		return Record{}, false
	}
	rec, err := parseRecord(raw)
	return rec, err == nil
}

func Load(ctx context.Context, files ports.LocalFS, dataDir, kind, version string) (Record, bool) {
	return readRecord(ctx, files, LedgerPath(dataDir, kind, version))
}

func LoadFingerprint(ctx context.Context, files ports.LocalFS, dataDir, fp string) (Record, bool) {
	if !fingerprintOK(fp) {
		return Record{}, false
	}
	return readRecord(ctx, files, fingerprintPath(dataDir, fp))
}

func savePath(ctx context.Context, files ports.LocalFS, path string, rec Record) error {
	raw, err := serdejson.MarshalPretty(rec)
	if err != nil {
		return err
	}
	if err := files.MkdirAll(ctx, filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return files.WriteFileAtomic(ctx, path, raw, 0o600)
}

func Save(ctx context.Context, files ports.LocalFS, dataDir string, rec Record) error {
	if rec.Fingerprint != "" {
		if !fingerprintOK(rec.Fingerprint) {
			return errors.New("invalid review fingerprint")
		}
		if err := savePath(ctx, files, fingerprintPath(dataDir, rec.Fingerprint), rec); err != nil {
			return err
		}
	}
	return savePath(ctx, files, LedgerPath(dataDir, rec.Kind, rec.Version), rec)
}

func isStale(rec Record, now time.Time) bool {
	asked, ok := rstime.ParseRFC3339(rec.AskedAt)
	if !ok {
		return true
	}
	return now.Sub(asked.Instant).Truncate(time.Second) > pendingStale
}

func LiveState(rec Record, now time.Time) string {
	switch rec.Status {
	case "completed":
		if rec.Result != nil && strings.TrimSpace(*rec.Result) != "" {
			return "done"
		}
	case "pending":
		if !isStale(rec, now) {
			return "pending"
		}
	}
	return ""
}
