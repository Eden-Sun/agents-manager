package remotecargo

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type health struct {
	Reachable bool    `json:"reachable"`
	CheckedAt string  `json:"checked_at"`
	Target    string  `json:"target"`
	Reason    *string `json:"reason,omitempty"`
}

func healthTargetPath(dataDir, target string) string {
	return filepath.Join(dataDir, fmt.Sprintf("remote-cargo-health.%016x.json", fnv1a64(target)))
}

func nowTimestamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func readHealth(dataDir, target string) (health, bool) {
	raw, err := os.ReadFile(healthTargetPath(dataDir, target))
	if err != nil {
		return health{}, false
	}
	var h health
	if json.Unmarshal(raw, &h) != nil || h.Target != target {
		return health{}, false
	}
	return h, true
}

func recordHealth(dataDir string, h health) error {
	body, err := json.Marshal(h)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dataDir, fmt.Sprintf("remote-cargo-health.json.%d.tmp", os.Getpid()))
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, healthTargetPath(dataDir, h.Target)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
