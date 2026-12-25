package voicecall

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
)

const (
	EnvAudio = "ALSA_CONFIG_PATH"
	EnvLogin = "CLAUDE_SECURESTORAGE_CONFIG_DIR"

	audioDir   = "voice-call"
	confFile   = "asound.conf"
	ownerFile  = "owner.json"
	socketFile = "audio.sock"
	pluginGlob = "agm-*.so"
	alsaBase   = "/usr/share/alsa/alsa.conf"
)

func Dir(dataDir string) string { return filepath.Join(dataDir, audioDir) }

func PhoneEnv(dataDir, loginDir string) map[string]string {
	return map[string]string{EnvAudio: filepath.Join(Dir(dataDir), confFile), EnvLogin: loginDir}
}

type ALSA struct {
	Dir string

	mu     sync.Mutex
	opened bool
}

func NewALSA(dataDir string) *ALSA { return &ALSA{Dir: Dir(dataDir)} }

func (a *ALSA) path(name string) string { return filepath.Join(a.Dir, name) }

func pluginFile() string {
	sum := sha256.Sum256(alsaPlugin)
	return "agm-" + hex.EncodeToString(sum[:8]) + ".so"
}

func (a *ALSA) Prepare() error {
	if len(alsaPlugin) == 0 {
		return nil
	}
	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(a.Dir, 0o700); err != nil {
		return err
	}
	conf := fmt.Sprintf(`<%s>
pcm_type.agm { lib %q }
pcm.agmcall { type agm socket %q }
pcm.!default { type plug slave.pcm "agmcall" }
`, alsaBase, a.path(pluginFile()), a.path(socketFile))
	if err := errors.Join(a.install(pluginFile(), alsaPlugin), a.install(confFile, []byte(conf))); err != nil {
		return err
	}
	old, err := filepath.Glob(a.path(pluginGlob))
	for _, f := range old {
		if f != a.path(pluginFile()) {
			err = errors.Join(err, os.Remove(f))
		}
	}
	return err
}

func (a *ALSA) install(name string, data []byte) error {
	if old, err := os.ReadFile(a.path(name)); err == nil && bytes.Equal(old, data) {
		return nil
	}
	tmp, err := os.CreateTemp(a.Dir, name+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), a.path(name))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

func (a *ALSA) record(owner Owner) error {
	raw, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	return os.WriteFile(a.path(ownerFile), raw, 0o600)
}

func (a *ALSA) Leftover() (*Owner, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.opened {
		return nil, nil
	}
	raw, err := os.ReadFile(a.path(ownerFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := a.remove(socketFile); err != nil {
		return nil, err
	}
	var owner Owner
	if err := json.Unmarshal(raw, &owner); err != nil || owner.BotID == "" || owner.RunID == "" {
		slog.Warn("voice call: the record of the previous call is unreadable", "error", err)
		return nil, a.remove(ownerFile)
	}
	return &owner, nil
}

func (a *ALSA) Settled() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.opened {
		return nil
	}
	return a.remove(ownerFile)
}

func (a *ALSA) remove(name string) error {
	if err := os.Remove(a.path(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (a *ALSA) drop() error { return errors.Join(a.remove(ownerFile), a.remove(socketFile)) }
