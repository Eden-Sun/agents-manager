//go:build !unix

package core

func writeProjectAttachment(AttachmentWrite) error {
	return notWired("live_attachments_on_this_platform")
}

func writeAttachmentCopy(string, []string, AttachmentWrite, func() error) error {
	return notWired("live_attachments_on_this_platform")
}
