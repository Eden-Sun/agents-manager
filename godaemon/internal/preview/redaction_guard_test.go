package preview

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	const notSecret = "只有路徑、port、pid、狀態等非憑證欄位"
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[LocalHerdr]("LocalHerdr"),
		redactguard.Of[LocalProbe]("LocalProbe"),
		redactguard.Of[ShellExec]("ShellExec"),
		redactguard.Of[ShellHosts]("ShellHosts"),
		redactguard.Of[Sessions]("Sessions"),
		redactguard.Of[LanSwitch]("LanSwitch"),
		redactguard.Of[EventEmitter]("EventEmitter"),
		redactguard.Exempt[LocalEnv]("LocalEnv", "介面、主機世代、session 名與 pid，非憑證"),
		redactguard.Exempt[HostShell]("HostShell", "介面與主機名，非憑證"),
		redactguard.Exempt[LocalShell]("LocalShell", "只有介面"),
		redactguard.Exempt[LiveEnvs]("LiveEnvs", "介面與管理 session 名，非憑證"),
		redactguard.Exempt[LiveSettings]("LiveSettings", "介面與函式"),
		redactguard.Exempt[LiveEvents]("LiveEvents", "只有介面"),
		redactguard.Of[Proxy]("Proxy"),
		redactguard.Of[Env]("Env"),
		redactguard.Of[RemoteShell]("RemoteShell"),
		redactguard.Of[TunnelOps]("TunnelOps"),
		redactguard.Of[FileSource]("FileSource"),
		redactguard.Of[ExternalAccess]("ExternalAccess"),
		redactguard.Of[Status]("Status"),
		redactguard.Of[Relation]("Relation"),
		redactguard.Exempt[Tunnel]("Tunnel", "ID 只是轉發識別、不是憑證；票與 session token 存在 Proxy 的未匯出指標欄位"),
		redactguard.Exempt[RepoKey]("RepoKey", notSecret),
		redactguard.Exempt[ViteProc]("ViteProc", notSecret),
		redactguard.Exempt[Listener]("Listener", notSecret),
		redactguard.Exempt[Observed]("Observed", notSecret),
		redactguard.Exempt[Next]("Next", notSecret),
		redactguard.Exempt[Rechecks]("Rechecks", "bot id 與時間戳"),
		redactguard.Exempt[RemoteEnv]("RemoteEnv", notSecret),
		redactguard.Of[Envs]("Envs"),
		redactguard.Of[Events]("Events"),
		redactguard.Of[Settings]("Settings"),
		redactguard.Exempt[PreviewCfg]("PreviewCfg", "proxy port 與公開網址，非憑證"),
		redactguard.Exempt[Row]("Row", notSecret),
		redactguard.Exempt[StartReq]("StartReq", notSecret),
		redactguard.Of[Deps]("Deps"),
		redactguard.Exempt[Service]("Service", "只有 bot id、時間戳與計數；票與 session token 只在 Proxy"),
	})
}
