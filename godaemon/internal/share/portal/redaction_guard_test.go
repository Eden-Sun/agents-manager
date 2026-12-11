package portal

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Exempt[BaseURLs]("BaseURLs", "interface"),
		redactguard.Exempt[BotLinks]("BotLinks", "interface"),
		redactguard.Exempt[SharePrompts]("SharePrompts", "interface"),
		redactguard.Exempt[LiveEnv]("LiveEnv", "dependency bundle; tokens never stored"),
		redactguard.Exempt[SendOutcome]("SendOutcome", "message id, delivery mode and send-path error text; no token or message content"),
		redactguard.Exempt[SendKind]("SendKind", "enum"),
		redactguard.Exempt[AttachCheck]("AttachCheck", "enum"),
		redactguard.Exempt[InboxResult]("InboxResult", "enum"),
		redactguard.Exempt[ListResult]("ListResult", "enum"),
		redactguard.Exempt[FileResult]("FileResult", "enum"),
		redactguard.Of[ShareDownload]("ShareDownload"),
		redactguard.Exempt[ShareFile]("ShareFile", "outbox file name, size, mtime and inode version; no content or token"),
		redactguard.Exempt[Event]("Event", "public share-page event already filtered for the share viewer; holds no token"),
		redactguard.Exempt[Limits]("Limits", "bot ids and timestamps only"),
		redactguard.Exempt[PerShareSlots]("PerShareSlots", "bot ids and counters only"),
		redactguard.Exempt[PerSharePermit]("PerSharePermit", "semaphore handle with a bot id"),
		redactguard.Exempt[Semaphore]("Semaphore", "semaphore handle only"),
		redactguard.Exempt[Permit]("Permit", "semaphore handle only"),
		redactguard.Exempt[Portal]("Portal", "dependency bundle and limiters; tokens never stored"),
		redactguard.Exempt[Deps]("Deps", "dependency bundle; tokens never stored"),
		redactguard.Exempt[SiteAttachments]("SiteAttachments", "dependency bundle"),
		redactguard.Exempt[Env]("Env", "interface"),
		redactguard.Exempt[Locks]("Locks", "interface"),
		redactguard.Exempt[Bus]("Bus", "interface"),
	})
}
