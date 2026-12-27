package meetingguest

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	WhoUser   = "user"
	WhoClaude = "claude"
)

type Caption struct {
	Seq  int64  `json:"seq"`
	Who  string `json:"who"`
	Text string `json:"text"`
	At   string `json:"at"`
}

const repeatWindow = 8

type spoken struct {
	Caption
	passedOn bool
}

type hearing struct{ open []spoken }

func (h *hearing) add(c spoken) bool {
	if c.Who != WhoUser {
		return true
	}
	for i, o := range h.open {
		if o.passedOn != c.passedOn && squeeze(o.Text) == squeeze(c.Text) {
			h.open = append(h.open[:i:i], h.open[i+1:]...)
			return false
		}
	}
	h.open = append(h.open, c)
	h.open = h.open[max(0, len(h.open)-repeatWindow):]
	return true
}

type block struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type entry struct {
	Type      string          `json:"type"`
	Operation string          `json:"operation"`
	Timestamp string          `json:"timestamp"`
	Content   json.RawMessage `json:"content"`
	Message   struct {
		Content json.RawMessage `json:"content"`
		Stop    string          `json:"stop_reason"`
	} `json:"message"`
	Attachment struct {
		Prompt json.RawMessage `json:"prompt"`
	} `json:"attachment"`
}

func plain(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func readCaptions(row string) []spoken {
	var e entry
	if json.Unmarshal([]byte(row), &e) != nil || e.Type != "queue-operation" || e.Operation != "enqueue" {
		return nil
	}
	text := plain(e.Content)
	if text == "" || strings.HasPrefix(text, "<") || squeeze(text) == squeeze(wishesPrompt) {
		return nil
	}
	at := e.Timestamp
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		at = time.Now().UTC().Format(time.RFC3339Nano)
	}
	var out []spoken
	for _, line := range strings.Split(text, "\n") {
		who, said, passedOn := "", "", false
		if rest, ok := strings.CutPrefix(line, "User (voice):"); ok {
			who, said = WhoUser, rest
		} else if rest, ok := strings.CutPrefix(line, "Claude (voice):"); ok {
			who, said = WhoClaude, rest
		} else if len(out) > 0 {
			out[len(out)-1].Text += "\n" + line
			continue
		} else {
			who, said, passedOn = WhoUser, line, true
		}
		out = append(out, spoken{Caption{Who: who, Text: said, At: at}, passedOn})
	}
	kept := out[:0]
	for _, c := range out {
		if c.Text = strings.TrimSpace(c.Text); c.Text != "" {
			kept = append(kept, c)
		}
	}
	return kept
}

func answerTo(rows, prompt string) (text string, done bool) {
	want, seen := squeeze(prompt), false
	var parts []string
	for _, row := range strings.Split(rows, "\n") {
		var e entry
		if json.Unmarshal([]byte(row), &e) != nil {
			continue
		}
		switch e.Type {
		case "user", "attachment":
			asked := plain(e.Message.Content) + plain(e.Attachment.Prompt)
			if strings.Contains(squeeze(asked), want) {
				seen, done, parts = true, false, nil
			}
		case "assistant":
			if !seen {
				continue
			}
			if t := plain(e.Message.Content); t != "" {
				parts = append(parts, t)
				done = done || e.Message.Stop == "end_turn"
			}
		}
	}
	return strings.Join(parts, "\n"), done
}
