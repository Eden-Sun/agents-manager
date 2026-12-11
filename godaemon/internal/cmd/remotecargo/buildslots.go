package remotecargo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const legacyHealthFile = "remote-cargo-health.json"

type BuildTarget struct{ r remoteCfg }

type BuildRemote struct {
	Enabled bool
	targets []BuildTarget
}

type RemoteRun = remoteRun

type Health = health

func ParseBuildRemote(raw []byte) (BuildRemote, error) {
	r, err := parseRemote(raw)
	if err != nil {
		return BuildRemote{}, err
	}
	out := BuildRemote{Enabled: r.Enabled}
	for _, t := range r.targets() {
		out.targets = append(out.targets, BuildTarget{r: t})
	}
	return out, nil
}

func (b BuildRemote) Targets() []BuildTarget {
	return append([]BuildTarget(nil), b.targets...)
}

func (t BuildTarget) Label() string      { return t.r.targetLabel() }
func (t BuildTarget) IsLocal() bool      { return t.r.isLocal() }
func (t BuildTarget) Host() string       { return t.r.Host }
func (t BuildTarget) RemoteRoot() string { return t.r.RemoteRoot }
func (t BuildTarget) MaxConcurrent() int { return t.r.MaxConcurrent }

func countRoot(r remoteCfg) string {
	root := strings.TrimRight(strings.TrimSpace(r.RemoteRoot), "/")
	if root == "" {
		return defaultRemote().RemoteRoot
	}
	return root
}

func SlotCounts(t BuildTarget, dataDir string, limit time.Duration) (uint64, uint64, error) {
	s := osStarter{}
	auth, err := authFor(s, t.r, dataDir)
	if err != nil {
		return 0, 0, err
	}
	cmd, err := hostShell(t.r, auth, countScript(countRoot(t.r)))
	if err != nil {
		return 0, 0, err
	}
	var out, errb bytes.Buffer
	code, err := runProc(s, cmd, runSpec{stdout: &out, stderr: &errb, stop: timeoutStop(limit)})
	if err != nil {
		return 0, 0, err
	}
	if code != 0 {
		return 0, 0, fmt.Errorf("數名額失敗：%s", strings.TrimSpace(string(bytes.ToValidUTF8(errb.Bytes(), []byte("�")))))
	}
	a, w, ok := parseCounts(string(bytes.ToValidUTF8(out.Bytes(), []byte("�"))))
	if !ok {
		return 0, 0, errors.New("數名額的輸出看不懂")
	}
	return a, w, nil
}

func ListRemoteRuns(dataDir string) []RemoteRun {
	runs := listRuns(dataDir)
	if runs == nil {
		return []RemoteRun{}
	}
	return runs
}

func parseHealthFile(path string) (health, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return health{}, false
	}
	var f struct {
		Reachable *bool   `json:"reachable"`
		CheckedAt *string `json:"checked_at"`
		Target    *string `json:"target"`
		Reason    *string `json:"reason"`
	}
	if json.Unmarshal(raw, &f) != nil || f.Reachable == nil || f.CheckedAt == nil || f.Target == nil {
		return health{}, false
	}
	return health{Reachable: *f.Reachable, CheckedAt: *f.CheckedAt, Target: *f.Target, Reason: f.Reason}, true
}

func ReadHealth(dataDir, target string) (Health, bool) {
	h, ok := parseHealthFile(healthTargetPath(dataDir, target))
	if !ok {
		h, ok = parseHealthFile(filepath.Join(dataDir, legacyHealthFile))
	}
	if !ok || h.Target != target {
		return health{}, false
	}
	return h, true
}
