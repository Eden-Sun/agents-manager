package admin

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

const pathsOnly = "carries share paths, host names and stat numbers only; no credentials or user file content"

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[RFSFrame]("RFSFrame"),
		redactguard.Of[PrivateFile]("PrivateFile"),
		redactguard.Of[ReadWithStat]("ReadWithStat"),
		redactguard.Of[PhotoResult]("PhotoResult"),
		redactguard.Of[RemoteFile]("RemoteFile"),
		redactguard.Exempt[ResolvedFolder]("ResolvedFolder", pathsOnly),
		redactguard.Exempt[OutboxEntry]("OutboxEntry", pathsOnly),
		redactguard.Exempt[PhotoStat]("PhotoStat", pathsOnly),
		redactguard.Exempt[RemoteSite]("RemoteSite", pathsOnly),
		redactguard.Exempt[LocalSite]("LocalSite", pathsOnly),
		redactguard.Exempt[ShareSite]("ShareSite", pathsOnly),
		redactguard.Exempt[SiteRow]("SiteRow", pathsOnly),
		redactguard.Exempt[FencedConn]("FencedConn", pathsOnly),
		redactguard.Exempt[Permit]("Permit", "semaphore handle only"),
		redactguard.Exempt[Semaphore]("Semaphore", "semaphore handle only"),
		redactguard.Exempt[UnsafeError]("UnsafeError", "fixed refusal reason from folder policy"),
		redactguard.Exempt[OtherError]("OtherError", "remote fs error text; never carries file content"),
		redactguard.Exempt[ClaudeTooOldError]("ClaudeTooOldError", "claude version string and fixed reason"),
		redactguard.Exempt[Authority]("Authority", "interface"),
		redactguard.Exempt[Transport]("Transport", "interface"),
		redactguard.Exempt[ConnInfo]("ConnInfo", "interface"),
		redactguard.Exempt[SiteEnv]("SiteEnv", "interface"),
		redactguard.Exempt[AdminStore]("AdminStore", "interface"),
		redactguard.Exempt[CageStore]("CageStore", "interface"),
		redactguard.Exempt[GuardStore]("GuardStore", "interface"),
		redactguard.Exempt[HostConns]("HostConns", "interface"),
		redactguard.Exempt[Identities]("Identities", "interface"),
		redactguard.Exempt[KeepStore]("KeepStore", "interface"),
		redactguard.Exempt[LocalShare]("LocalShare", "interface"),
		redactguard.Exempt[Models]("Models", "interface"),
		redactguard.Exempt[ShareConfig]("ShareConfig", "interface"),
		redactguard.Exempt[AdminDeps]("AdminDeps", "dependency wiring: interfaces, paths and funcs only"),
		redactguard.Exempt[PrepareDeps]("PrepareDeps", "dependency wiring: interfaces only"),
		redactguard.Exempt[KeepDeps]("KeepDeps", "dependency wiring: interfaces and funcs only"),
		redactguard.Exempt[CoreLocalShare]("CoreLocalShare", "funcs only"),
		redactguard.Exempt[Store]("Store", "database handle only"),
		redactguard.Exempt[ExecPort]("ExecPort", "interface"),
		redactguard.Exempt[StreamPort]("StreamPort", "interface"),
		redactguard.Exempt[HostFences]("HostFences", "interface"),
		redactguard.Exempt[HostLinks]("HostLinks", "interface"),
		redactguard.Exempt[IdentityLookup]("IdentityLookup", "interface"),
		redactguard.Exempt[ModelLister]("ModelLister", "interface"),
		redactguard.Exempt[HostTransport]("HostTransport", "dependency wiring: interfaces only"),
		redactguard.Exempt[Conns]("Conns", "dependency wiring: interfaces and funcs only"),
		redactguard.Exempt[LiveSiteEnv]("LiveSiteEnv", "dependency wiring: database handle, interfaces and the data dir path"),
		redactguard.Exempt[LiveIdentities]("LiveIdentities", "dependency wiring: interface only"),
		redactguard.Exempt[LiveModels]("LiveModels", "dependency wiring: interface only"),
		redactguard.Exempt[BotRef]("BotRef", "bot id, kind and owner-set persona; no credentials"),
	})
}
