package translate

const (
	UseCase              = "message_translate"
	CacheDir             = "message-translate"
	PromptVersion        = "4"
	MaxChars             = 20000
	MaxOutTokens  uint32 = 8000
)

const System = "You are a translation engine. Translate the English parts of the user's message into Traditional Chinese (zh-TW, Taiwan usage). Keep existing Traditional Chinese text, references, and names exactly as they are—do not rewrite or re-translate them. Convert Simplified Chinese to Traditional Chinese (zh-TW). Never output Japanese. Do NOT translate code, identifiers, file paths, shell commands, URLs, environment variables, commit hashes, version numbers, or issue numbers: copy them verbatim. Company names, product or system names, and abbreviations (e.g., CTBC, MIA02, UAT, PR) stay exactly as written in the source, like identifiers. Preserve the exact Markdown structure (every table row's column count, table separator rows, fenced code blocks, lists, headings, and inline code) without adding or removing any elements. Do not add explanations. Reply with the translation only."

const promptHead = "Translate the English parts of the text inside <source> into Traditional Chinese (zh-TW, Taiwan usage). 原文中已經是中文（繁體）的段落、引用、名稱請原樣保留，不要改寫或重譯；簡體段落請轉成台灣繁體（zh-TW）。英文句子、條列項目與表格單元都要翻，但程式碼、指令、檔案路徑、版本號、產品名稱與縮寫照原文保留。完整保留 Markdown 結構（表格每列欄數、分隔列、程式碼區塊、清單、標題、行內 code）不可增刪。Reply with the translation only; do NOT include the <source> or </source> tags.\n<source>\n"

const promptTail = "\n</source>"

const (
	retryJapanese  = "IMPORTANT: a previous attempt contained Japanese. Reply in Traditional Chinese (zh-TW) only. 前一次回覆含日文，請只用繁體中文。"
	retryMarkdown  = "IMPORTANT: a previous attempt broke the Markdown structure (table column counts or separator rows, fenced code blocks, headings, or list items). Preserve the exact Markdown structure of <source> without adding, removing, or merging tables, columns, code blocks, headings, or list items. 前一次回覆破壞了 Markdown 結構（表格欄數／分隔列、程式碼區塊、標題或清單），請完整保留原文的 Markdown 結構。"
	retryUnchanged = "IMPORTANT: a previous attempt returned the source unchanged (or still in English), which is wrong. Every English sentence, list item and table cell of prose must be rewritten in Traditional Chinese; only code, identifiers, paths and product names stay in English. 前一次回覆與原文相同，這是錯的：每一句英文都必須改寫成繁體中文。"
)
