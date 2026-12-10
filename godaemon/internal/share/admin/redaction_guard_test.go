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
	})
}
