package webpush

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	MaxSubscriptions = 50
	privateFileMode  = 0o600
)

var settingKeys = []string{
	"main_bots",
	"jev_filter",
	"hosts",
	"other_bots",
	"updates",
	"reset_credits",
	"auth",
	"quota",
	"schedules",
	"ops",
	"new_models",
	"suppress_when_desktop_active",
}

type Subscription struct {
	Endpoint  string  `json:"endpoint"`
	P256dh    string  `json:"p256dh"`
	Auth      string  `json:"auth"`
	CreatedAt string  `json:"created_at" serde:"default"`
	Origin    *string `json:"origin,omitempty"`
}

type vapidFile struct {
	PrivateKey string `json:"private_key"`
}

func vapidPath(dir string) string    { return filepath.Join(dir, "vapid.json") }
func subsPath(dir string) string     { return filepath.Join(dir, "push-subscriptions.json") }
func settingsPath(dir string) string { return filepath.Join(dir, "push-settings.json") }
func buildPath(dir string) string    { return filepath.Join(dir, "push-last-build") }
func resetSeenPath(dir string) string {
	return filepath.Join(dir, "push-reset-seen.json")
}

func WritePrivate(ctx context.Context, lfs ports.LocalFS, path string, data []byte) error {
	return lfs.WriteFileAtomic(ctx, path, data, privateFileMode)
}

var vapidMu sync.Mutex

func loadOrCreateKey(ctx context.Context, lfs ports.LocalFS, dir string) (*ecdsa.PrivateKey, error) {
	vapidMu.Lock()
	defer vapidMu.Unlock()
	p := vapidPath(dir)
	raw, err := lfs.ReadFile(ctx, p, 0)
	switch {
	case err == nil:
		var vf vapidFile
		if err := serdejson.Unmarshal(raw, &vf); err == nil && vf.PrivateKey != "" {
			if sk, err := ParsePrivateKeyB64(vf.PrivateKey); err == nil {
				return sk, nil
			}
		}
		keepUnparseable(ctx, lfs, p, raw)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	sk, err := GenerateVAPIDKey()
	if err != nil {
		return nil, err
	}
	b64, err := PrivateKeyToB64(sk)
	if err != nil {
		return nil, err
	}
	data, err := serdejson.Marshal(vapidFile{PrivateKey: b64})
	if err != nil {
		return nil, err
	}
	if err := WritePrivate(ctx, lfs, p, data); err != nil {
		return nil, err
	}
	return sk, nil
}

func readSubs(ctx context.Context, lfs ports.LocalFS, dir string) ([]Subscription, error) {
	raw, err := lfs.ReadFile(ctx, subsPath(dir), 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var subs []Subscription
	if err := serdejson.Unmarshal(raw, &subs); err != nil {
		keepUnparseable(ctx, lfs, subsPath(dir), raw)
		return nil, nil
	}
	return subs, nil
}

func keepUnparseable(ctx context.Context, lfs ports.LocalFS, path string, raw []byte) {
	kept := path + ".unparseable"
	if _, err := lfs.ReadFile(ctx, kept, 0); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err := WritePrivate(ctx, lfs, kept, raw); err != nil {
		slog.Error("web push: a state file does not parse and could not be set aside before it is replaced", "path", path, "error", err)
		return
	}
	slog.Error("web push: a state file does not parse; a copy is kept before it is replaced", "path", path, "kept", kept)
}

func loadSubs(ctx context.Context, lfs ports.LocalFS, dir string) []Subscription {
	subs, err := readSubs(ctx, lfs, dir)
	if err != nil {
		return nil
	}
	return subs
}

func saveSubs(ctx context.Context, lfs ports.LocalFS, dir string, subs []Subscription) error {
	if subs == nil {
		subs = []Subscription{}
	}
	data, err := serdejson.Marshal(subs)
	if err != nil {
		return err
	}
	return WritePrivate(ctx, lfs, subsPath(dir), data)
}

func SettingEnabled(ctx context.Context, lfs ports.LocalFS, dir, key string) bool {
	raw, err := lfs.ReadFile(ctx, settingsPath(dir), 0)
	if err != nil {
		return true
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return true
	}
	m, ok := v.(map[string]any)
	if !ok {
		return true
	}
	b, ok := m[key].(bool)
	if !ok {
		return true
	}
	return b
}

func settingsMap(ctx context.Context, lfs ports.LocalFS, dir string) map[string]any {
	out := make(map[string]any, len(settingKeys))
	for _, k := range settingKeys {
		out[k] = SettingEnabled(ctx, lfs, dir, k)
	}
	return out
}

func BuildChanged(ctx context.Context, lfs ports.LocalFS, dir, sha string) bool {
	p := buildPath(dir)
	var prev string
	hasPrev := false
	if raw, err := lfs.ReadFile(ctx, p, 0); err == nil {
		prev = strings.TrimSpace(string(raw))
		hasPrev = true
	}
	if !hasPrev || prev != sha {
		_ = WritePrivate(ctx, lfs, p, []byte(sha))
	}
	return hasPrev && prev != "" && prev != sha
}

func loadResetSeen(ctx context.Context, lfs ports.LocalFS, dir string) map[string]int64 {
	raw, err := lfs.ReadFile(ctx, resetSeenPath(dir), 0)
	if err != nil {
		return map[string]int64{}
	}
	var out map[string]int64
	if err := serdejson.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]int64{}
	}
	return out
}

func saveResetSeen(ctx context.Context, lfs ports.LocalFS, dir string, seen map[string]int64) error {
	if seen == nil {
		seen = map[string]int64{}
	}
	data, err := serdejson.Marshal(seen)
	if err != nil {
		return err
	}
	return WritePrivate(ctx, lfs, resetSeenPath(dir), data)
}
