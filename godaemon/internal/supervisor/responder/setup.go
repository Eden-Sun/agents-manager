package responder

import (
	"context"
	"path/filepath"
	"strconv"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const PatrolBotName = "AGM"

var Candidates = [3]string{"fable", "opus", "sonnet"}

func Candidate(model string) string {
	for _, c := range Candidates {
		if c == model {
			return c
		}
	}
	return "fable"
}

func OtherCandidate(candidate string) string {
	if candidate == "fable" {
		return "opus"
	}
	return "fable"
}

func WithoutRemoteControl(args []string) ([]string, bool) {
	out := make([]string, 0, len(args))
	found := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--remote-control":
			found = true
			if i+1 < len(args) && !startsWithDash(args[i+1]) {
				i++
			}
		case len(arg) >= len("--remote-control=") && arg[:len("--remote-control=")] == "--remote-control=":
			found = true
		default:
			out = append(out, arg)
		}
	}
	if !found {
		return nil, false
	}
	return out, true
}

func startsWithDash(s string) bool {
	return len(s) > 0 && s[0] == '-'
}

func SharedAgentMD() string {
	return sharedAgentMD
}

func PatrolRuntimeJSON(port int, botID string, responderID *string, dataDir string) map[string]any {
	return map[string]any{
		"daemon_url":       "http://127.0.0.1:" + strconv.Itoa(port),
		"manager_bot_id":   botID,
		"responder_bot_id": strOrNil(responderID),
		"bot_id":           botID,
		"role":             "patrol",
		"self_bot_id":      botID,
		"data_dir":         dataDir,
		"supervisor_id":    store.SupervisorID,
	}
}

type DeployInput struct {
	Dir         string
	Port        int
	DataDir     string
	BotID       string
	ResponderID *string
	Persona     string
	CLI         []byte
}

type Deployed struct {
	Cwd    string
	AgmCLI string
}

func writeAtomic(ctx context.Context, fsys ports.LocalFS, path string, data []byte) error {
	return fsys.WriteFileAtomic(ctx, path, data, 0o644)
}

func runtimeBytes(in DeployInput) ([]byte, error) {
	return serdejson.MarshalPrettySorted(PatrolRuntimeJSON(in.Port, in.BotID, in.ResponderID, in.DataDir))
}

func DeployFiles(ctx context.Context, fsys ports.LocalFS, in DeployInput) (Deployed, error) {
	if err := deployDir(in.Dir); err != nil {
		return Deployed{}, err
	}
	if err := fsys.MkdirAll(ctx, filepath.Join(in.Dir, "bin"), 0o755); err != nil {
		return Deployed{}, err
	}
	if err := writeAtomic(ctx, fsys, filepath.Join(in.Dir, "CLAUDE.md"), []byte(SharedAgentMD())); err != nil {
		return Deployed{}, err
	}
	if err := writeAtomic(ctx, fsys, filepath.Join(in.Dir, "persona.md"), []byte(in.Persona)); err != nil {
		return Deployed{}, err
	}
	rt, err := runtimeBytes(in)
	if err != nil {
		return Deployed{}, err
	}
	if err := writeAtomic(ctx, fsys, filepath.Join(in.Dir, "runtime.json"), rt); err != nil {
		return Deployed{}, err
	}
	if _, err := fsys.Stat(ctx, filepath.Join(in.Dir, "handoff.md")); err != nil {
		if err := writeAtomic(ctx, fsys, filepath.Join(in.Dir, "handoff.md"), []byte("# AGM 管理摘要\n\n（尚未寫入。權威紀錄在 AG Man 資料庫。）\n")); err != nil {
			return Deployed{}, err
		}
	}
	if err := fsys.WriteFileAtomic(ctx, filepath.Join(in.Dir, "bin", "agm"), in.CLI, 0o755); err != nil {
		return Deployed{}, err
	}
	return Deployed{Cwd: in.Dir, AgmCLI: "deployed"}, nil
}

func deployDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return bad("deploy dir must be an absolute path, got " + strconv.Quote(dir))
	}
	return nil
}

func WriteRuntimeJSON(ctx context.Context, fsys ports.LocalFS, in DeployInput) error {
	st, err := fsys.Stat(ctx, in.Dir)
	if err != nil || !st.IsDir() {
		return nil
	}
	rt, err := runtimeBytes(in)
	if err != nil {
		return err
	}
	return writeAtomic(ctx, fsys, filepath.Join(in.Dir, "runtime.json"), rt)
}
