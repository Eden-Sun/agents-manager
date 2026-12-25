package voice

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestEveryConfigurableLanguageHasAHint(t *testing.T) {
	if len(languageHints) != len(config.VoiceInputLanguages) {
		t.Fatalf("hints %d, config %v", len(languageHints), config.VoiceInputLanguages)
	}
	want := map[Language][]string{"zh-tw": {"zh-tw", "en"}, "zh-cn": {"zh-cn", "en"}, "en": {"en"}, "ja": {"ja", "en"}, "auto": nil, "": {"zh-tw", "en"}, "bogus": {"zh-tw", "en"}}
	for _, l := range config.VoiceInputLanguages {
		if _, ok := languageHints[Language(l)]; !ok {
			t.Errorf("%s has no hint", l)
		}
	}
	for lang, codes := range want {
		req, err := NewUpstreamRequest("http://127.0.0.1:9/x", "k", []byte("a"), FormatOgg, nil, lang)
		if err != nil {
			t.Fatal(err)
		}
		_, params, err := mime.ParseMediaType(req.ContentType)
		if err != nil {
			t.Fatal(err)
		}
		fields := map[string][]string{}
		for r := multipart.NewReader(bytes.NewReader(req.Body), params["boundary"]); ; {
			p, err := r.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(p)
			fields[p.FormName()] = append(fields[p.FormName()], string(raw))
		}
		if !slices.Equal(fields["languages[]"], codes) || !slices.Equal(fields["prompt"], []string{lang.hint().prompt}) {
			t.Errorf("%q sent %q %q", lang, fields["languages[]"], fields["prompt"])
		}
	}
}

func TestTheGeminiPromptKeepsTheDefaultTextAndFollowsTheLanguage(t *testing.T) {
	const old = "台灣軟體團隊的開發口述。中文以繁體書寫，英文名稱、指令與路徑保留原文。只輸出轉錄文字，不要加任何說明。\n關鍵字提示：herdr、m4p"
	if got := Language("").geminiPrompt([]string{"herdr", "m4p"}); got != old {
		t.Fatalf("default prompt changed: %q", got)
	}
	req, err := newGeminiRequest("u", "k", []byte("a"), "audio/ogg", nil, LanguageJA)
	if err != nil || !strings.Contains(string(req.Body), LanguageJA.hint().prompt) {
		t.Fatalf("batch request ignores the language: %v %s", err, req.Body)
	}
	conn := &fakeLiveConn{}
	svc := liveService(conn, &liveSpend{})
	svc.Settings = func(context.Context) Settings { return Settings{Language: LanguageJA} }
	_, _ = svc.StreamLive(context.Background(), "audio/webm", nil, liveChunks([]byte("x")))
	if w := conn.written(); len(w) == 0 || !strings.Contains(w[0], LanguageJA.hint().prompt) {
		t.Fatalf("live setup ignores the language: %q", w)
	}
}
