package portal

import "time"

const (
	MaxTextChars         = 8000
	MessagesPerMin       = 10
	MaxAttachments       = 20
	MaxStreams           = 32
	MaxStreamsPerShare   = 4
	MaxTokenLookups      = 8
	StreamsPerMin        = 30
	SendBodyLimit        = 64 * 1024
	StoredNameMaxBytes   = 255
	StreamKeepAlive      = 20 * time.Second
	SharePrefix          = "〔分享使用者〕 "
	AttachMark           = "〔分享使用者上傳的檔案，在工作目錄的 inbox/ 底下〕"
	ShareSender          = "share"
	InlineImageCSP       = "sandbox; default-src 'none'; img-src data:; style-src 'unsafe-inline'"
	CSP                  = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data: blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'"
	cspFrameDeny         = "frame-ancestors 'none'"
	cspFrameEmbed        = "frame-ancestors *"
	placeholderPage      = "<!doctype html><html lang=\"zh-Hant\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"><title>分享</title></head><body><p>分享頁還沒打包進這個版本（web/dist/share.html）。</p></body></html>"
	defaultStreamRecheck = 30 * time.Second
)
