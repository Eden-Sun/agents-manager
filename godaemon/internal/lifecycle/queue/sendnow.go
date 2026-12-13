package queue

import (
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	SendNowMinVersion = "2.1.275"
	SteerMinVersion   = "2.1.281"
	CodexMinVersion   = "0.159.0"
	AgyMinVersion     = "1.5.25"
)

type Refusal int

const (
	Allowed Refusal = iota
	UnsupportedKind
	CliTooOld
	VersionUnknown
	CodexTooOld
	CodexVersionUnknown
	CodexRestartNeeded
	AgyRestartNeeded
	AgyVersionUnknown
	AgyTooOld
	AgyWaitingOnBackground
)

var refusalCodes = map[Refusal]string{
	UnsupportedKind:        "send_now_unsupported_kind",
	CliTooOld:              "send_now_cli_too_old",
	VersionUnknown:         "send_now_version_unknown",
	CodexTooOld:            "send_now_codex_too_old",
	CodexVersionUnknown:    "send_now_codex_version_unknown",
	CodexRestartNeeded:     "send_now_codex_restart_needed",
	AgyRestartNeeded:       "send_now_agy_restart_needed",
	AgyVersionUnknown:      "send_now_agy_version_unknown",
	AgyTooOld:              "send_now_agy_too_old",
	AgyWaitingOnBackground: "send_now_agy_waiting_background",
}

var refusalMessages = map[Refusal]string{
	UnsupportedKind:        "插隊送出只有 claude 有（2.1.275 的 send-now 鍵）；這顆 bot 照舊排隊。",
	CliTooOld:              "這個 run 跑的 claude 比 " + SendNowMinVersion + " 舊，沒有 send-now 鍵；重啟套用新版後才能插隊。",
	VersionUnknown:         "還不知道這個 run 跑的 claude 版本（statusLine 尚未回報），不賭那顆鍵。",
	CodexTooOld:            "這個 run 跑的 codex 比 " + CodexMinVersion + " 舊，沒有 instant_interrupt；重啟套用新版後才能插隊。",
	CodexVersionUnknown:    "還不知道這個 run 跑的 codex 版本（畫面上的版本行尚未讀到），不賭 instant_interrupt。",
	CodexRestartNeeded:     "這個 run 啟動時沒帶 instant_interrupt 參數（在打開 [codex] instant_interrupt 之前就起的）；重啟這顆 bot 後才能插隊。",
	AgyRestartNeeded:       "這個 run 啟動時沒帶 queuedMessages: send-immediately（在打開 [agy] send_now_steer 之前就起的）；重啟這顆 bot 後才能插隊。若 bot 的啟動參數帶的是 --settings 檔案（無法合併），重啟也不會帶上，這顆 bot 不能插隊送出。",
	AgyWaitingOnBackground: "agy 還在等背景工作：這一句不插進進行中的回合，照一般方式排隊，等它閒置後依 agy 的插話規則送進去。",
	AgyVersionUnknown:      "還不知道這個 run 跑的 agy 版本（啟動時沒探到），不賭 send-immediately。",
	AgyTooOld:              "這個 run 跑的 agy 比 " + AgyMinVersion + " 舊，沒有 send-immediately；重啟套用新版後才能插隊。",
}

func (r Refusal) Code() string    { return refusalCodes[r] }
func (r Refusal) Message() string { return refusalMessages[r] }

type Mode int

const (
	NoMode Mode = iota
	ClaudeKey
	ClaudeSteer
	CodexSteer
	AgySteer
)

func claudeRunning(statusJSON *string) ([]uint64, bool) {
	if statusJSON == nil {
		return nil, false
	}
	v, err := serdejson.DecodeAny(*statusJSON)
	if err != nil {
		return nil, false
	}
	object, _ := v.(map[string]any)
	version, ok := object["version"].(string)
	if !ok {
		return nil, false
	}
	return rstime.ParseVersion(version)
}

func atLeast(running []uint64, minimum string) bool {
	m, ok := rstime.ParseVersion(minimum)
	return ok && slices.Compare(running, m) >= 0
}

func Supported(kind string, statusJSON *string) Refusal {
	if (kind != "claude" && kind != kinds.MuseClaude) {
		return UnsupportedKind
	}
	running, ok := claudeRunning(statusJSON)
	if !ok {
		return VersionUnknown
	}
	if !atLeast(running, SendNowMinVersion) {
		return CliTooOld
	}
	return Allowed
}

func cliRunning(version *string) ([]uint64, bool) {
	if version == nil {
		return nil, false
	}
	return rstime.ParseVersion(*version)
}

func Gate(kind string, statusJSON, running *string, flagOn, launchedWithFlag bool) (Mode, Refusal) {
	switch {
	case (kind == "claude" || kind == kinds.MuseClaude):
		if r := Supported(kind, statusJSON); r != Allowed {
			return NoMode, r
		}
		if v, _ := claudeRunning(statusJSON); atLeast(v, SteerMinVersion) {
			return ClaudeSteer, Allowed
		}
		return ClaudeKey, Allowed
	case kind == "codex" && flagOn:
		if !launchedWithFlag {
			return NoMode, CodexRestartNeeded
		}
		v, ok := cliRunning(running)
		if !ok {
			return NoMode, CodexVersionUnknown
		}
		if !atLeast(v, CodexMinVersion) {
			return NoMode, CodexTooOld
		}
		return CodexSteer, Allowed
	case kind == "agy" && flagOn:
		if !launchedWithFlag {
			return NoMode, AgyRestartNeeded
		}
		v, ok := cliRunning(running)
		if !ok {
			return NoMode, AgyVersionUnknown
		}
		if !atLeast(v, AgyMinVersion) {
			return NoMode, AgyTooOld
		}
		return AgySteer, Allowed
	}
	return NoMode, UnsupportedKind
}

func GateForRun(kind string, run db.Run, codexRunning *string, codexOn, agyOn bool) (Mode, Refusal) {
	if kind == "agy" {
		return Gate(kind, run.StatusJSON, run.CliVersion, agyOn, run.AgySendNow != nil && *run.AgySendNow == 1)
	}
	return Gate(kind, run.StatusJSON, codexRunning, codexOn, run.CodexInstantInterrupt != nil && *run.CodexInstantInterrupt == 1)
}
