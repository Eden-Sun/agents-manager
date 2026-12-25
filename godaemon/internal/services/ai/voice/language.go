package voice

import "strings"

type Language string

const (
	LanguageZhTW Language = "zh-tw"
	LanguageZhCN Language = "zh-cn"
	LanguageEN   Language = "en"
	LanguageJA   Language = "ja"
	LanguageAuto Language = "auto"
)

type languageHint struct {
	codes         []string
	prompt        string
	transcriptEnd string
	keywords      string
}

const plainTranscriptOnly = " Output only the transcript, with no commentary."

var languageHints = map[Language]languageHint{
	LanguageZhTW: {[]string{"zh-tw", "en"}, Prompt, "只輸出轉錄文字，不要加任何說明。", "\n關鍵字提示："},
	LanguageZhCN: {[]string{"zh-cn", "en"}, "软件团队的开发口述。中文以简体书写，英文名称、命令与路径保留原文。", "只输出转录文字，不要加任何说明。", "\n关键词提示："},
	LanguageEN:   {[]string{"en"}, "Dictation in English from a software team. Keep names, commands and paths exactly as spoken.", plainTranscriptOnly, "\nKeywords: "},
	LanguageJA:   {[]string{"ja", "en"}, "ソフトウェア開発チームの口述。日本語で書き起こし、英語の名称・コマンド・パスは原文のまま残す。", "書き起こした文字だけを出力し、説明は加えない。", "\nキーワード："},
	LanguageAuto: {nil, "Dictation from a software team. Transcribe in the language spoken and never translate. Write Mandarin in Traditional Chinese characters. Keep names, commands and paths exactly as spoken.", plainTranscriptOnly, "\nKeywords: "},
}

func (l Language) hint() languageHint {
	if h, ok := languageHints[l]; ok {
		return h
	}
	return languageHints[LanguageZhTW]
}

func (l Language) geminiPrompt(keywords []string) string {
	h := l.hint()
	text := h.prompt + h.transcriptEnd
	if len(keywords) > 0 {
		text += h.keywords + strings.Join(keywords, "、")
	}
	return text
}
