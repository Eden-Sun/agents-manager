package tuiprompts

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
)

type AnswerOption struct {
	Label        string
	RequiresText bool
	KeySeq       []string
}

type AnswerableMenu struct {
	Kind     string
	Question string
	Page     string
	Options  []AnswerOption
	Cursor   int
}

type AnswerRefusal struct {
	Reason  string
	Message string
}

func (m AnswerableMenu) Fingerprint() string {
	h := sha256.New()
	for _, part := range []string{m.Kind, m.Question, m.Page} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	for _, o := range m.Options {
		h.Write([]byte(o.Label))
		h.Write([]byte{0})
		h.Write([]byte(strings.Join(o.KeySeq, "\x00")))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (m AnswerableMenu) Keys(option int) []string {
	if option >= 1 && option <= len(m.Options) && len(m.Options[option-1].KeySeq) > 0 {
		return append([]string{}, m.Options[option-1].KeySeq...)
	}
	delta := option - m.Cursor
	keys := make([]string, 0, absInt(delta)+1)
	for i := 0; i < absInt(delta); i++ {
		if delta > 0 {
			keys = append(keys, "down")
		} else {
			keys = append(keys, "up")
		}
	}
	return append(keys, "enter")
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func optionRequiresText(label string) bool {
	low := strings.ToLower(strings.TrimSpace(label))
	low = strings.TrimSuffix(low, ".")
	switch low {
	case "chat about this", "other":
		return true
	}
	if strings.HasPrefix(low, "type something") {
		return true
	}
	if strings.HasPrefix(low, "none of the above") {
		return true
	}
	return strings.HasPrefix(low, "tell ") && strings.Contains(low, "instead")
}

func ParseAnswerableMenu(screen, kind string) (AnswerableMenu, *AnswerRefusal) {
	if refusal := refusedAnswerScreen(screen); refusal != nil {
		return AnswerableMenu{}, refusal
	}
	switch kinds.Harness(kind) {
	case "claude":
		return parseClaudeAskMenu(screen)
	case "muse":
		return parseMuseAnswerMenu(screen)
	default:
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "unsupported_kind",
			Message: "這台 CLI（" + kind + "）沒有可安全代答的既有畫面解析，拒絕代答，請使用者在終端回答",
		}
	}
}

func refusedAnswerScreen(screen string) *AnswerRefusal {
	refuse := func(reason, message string) *AnswerRefusal {
		return &AnswerRefusal{Reason: reason, Message: message}
	}
	if IsLoginMenu(screen) || LoginProblemOnScreen(screen) {
		return refuse("login", "畫面是登入相關頁面，代答不開放，請使用者在終端登入")
	}
	if dlg, ok := agyscreen.BlockingDialog(screen); ok {
		switch dlg {
		case agyscreen.Login:
			return refuse("login", "畫面是登入相關頁面，代答不開放，請使用者在終端登入")
		case agyscreen.Trust:
			return refuse("trust", "畫面是信任目錄確認，代答不開放，請使用者在終端決定")
		case agyscreen.Permission:
			return refuse("permission", "畫面是工具權限確認，代答不開放，請使用者在終端核准")
		case agyscreen.ColorScheme, agyscreen.Terms, agyscreen.SettingsError, agyscreen.Resume:
			return refuse("unsupported_dialog", "畫面是 agy 的阻擋對話頁，代答不開放，請使用者在終端處理")
		default:
			return refuse("unsupported_dialog", "畫面是 agy 的阻擋對話頁，代答不開放，請使用者在終端處理")
		}
	}
	if _, ok := PermissionPrompt(screen); ok {
		return refuse("permission", "畫面是工具權限確認，代答不開放，請使用者在終端核准")
	}
	if _, ok := DangerousRmPrompt(screen); ok {
		return refuse("dangerous", "畫面是危險指令確認，代答不開放，請使用者在終端決定")
	}
	flat := flatten(screen)
	if strings.Contains(flat, "submit answers") {
		return refuse("review", "畫面是「Submit answers」覆核頁，代答不開放，請使用者在終端覆核送出")
	}
	if IsGrokTrustDialog(screen) || strings.Contains(flat, "do you trust") || strings.Contains(flat, "trust this folder") || strings.Contains(flat, "one you trust") {
		return refuse("trust", "畫面是信任目錄確認，代答不開放，請使用者在終端決定")
	}
	for _, cue := range []string{"payment method", "billing information", "credit card", "upgrade your plan", "subscribe now"} {
		if strings.Contains(flat, cue) {
			return refuse("payment", "畫面疑似付款／升級頁，代答不開放，請使用者在終端處理")
		}
	}
	if _, ok := ColdResumeChoice(screen); ok {
		return refuse("not_a_question", "畫面是冷恢復選單，不是執行者的選項問題，拒絕代答")
	}
	switch {
	case IsSwitchModelDialog(screen), IsPlanApprovalDialog(screen), IsAutoModeOffer(screen),
		IsOnboardingTheme(screen), IsSessionPausedMenu(screen), IsFeedbackSurvey(screen),
		IsHeldMessagePrompt(screen), IsCodexModelMigrationPrompt(screen), IsClaudeStartupDialog(screen),
		codexupdate.UpdateMenuOpen(screen), live.RateLimitSwitchPromptOpen(screen):
		return refuse("not_a_question", "畫面是設定／核准／通知類選單，不是執行者的選項問題，拒絕代答")
	}
	return nil
}

func numberedLabel(body string) (int, string, bool) {
	digits := body[:len(body)-len(strings.TrimLeft(body, "0123456789"))]
	if digits == "" || len(digits) > 2 {
		return 0, "", false
	}
	rest := body[len(digits):]
	if !strings.HasPrefix(rest, ".") && !strings.HasPrefix(rest, ")") {
		return 0, "", false
	}
	label := strings.TrimSpace(rest[1:])
	if label == "" {
		return 0, "", false
	}
	n, err := strconv.Atoi(digits)
	return n, label, err == nil
}

func isMultiSelectLabel(label string) bool {
	low := strings.ToLower(strings.TrimSpace(label))
	return strings.HasPrefix(low, "[ ]") || strings.HasPrefix(low, "[✔]") || strings.HasPrefix(low, "[x]")
}

func parseGenericAnswerMenu(screen, kind string) (AnswerableMenu, *AnswerRefusal) {
	tail := tailOf(nonBlankLines(screen), dialogFrameTailLines)
	first, last, ok := openChoiceMenu(tail)
	if !ok {
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "not_a_question",
			Message: "畫面不是可代答的選項問題（沒有明確的編號選項與游標），拒絕代答",
		}
	}
	menu := AnswerableMenu{Kind: kind}
	for i := first; i <= last; i++ {
		n, cursor, isRow := menuRow(tail[i])
		if !isRow {
			continue
		}
		trimmed := strings.TrimSpace(tail[i])
		body := strings.TrimLeftFunc(trimmed, unicode.IsSpace)
		body = strings.TrimLeftFunc(body, func(c rune) bool { return c == '❯' || c == '›' || c == '>' })
		body = strings.TrimSpace(body)
		_, label, okLabel := numberedLabel(body)
		label = strings.Join(strings.Fields(label), " ")
		if !okLabel || n != len(menu.Options)+1 {
			return AnswerableMenu{}, &AnswerRefusal{
				Reason:  "not_a_question",
				Message: "畫面選項編號不連續，拒絕代答",
			}
		}
		if isMultiSelectLabel(label) {
			return AnswerableMenu{}, &AnswerRefusal{
				Reason:  "multi_select",
				Message: "這題可複選（多選），單一選項代答不支援，請使用者在終端回答",
			}
		}
		menu.Options = append(menu.Options, AnswerOption{Label: label, RequiresText: optionRequiresText(label)})
		if cursor {
			menu.Cursor = n
		}
	}
	if len(menu.Options) < 2 || menu.Cursor < 1 {
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "not_a_question",
			Message: "畫面沒有明確的目前選項，拒絕代答",
		}
	}
	var question []string
	for i := first - 1; i >= 0; i-- {
		line := strings.TrimSpace(tail[i])
		if line == "" || isSolidRule(tail[i]) || isAgentOutputLine(tail[i]) {
			break
		}
		if strings.HasPrefix(line, "←") || strings.HasPrefix(line, "☐") || strings.HasPrefix(line, "✔") {
			menu.Page = strings.Join(strings.Fields(line), " ")
			break
		}
		question = append([]string{line}, question...)
	}
	menu.Question = strings.Join(question, " ")
	if menu.Question == "" {
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "not_a_question",
			Message: "畫面讀不到問題文字，拒絕代答",
		}
	}
	return menu, nil
}

func museOptionRow(line string) (int, string, bool, bool) {
	body := strings.TrimSpace(line)
	cursor := false
	if strings.HasPrefix(body, "⟩") {
		cursor = true
		body = strings.TrimSpace(strings.TrimPrefix(body, "⟩"))
	}
	n, label, ok := numberedLabel(body)
	return n, label, cursor, ok
}

func parseMuseAnswerMenu(screen string) (AnswerableMenu, *AnswerRefusal) {
	lines := splitLines(screen)
	header := -1
	for i, l := range lines {
		if strings.Contains(l, "Request user input") && strings.Contains(l, "running") {
			header = i
		}
	}
	if header < 0 {
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "not_a_question",
			Message: "muse 畫面不是 Request user input 選項問題，拒絕代答",
		}
	}
	menu := AnswerableMenu{Kind: "muse"}
	var question []string
	footer := -1
	lastOption := -1
	for i := header + 1; i < len(lines); i++ {
		n, label, cursor, isOption := museOptionRow(lines[i])
		if isOption {
			label = strings.Join(strings.Fields(label), " ")
			if n != len(menu.Options)+1 {
				return AnswerableMenu{}, &AnswerRefusal{
					Reason:  "not_a_question",
					Message: "muse 選項編號不連續，拒絕代答",
				}
			}
			menu.Options = append(menu.Options, AnswerOption{Label: label, RequiresText: optionRequiresText(label)})
			lastOption = i
			if cursor {
				menu.Cursor = n
			}
			continue
		}
		trimmed := strings.TrimSpace(lines[i])
		if len(menu.Options) == 0 {
			if trimmed != "" {
				question = append(question, trimmed)
			}
			continue
		}
		if fields := strings.Fields(trimmed); len(fields) == 3 && fields[1] == "of" {
			if _, err1 := strconv.Atoi(fields[0]); err1 == nil {
				if _, err2 := strconv.Atoi(fields[2]); err2 == nil {
					menu.Page = trimmed
				}
			}
		}
		if strings.HasPrefix(trimmed, "Enter to select") {
			footer = i
			break
		}
		if isSolidRule(lines[i]) {
			break
		}
	}
	menu.Question = strings.Join(question, " ")
	if len(menu.Options) < 2 || menu.Cursor < 1 || menu.Question == "" {
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "not_a_question",
			Message: "muse 畫面沒有明確的選項問題與游標，拒絕代答",
		}
	}
	if footer < 0 || footer < lastOption {
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "not_a_question",
			Message: "muse 選項後沒有 Enter to select 操作列，拒絕代答",
		}
	}
	for i := footer + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || isSolidRule(lines[i]) {
			continue
		}
		if strings.HasPrefix(trimmed, "❯") {
			break
		}
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "not_a_question",
			Message: "選項畫面後還有其他內容（可能是已回答的舊畫面），拒絕代答，請重新讀目前畫面",
		}
	}
	return menu, nil
}

func isTypeSomethingLabel(label string) bool {
	low := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(label)), ".")
	return strings.HasPrefix(low, "type something")
}

func unsentDraftBelowMenu(screen string) bool {
	lines := nonBlankLines(screen)
	last := -1
	for i, l := range lines {
		if _, _, ok := menuRow(l); ok {
			last = i
		}
	}
	if last < 0 {
		return false
	}
	for _, l := range lines[last+1:] {
		if _, _, ok := menuRow(l); ok {
			continue
		}
		body := strings.TrimLeftFunc(strings.TrimSpace(l), unicode.IsSpace)
		for _, marker := range []string{"❯", "›"} {
			if rest, ok := strings.CutPrefix(body, marker); ok && strings.TrimSpace(rest) != "" {
				return true
			}
		}
	}
	return false
}

func parseClaudeAskMenu(screen string) (AnswerableMenu, *AnswerRefusal) {
	if menu, refusal := parseAutoModeBlockedAnswer(screen); refusal != nil || len(menu.Options) > 0 {
		return menu, refusal
	}
	menu, refusal := parseGenericAnswerMenu(screen, "claude")
	if refusal != nil {
		return menu, refusal
	}
	if unsentDraftBelowMenu(screen) {
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "unsent_draft",
			Message: "輸入框有未送出的文字，Claude 會先等它送出、清空或收起（Ctrl+S）才接受回答，拒絕代答，請先處理輸入框裡的文字",
		}
	}
	hasTypeSomething := false
	for _, o := range menu.Options {
		if isTypeSomethingLabel(o.Label) {
			hasTypeSomething = true
		}
	}
	footer := false
	for _, l := range nonBlankLines(screen) {
		if n := strings.ToLower(l); strings.Contains(n, "enter to select") && strings.Contains(n, "esc to cancel") {
			footer = true
		}
	}
	if menu.Page == "" || !hasTypeSomething || !footer {
		return AnswerableMenu{}, &AnswerRefusal{
			Reason:  "not_a_question",
			Message: "畫面不是 Claude 的 AskUserQuestion 提問（缺少問題頁籤列、Type something 選項或操作列），拒絕代答",
		}
	}
	return menu, nil
}
