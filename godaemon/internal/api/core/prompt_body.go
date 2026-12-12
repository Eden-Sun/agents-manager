package core

import "net/http"

type replyQuoteIn struct {
	_         struct{} `serde:"ReplyQuoteIn"`
	MessageID string   `json:"message_id"`
	Quote     string   `json:"quote"`
}

type promptBody struct {
	_                 struct{}      `serde:"PromptIn"`
	Text              string        `json:"text" serde:"default"`
	ClientRequestID   *string       `json:"client_request_id"`
	ExpectResult      bool          `json:"expect_result" serde:"default"`
	Attachments       []string      `json:"attachments" serde:"default"`
	RelayFrom         *string       `json:"relay_from" serde:"default"`
	Ack               bool          `json:"ack" serde:"default"`
	ReplyTo           *string       `json:"reply_to" serde:"default"`
	ReplyQuote        *replyQuoteIn `json:"reply_quote" serde:"default"`
	SendNow           bool          `json:"send_now" serde:"default"`
	StartIfStopped    bool          `json:"start_if_stopped" serde:"default"`
	QueueIfBusy       bool          `json:"queue_if_busy" serde:"default"`
	ClearDraft        bool          `json:"clear_draft" serde:"default"`
	SubmitDraft       bool          `json:"submit_draft" serde:"default"`
	ExpectDraftToken  *string       `json:"expect_draft_token" serde:"default"`
	ShareReplyVisible bool          `json:"share_reply_visible" serde:"default"`
	Track             *string       `json:"track" serde:"default"`
	Cluster           *string       `json:"cluster" serde:"default"`
	CacheTTL          *string       `json:"cache_ttl" serde:"default"`
}

func decodePrompt(w http.ResponseWriter, r *http.Request) (promptIn, []string, *[2]string, bool) {
	var b promptBody
	if !decodeJSON(w, r, &b) {
		return promptIn{}, nil, nil, false
	}
	var quote *[2]string
	if b.ReplyQuote != nil {
		quote = &[2]string{b.ReplyQuote.MessageID, b.ReplyQuote.Quote}
	}
	attachments := b.Attachments
	if attachments == nil {
		attachments = []string{}
	}
	return promptIn{
		text: &b.Text, crid: b.ClientRequestID, replyTo: b.ReplyTo, draftToken: b.ExpectDraftToken, track: b.Track,
		cluster: b.Cluster, cacheTTL: b.CacheTTL, relayFrom: b.RelayFrom, expectResult: b.ExpectResult, ack: b.Ack,
		sendNow: b.SendNow, startIfStopped: b.StartIfStopped, queueIfBusy: b.QueueIfBusy, clearDraft: b.ClearDraft,
		submitDraft: b.SubmitDraft, shareReplyVisible: b.ShareReplyVisible,
	}, attachments, quote, true
}
