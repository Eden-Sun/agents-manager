//go:build !unix

package portal

func boundFileExists(string, string) bool { return false }

func writeLocalInbox(string, string, []byte) InboxResult { return InboxUnavailable }
