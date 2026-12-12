package msgtranslate

import (
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

const (
	UseCase      = "message_translate"
	MaxChars     = 20000
	maxOutTokens = 8000
	system       = "You are a translation engine. Translate the English parts of the user's message into Traditional Chinese (zh-TW, Taiwan usage). " +
		"Keep existing Traditional Chinese text, references, and names exactly as they are—do not rewrite or re-translate them. " +
		"Convert Simplified Chinese to Traditional Chinese (zh-TW). Never output Japanese. " +
		"Do NOT translate code, identifiers, file paths, shell commands, URLs, environment variables, commit hashes, version numbers, or issue numbers: copy them verbatim. " +
		"Company names, product or system names, and abbreviations (e.g., CTBC, MIA02, UAT, PR) stay exactly as written in the source, like identifiers. " +
		"Preserve the exact Markdown structure (every table row's column count, table separator rows, fenced code blocks, lists, headings, and inline code) without adding or removing any elements. " +
		"Do not add explanations. Reply with the translation only."
	promptHead = "Translate the English parts of the text inside <source> into Traditional Chinese (zh-TW, Taiwan usage). " +
		"原文中已經是中文（繁體）的段落、引用、名稱請原樣保留，不要改寫或重譯；簡體段落請轉成台灣繁體（zh-TW）。英文句子、條列項目與表格單元都要翻，但程式碼、指令、檔案路徑、版本號、產品名稱與縮寫照原文保留。完整保留 Markdown 結構（表格每列欄數、分隔列、程式碼區塊、清單、標題、行內 code）不可增刪。" +
		"Reply with the translation only; do NOT include the <source> or </source> tags.\n<source>\n"
	retryJapanese  = "IMPORTANT: a previous attempt contained Japanese. Reply in Traditional Chinese (zh-TW) only. 前一次回覆含日文，請只用繁體中文。"
	retryStructure = "IMPORTANT: a previous attempt broke the Markdown structure (table column counts or separator rows, fenced code blocks, headings, or list items). Preserve the exact Markdown structure of <source> without adding, removing, or merging tables, columns, code blocks, headings, or list items. 前一次回覆破壞了 Markdown 結構（表格欄數／分隔列、程式碼區塊、標題或清單），請完整保留原文的 Markdown 結構。"
	retryEcho      = "IMPORTANT: a previous attempt returned the source unchanged (or still in English), which is wrong. Every English sentence, list item and table cell of prose must be rewritten in Traditional Chinese; only code, identifiers, paths and product names stay in English. 前一次回覆與原文相同，這是錯的：每一句英文都必須改寫成繁體中文。"
)

var openAIUseEfforts = []string{"none", "low", "medium", "high", "xhigh", "max"}

func BuildRequest(content string) claudeapi.UseRequest {
	sys := system
	return claudeapi.UseRequest{UseCase: UseCase, System: &sys, Prompt: promptHead + content + "\n</source>", MaxTokens: maxOutTokens}
}

func BuildRetryRequest(content, prevReason string) claudeapi.UseRequest {
	req := BuildRequest(content)
	note := retryEcho
	switch prevReason {
	case "japanese_output":
		note = retryJapanese
	case "markdown_structure":
		note = retryStructure
	}
	req.Prompt = note + "\n" + req.Prompt
	return req
}

func CleanReply(text string) string {
	trimmed := strings.TrimSpace(text)
	if inner, ok := strings.CutPrefix(trimmed, "<source>"); ok {
		if inner, ok := strings.CutSuffix(inner, "</source>"); ok {
			return strings.TrimSpace(inner)
		}
	}
	start, end := strings.Index(trimmed, "<source>"), strings.LastIndex(trimmed, "</source>")
	if start >= 0 && end >= 0 && start < end {
		return strings.TrimSpace(trimmed[start+len("<source>") : end])
	}
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(trimmed, "<source>", ""), "</source>", ""))
}

func ProseStats(text string) (latin, cjk int) {
	var prose strings.Builder
	rest := text
	for {
		i := strings.Index(rest, "```")
		if i < 0 {
			break
		}
		prose.WriteString(rest[:i])
		prose.WriteByte(' ')
		after := rest[i+3:]
		if j := strings.Index(after, "```"); j >= 0 {
			rest = after[j+3:]
		} else {
			rest = ""
		}
	}
	prose.WriteString(rest)
	for _, line := range strings.Split(prose.String(), "\n") {
		for n, tok := range strings.Split(line, "`") {
			if n%2 == 1 {
				continue
			}
			for _, w := range strings.Fields(tok) {
				if strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://") {
					continue
				}
				for _, c := range w {
					if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
						latin++
					} else if (c >= 0x3040 && c <= 0x30FF) || (c >= 0x3400 && c <= 0x9FFF) || (c >= 0xAC00 && c <= 0xD7AF) {
						cjk++
					}
				}
			}
		}
	}
	return latin, cjk
}

func LocalReason(source, reply string) string {
	switch {
	case !hasJapaneseKana(source) && hasJapaneseKana(reply):
		return "japanese_output"
	case isMostlyEnglish(source) && isMostlyEnglishReply(reply):
		return "untranslated"
	case partiallyUntranslated(source, reply):
		return "partially_untranslated"
	case !markdownStructureMatches(source, reply):
		return "markdown_structure"
	}
	return ""
}

func RepairMarkdownTables(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	var open *fence
	headerCols, hasHeader, changed := 0, false, false
	for _, line := range lines {
		if open != nil {
			out = append(out, line)
			if fenceClose(line, *open) {
				open = nil
			}
			hasHeader = false
			continue
		}
		if f, ok := fenceOpen(line); ok {
			open = &f
			out = append(out, line)
			hasHeader = false
			continue
		}
		if delim, ok := parseDelimiterRow(line); ok && hasHeader {
			if len(delim.cells) != headerCols {
				cells := slices.Clone(delim.cells[:min(len(delim.cells), headerCols)])
				for len(cells) < headerCols {
					cells = append(cells, "---")
				}
				var b strings.Builder
				b.WriteString(delim.indent)
				if delim.leadingPipe {
					b.WriteByte('|')
				}
				b.WriteString(strings.Join(cells, "|"))
				if delim.trailingPipe {
					b.WriteByte('|')
				}
				if delim.hasCR {
					b.WriteByte('\r')
				}
				out = append(out, b.String())
				changed = true
			} else {
				out = append(out, line)
			}
			hasHeader = false
			continue
		}
		out = append(out, line)
		headerCols, hasHeader = tableHeaderCols(line)
	}
	if !changed {
		return text
	}
	return strings.Join(out, "\n")
}

func nextOn(ladder []string, current, fallback string) string {
	idx := slices.Index(ladder, strings.TrimSpace(current))
	if idx < 0 {
		idx = max(slices.Index(ladder, fallback), 0)
	}
	return ladder[min(idx+1, len(ladder)-1)]
}

func NextEffort(current string) string { return nextOn(claudeapi.Efforts, current, "high") }

func NextEffortFor(provider, current string) string {
	if provider != claudeapi.ProviderOpenAI {
		return NextEffort(current)
	}
	return nextOn(openAIUseEfforts, current, "medium")
}
