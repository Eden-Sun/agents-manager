package tuiprompts

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
)

const (
	menuTailLines         = 40
	answerableTailLines   = 30
	choiceMenuTailLines   = 18
	menuBelowLines        = 6
	dialogFrameTailLines  = 80
	dialogTailLines       = 12
	latestReplyTailLines  = 20
	updateNoticeTailLines = 6
	UpdateNoticeText      = "Update installed · Restart to update"
)

func normAll(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = normLine(l)
	}
	return out
}

func menuIsBottomMost(tail []string) bool {
	last := -1
	for i, l := range tail {
		if isMenuOption(l) {
			last = i
		}
	}
	if last < 0 {
		return false
	}
	for _, l := range tail[last+1:] {
		if isAgentOutputLine(l) {
			return false
		}
	}
	return true
}

func isMenuOption(line string) bool {
	n := normLine(line)
	return len(n) >= 2 && isASCIIDigit(rune(n[0])) && n[1] == '.'
}

func menuTail(screen string) ([]string, bool) {
	tail := tailOf(nonBlankLines(screen), menuTailLines)
	if ComposerIsIdle(tail) || !menuIsBottomMost(tail) {
		return nil, false
	}
	return tail, true
}

func IsLoginMenu(screen string) bool {
	tail, ok := menuTail(screen)
	if !ok {
		return false
	}
	lines := normAll(tail)
	return strings.Contains(flatten(strings.Join(tail, "\n")), "select login method") &&
		(lineStartsWith(lines, "1. claude account with subscription") || lineStartsWith(lines, "2. anthropic console account"))
}

var promptCues = []string{
	"(y/n", "[y/n", "(yes/no", "[yes/no", "y/n)", "y/n]",
	"do you want to", "would you like to", "do you trust", "trust this folder", "trust the contents",
	"enter to select", "enter to confirm", "enter/esc", "press enter to", "enter to continue",
	"esc to cancel", "esc to go back", "to navigate", "use arrow keys",
}

func hasPromptCue(norm string) bool {
	for _, c := range promptCues {
		if strings.Contains(norm, c) {
			return true
		}
	}
	return (strings.Contains(norm, "pageup") || strings.Contains(norm, "pgup")) &&
		(strings.Contains(norm, "pagedown") || strings.Contains(norm, "pgdn"))
}

func ScreenHasAnswerablePrompt(screen string) bool {
	return screenHasAnswerablePromptInner(DialogView(withoutAgyProgress(screen)))
}

func screenHasAnswerablePromptInner(screen string) bool {
	if strings.TrimSpace(screen) == "" {
		return true
	}
	_, permission := PermissionPrompt(screen)
	_, dangerous := DangerousRmPrompt(screen)
	_, cold := ColdResumeChoice(screen)
	if AwaitsMenuChoice(screen) || permission || dangerous || IsLoginMenu(screen) ||
		IsSwitchModelDialog(screen) || IsPlanApprovalDialog(screen) || IsAutoModeOffer(screen) ||
		IsAutoModeBlockedPrompt(screen) ||
		IsOnboardingTheme(screen) || cold || IsSessionPausedMenu(screen) || IsFeedbackSurvey(screen) ||
		IsHeldMessagePrompt(screen) || IsCodexModelMigrationPrompt(screen) || IsClaudeStartupDialog(screen) ||
		live.RateLimitSwitchPromptOpen(screen) || codexupdate.UpdateMenuOpen(screen) {
		return true
	}
	tail := tailOf(nonBlankLines(screen), answerableTailLines)
	for _, l := range tail {
		if _, cursor, ok := menuRow(l); ok && cursor {
			return true
		}
	}
	if ComposerIsIdle(tail) {
		return false
	}
	for _, l := range tail {
		if _, _, ok := menuRow(l); ok || hasPromptCue(normLine(l)) {
			return true
		}
	}
	for _, l := range tail {
		n := normLine(l)
		if strings.Contains(n, "to answer") && strings.Contains(n, "shift+") {
			return true
		}
	}
	return false
}

func UpdateNotice(screen string) (string, bool) {
	t := flatten(strings.Join(tailOf(nonBlankLines(screen), updateNoticeTailLines), "\n"))
	if strings.Contains(t, "update installed") && strings.Contains(t, "restart to update") {
		return UpdateNoticeText, true
	}
	return "", false
}

func IsSwitchModelDialog(screen string) bool {
	return isSwitchModelDialogInner(DialogView(screen))
}

func isSwitchModelDialogInner(screen string) bool {
	tailRaw := tailOf(nonBlankLines(screen), dialogTailLines)
	if ComposerIsIdle(tailRaw) {
		return false
	}
	tail := normAll(tailRaw)
	titled := false
	for _, l := range tail {
		if strings.HasPrefix(l, "switch model?") || strings.HasPrefix(l, "change effort level?") {
			titled = true
		}
	}
	return titled && lineStartsWith(tail, "1. yes, switch to") && lineStartsWith(tail, "2. no, go back")
}

func IsPlanApprovalDialog(screen string) bool {
	return isPlanApprovalDialogInner(DialogView(screen))
}

func isPlanApprovalDialogInner(screen string) bool {
	tailRaw := tailOf(nonBlankLines(screen), dialogTailLines)
	if ComposerIsIdle(tailRaw) {
		return false
	}
	tail := normAll(tailRaw)
	hasPlanChoice := lineStartsWith(tail, "yes, and switch to default (ask each time) for this session")
	hasNo := false
	for _, l := range tail {
		if l == "no" || strings.HasPrefix(l, "no, ") || strings.HasPrefix(l, "no ") {
			hasNo = true
		}
	}
	return (hasPlanChoice && hasNo) || exitPlanModeDialog(screen, tail)
}

func exitPlanModeDialog(screen string, tail []string) bool {
	header, choice, no := false, false, false
	for _, l := range tail {
		if strings.HasPrefix(l, "exit plan mode?") {
			header = true
		}
		s := stripOptionNumber(l)
		if s == "yes, and switch to default (ask each time) for this session" {
			choice = true
		}
		if s == "no" {
			no = true
		}
	}
	return header && choice && no && AwaitsMenuChoice(screen)
}

func stripOptionNumber(norm string) string {
	digits := strings.TrimLeft(norm, "0123456789")
	if len(digits) == len(norm) {
		return norm
	}
	if rest, ok := strings.CutPrefix(digits, ". "); ok {
		return rest
	}
	return norm
}

func IsCodexModelMigrationPrompt(screen string) bool {
	const tailLines = 20
	tailRaw := tailOf(nonBlankLines(screen), tailLines)
	if len(tailRaw) == 0 || ComposerIsIdle(tailRaw) {
		return false
	}
	tail := normAll(tailRaw)
	copyOK := false
	for _, l := range tail {
		if strings.HasPrefix(l, "meet gpt-6 sol") || strings.HasPrefix(l, "meet gpt-6 luna") ||
			strings.HasPrefix(l, "codex just got an upgrade. introducing") || strings.HasPrefix(l, "gpt-5.4 is no longer available") {
			copyOK = true
		}
	}
	footer := migrationFooter(tail)
	hasChoices := lineStartsWith(tail, "1. try new model") && lineStartsWith(tail, "2. use existing model")
	return copyOK && footer != "" && (hasChoices || footer == "continue")
}

func migrationFooterKind(line string) string {
	switch {
	case strings.HasPrefix(line, "enter/esc confirm"):
		return "confirm"
	case strings.HasPrefix(line, "enter/esc continue"):
		return "continue"
	}
	return ""
}

func migrationFooter(tail []string) string {
	if len(tail) == 0 {
		return ""
	}
	if k := migrationFooterKind(tail[len(tail)-1]); k != "" {
		return k
	}
	if len(tail) >= 2 {
		if k := migrationFooterKind(tail[len(tail)-2]); k != "" && strings.HasPrefix(tail[len(tail)-1], "ctrl+c") {
			return k
		}
	}
	return ""
}

func IsAutoModeOffer(screen string) bool {
	return isAutoModeOfferInner(DialogView(screen))
}

func isAutoModeOfferInner(screen string) bool {
	tailRaw := tailOf(nonBlankLines(screen), dialogTailLines)
	if ComposerIsIdle(tailRaw) {
		return false
	}
	tail := normAll(tailRaw)
	return lineStartsWith(tail, "yes, set auto mode as my default permission mode") && lineStartsWith(tail, "no, keep bypass permissions")
}

func AutoModeOfferKeys(screen string) []string {
	onKeep := false
	for _, l := range splitLines(DialogView(screen)) {
		if t, ok := cursorText(l); ok && strings.HasPrefix(normLine(t), "no, keep bypass permissions") {
			onKeep = true
		}
	}
	if onKeep {
		return []string{"Enter"}
	}
	return []string{"Down", "Enter"}
}

func openChoiceMenu(tail []string) (first, last int, ok bool) {
	if len(tail) == 0 || ComposerIsIdle(tail) {
		return 0, 0, false
	}
	last = -1
	for i, l := range tail {
		if _, _, isRow := menuRow(l); isRow {
			last = i
		}
	}
	if last < 0 {
		return 0, 0, false
	}
	var below []string
	for _, l := range tail[last+1:] {
		if !claudemode.IsModeRow(l) {
			below = append(below, l)
		}
	}
	if len(below) > menuBelowLines {
		return 0, 0, false
	}
	for _, l := range below {
		if isAgentOutputLine(l) && !strings.HasPrefix(strings.TrimLeftFunc(l, unicode.IsSpace), "✻") {
			return 0, 0, false
		}
	}
	want, _, _ := menuRow(tail[last])
	cursors, first, gap := 0, last, 0
	for i := last; i >= 0; i-- {
		n, cursor, isRow := menuRow(tail[i])
		if !isRow {
			gap++
			if isAgentOutputLine(tail[i]) || gap > menuBelowLines {
				break
			}
			continue
		}
		if n != want {
			break
		}
		if cursor {
			cursors++
		}
		first, gap = i, 0
		if n == 1 {
			break
		}
		want--
	}
	count, _, _ := menuRow(tail[last])
	firstN, _, _ := menuRow(tail[first])
	if firstN == 1 && count >= 2 && cursors == 1 {
		return first, last, true
	}
	return 0, 0, false
}

func AwaitsMenuChoice(screen string) bool {
	return awaitsMenuChoiceInner(DialogView(withoutAgyProgress(screen)))
}

func awaitsMenuChoiceInner(screen string) bool {
	if _, ok := ColdResumeChoice(screen); ok {
		return false
	}
	_, _, menu := openChoiceMenu(tailOf(nonBlankLines(screen), choiceMenuTailLines))
	return menu || IsHeldMessagePrompt(screen) || IsAutoModeBlockedPrompt(screen)
}

func withoutAgyProgress(screen string) string {
	lo, hi, ok := agyscreen.StatusBlockRange(screen)
	if !ok {
		return screen
	}
	var b strings.Builder
	for i, l := range splitLines(screen) {
		if i < lo || i >= hi {
			b.WriteString(l)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

type ResumeChoice int

const (
	ResumeResume ResumeChoice = iota
	ResumeNewConversation
	ResumeUnfocused
	ResumeSummary
	ResumeFullSession
	ResumeDontAskAgain
)

func ColdResumeChoice(screen string) (ResumeChoice, bool) {
	plain := composer.StripANSI(screen)
	lines := nonBlankLines(plain)
	tail := tailOf(lines, 24)
	if summaryInInput(lines) {
		return 0, false
	}
	if choice, ok := summaryResumeChoice(lines); ok {
		return choice, true
	}
	title := -1
	for i, l := range tail {
		if normLine(l) == "resume this conversation?" {
			title = i
		}
	}
	if title <= 0 || !isSolidRule(tail[title-1]) {
		return 0, false
	}
	body := tail[title+1:]
	if ComposerIsIdle(body) || anyAgentOutput(body) {
		return 0, false
	}
	normalized := normAll(body)
	resume := -1
	for i, l := range normalized {
		if l == "resume" || l == "1. resume" {
			resume = i
			break
		}
	}
	if resume < 0 {
		return 0, false
	}
	newIdx := -1
	for i, l := range normalized {
		l = strings.TrimPrefix(l, "2. ")
		if l == "start a new conversation" || strings.HasPrefix(l, "start a new conversation claude can look this one up") {
			newIdx = i
			break
		}
	}
	if newIdx < 0 {
		return 0, false
	}
	explanation := flatten(strings.Join(body[:resume], " "))
	if resume >= newIdx || !strings.Contains(explanation, "this conversation has been inactive for") ||
		!strings.Contains(explanation, "resuming it will use") || !strings.Contains(explanation, "of your 5-hour usage limit") ||
		!strings.HasPrefix(normalized[len(normalized)-1], "enter to confirm") {
		return 0, false
	}
	for _, l := range body {
		if isSolidRule(l) {
			return 0, false
		}
	}
	cursor := func(i int) bool { return strings.HasPrefix(strings.TrimLeftFunc(body[i], unicode.IsSpace), "❯") }
	switch r, n := cursor(resume), cursor(newIdx); {
	case r && !n:
		return ResumeResume, true
	case !r && n:
		return ResumeNewConversation, true
	case !r && !n:
		return ResumeUnfocused, true
	}
	return 0, false
}

func summaryInInput(lines []string) bool {
	title := -1
	for i, line := range lines {
		if strings.HasPrefix(normLine(line), "this session is ") {
			title = i
		}
	}
	if title < 0 {
		return false
	}
	inputPrefix := func(line string) bool {
		line = strings.TrimLeftFunc(line, func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune("│┃▎", r)
		})
		return strings.HasPrefix(line, "❯") || strings.HasPrefix(line, "›") || strings.HasPrefix(line, ">")
	}
	for _, line := range lines[:title+1] {
		if inputPrefix(line) {
			return true
		}
	}
	return false
}

func summaryResumeChoice(tail []string) (ResumeChoice, bool) {
	title := -1
	for i, line := range tail {
		if strings.HasPrefix(normLine(line), "this session is ") {
			title = i
		}
	}
	if title < 0 {
		return 0, false
	}
	body := tail[title:]
	if ComposerIsIdle(body) || anyAgentOutput(body) {
		return 0, false
	}
	for _, line := range body {
		if isSolidRule(line) {
			return 0, false
		}
	}
	normalized := normAll(body)
	for i := range normalized {
		normalized[i] = strings.ReplaceAll(normalized[i], "’", "'")
	}
	summary, full, dismiss := -1, -1, -1
	for i, line := range normalized {
		switch {
		case summary < 0 && strings.HasPrefix(line, "1. resume from summary"):
			summary = i
		case full < 0 && line == "2. resume full session as-is":
			full = i
		case dismiss < 0 && line == "3. don't ask again":
			dismiss = i
		}
	}
	if summary < 0 || full != summary+1 || dismiss != full+1 ||
		dismiss+2 != len(normalized) || !strings.HasPrefix(normalized[len(normalized)-1], "enter to confirm") {
		return 0, false
	}
	explanation := flatten(strings.Join(body[:summary], " "))
	if !strings.Contains(explanation, " old and ") || !strings.Contains(explanation, "tokens") ||
		!strings.Contains(explanation, "resuming the full session uses a lot of your usage limits") ||
		!strings.Contains(explanation, "resuming from a summary uses less") {
		return 0, false
	}
	cursor := func(i int) bool { return strings.HasPrefix(strings.TrimLeftFunc(body[i], unicode.IsSpace), "❯") }
	switch a, b, c := cursor(summary), cursor(full), cursor(dismiss); {
	case a && !b && !c:
		return ResumeSummary, true
	case !a && b && !c:
		return ResumeFullSession, true
	case !a && !b && c:
		return ResumeDontAskAgain, true
	case !a && !b && !c:
		return ResumeUnfocused, true
	}
	return 0, false
}

func anyAgentOutput(lines []string) bool {
	for _, l := range lines {
		if isAgentOutputLine(l) {
			return true
		}
	}
	return false
}

func HeldMessagePromptStart(screen string) (int, bool) {
	return heldMessagePromptStartInner(DialogView(screen))
}

type numberedLine struct {
	idx  int
	text string
}

func heldMessagePromptStartInner(screen string) (int, bool) {
	var raw []numberedLine
	for i, l := range splitLines(screen) {
		if strings.TrimSpace(l) != "" {
			raw = append(raw, numberedLine{i, l})
		}
	}
	tail := tailOf(raw, dialogFrameTailLines)
	lines := make([]string, len(tail))
	for i, t := range tail {
		lines[i] = t.text
	}
	if ComposerIsIdle(lines) {
		return 0, false
	}
	afterOutput := 0
	for i := len(tail) - 1; i >= 0; i-- {
		if isAgentOutputLine(tail[i].text) {
			afterOutput = i + 1
			break
		}
	}
	title := -1
	for i := afterOutput; i < len(tail); i++ {
		if i > 0 && normLine(tail[i].text) == "held message from another session" && isSolidRule(tail[i-1].text) {
			title = i
			break
		}
	}
	if title < 0 {
		return 0, false
	}
	after := lines[title+1:]
	deny, deliver := -1, -1
	for i, l := range after {
		if _, ok := heldOption(l, "deny"); ok {
			deny = i
		}
	}
	for i, l := range after {
		if _, ok := heldOption(l, "deliver this message"); ok {
			deliver = i
		}
	}
	if deny < 0 || deliver < 0 {
		return 0, false
	}
	last := max(deny, deliver)
	denyCursor, _ := heldOption(after[deny], "deny")
	deliverCursor, _ := heldOption(after[deliver], "deliver this message")
	cursors := 0
	if denyCursor {
		cursors++
	}
	if deliverCursor {
		cursors++
	}
	if cursors != 1 || len(after)-1-last > menuBelowLines || anyAgentOutput(after[last+1:]) {
		return 0, false
	}
	return tail[title].idx, true
}

func heldOption(line, label string) (cursor, ok bool) {
	body := strings.TrimSpace(line)
	if r, size := utf8.DecodeRuneInString(body); body != "" && (r == '❯' || r == '›' || r == '>') {
		cursor = true
		body = strings.TrimLeftFunc(body[size:], unicode.IsSpace)
	}
	return cursor, strings.HasPrefix(strings.ToLower(body), label)
}

func IsHeldMessagePrompt(screen string) bool {
	_, ok := HeldMessagePromptStart(screen)
	return ok
}

func IsSessionPausedMenu(screen string) bool {
	return isSessionPausedMenuInner(DialogView(screen))
}

func isSessionPausedMenuInner(screen string) bool {
	tail := tailOf(nonBlankLines(screen), choiceMenuTailLines)
	first, _, ok := openChoiceMenu(tail)
	if !ok {
		return false
	}
	for i := first - 1; i >= 0; i-- {
		if isAgentOutputLine(tail[i]) {
			break
		}
		if normLine(tail[i]) == "session paused" {
			return true
		}
	}
	return false
}

func PermissionPrompt(screen string) (string, bool) {
	return permissionPromptInner(DialogView(screen))
}

func autoModeApprovalLead(norm string) bool {
	return strings.HasPrefix(norm, "auto mode") && strings.Contains(norm, "needs your approval")
}

func permissionPromptInner(screen string) (string, bool) {
	if IsHeldMessagePrompt(screen) {
		return "Held message", true
	}
	if IsPlanApprovalDialog(screen) {
		return "Plan", true
	}
	if IsAutoModeBlockedPrompt(screen) {
		return "", false
	}
	_, dangerous := DangerousRmPrompt(screen)
	_, cold := ColdResumeChoice(screen)
	if !AwaitsMenuChoice(screen) || dangerous || IsSessionPausedMenu(screen) || IsAutoModeOffer(screen) ||
		IsSwitchModelDialog(screen) || cold || IsFeedbackSurvey(screen) {
		return "", false
	}
	frame := tailOf(nonBlankLines(screen), dialogFrameTailLines)
	menuFrom := max(len(frame)-choiceMenuTailLines, 0)
	menuFirst, _, ok := openChoiceMenu(frame[menuFrom:])
	if !ok {
		return "", false
	}
	menuStart := menuFrom + menuFirst
	afterOutput := 0
	for i := menuStart - 1; i >= 0; i-- {
		if isAgentOutputLine(frame[i]) {
			afterOutput = i + 1
			break
		}
	}
	rule := -1
	for i := afterOutput; i < menuStart && rule < 0; i++ {
		if !isSolidRule(frame[i]) || i+1 >= menuStart {
			continue
		}
		hasDo := false
		for _, l := range frame[i+1 : menuStart] {
			n := normLine(l)
			if strings.HasPrefix(n, "do you want to") || autoModeApprovalLead(n) {
				hasDo = true
			}
		}
		if !hasDo {
			continue
		}
		if !hasPreviousMenu(frame[i+2 : menuStart]) {
			rule = i
		}
	}
	if rule < 0 {
		return "", false
	}
	titleIdx := rule + 1
	for titleIdx < menuStart && autoModeApprovalLead(normLine(frame[titleIdx])) {
		titleIdx++
	}
	if titleIdx >= menuStart {
		return "", false
	}
	title := strings.TrimSpace(strings.Split(strings.TrimSpace(frame[titleIdx]), "  ")[0])
	low := strings.ToLower(title)
	switch {
	case strings.HasPrefix(low, "bash"):
		return "Bash", true
	case strings.HasPrefix(low, "create file") || strings.HasPrefix(low, "write"):
		return "Write", true
	case strings.HasPrefix(low, "edit") || strings.HasPrefix(low, "update file"):
		return "Edit", true
	case strings.HasPrefix(low, "read"):
		return "Read", true
	case strings.HasPrefix(low, "fetch"):
		return "Fetch", true
	case low == "tool use":
		return toolUseName(frame[titleIdx+1 : menuStart]), true
	case title != "" && utf8.RuneCountInString(title) <= 40:
		return title, true
	}
	return "", false
}

func hasPreviousMenu(lines []string) bool {
	type row struct {
		n      int
		cursor bool
	}
	var rows []row
	for _, l := range lines {
		if n, c, ok := menuRow(l); ok {
			rows = append(rows, row{n, c})
		}
	}
	sequential := false
	cursors := 0
	for j, r := range rows {
		if j > 0 && r.n == rows[j-1].n+1 {
			sequential = true
		}
		if r.cursor {
			cursors++
		}
	}
	return sequential && cursors == 1
}

func toolUseName(body []string) string {
	open := len(body)
	for i, l := range body {
		if t := strings.TrimSpace(l); t != "" && strings.Trim(t, "╌") == "" {
			open = i
			break
		}
	}
	for _, l := range body[:open] {
		if strings.HasSuffix(strings.TrimRightFunc(l, unicode.IsSpace), "(MCP)") {
			return "MCP"
		}
	}
	call := ""
	if open+1 < len(body) {
		call = strings.TrimSpace(body[open+1])
	}
	if name, _, found := strings.Cut(call, "("); found {
		name = strings.TrimSpace(name)
		if name != "" && utf8.RuneCountInString(name) <= 40 {
			return name
		}
	}
	return "Tool use"
}

func IsOnboardingTheme(screen string) bool {
	tail, ok := menuTail(screen)
	if !ok {
		return false
	}
	lines := normAll(tail)
	return strings.Contains(flatten(strings.Join(tail, "\n")), "choose the text style that looks best with your terminal") &&
		lineStartsWith(lines, "1. auto (match terminal)") &&
		(lineStartsWith(lines, "2. dark mode") || lineStartsWith(lines, "3. light mode"))
}

func IsGrokTrustDialog(screen string) bool {
	tailRaw := tailOf(nonBlankLines(screen), dialogTailLines)
	if ComposerIsIdle(tailRaw) {
		return false
	}
	for _, l := range tailRaw {
		t := strings.TrimLeftFunc(l, unicode.IsSpace)
		if strings.HasPrefix(t, "⏺") || strings.HasPrefix(t, "●") || strings.HasPrefix(t, "⎿") {
			return false
		}
	}
	tail := normAll(tailRaw)
	grokBuild := false
	for _, l := range tail {
		v, ok := strings.CutPrefix(l, "grok build ")
		if !ok {
			continue
		}
		if fields := strings.Fields(v); len(fields) > 0 && isASCIIDigit(rune(fields[0][0])) {
			grokBuild = true
		}
	}
	return lineStartsWith(tail, "do you trust the contents of this directory") &&
		exactOrWrappedPair(tail, "yes, proceed y") && exactOrWrappedPair(tail, "no, quit n") && grokBuild
}

func exactOrWrappedPair(lines []string, exact string) bool {
	for _, l := range lines {
		if l == exact {
			return true
		}
	}
	for i := 0; i+1 < len(lines); i++ {
		if lines[i]+" "+lines[i+1] == exact {
			return true
		}
	}
	return false
}

func IsNotLoggedInReply(screen string) bool {
	for _, l := range tailOf(nonBlankLines(screen), latestReplyTailLines) {
		t := strings.TrimLeftFunc(l, unicode.IsSpace)
		if (strings.HasPrefix(t, "⎿") || strings.HasPrefix(l, string(claude.NoticeMark))) &&
			strings.HasPrefix(normLine(l), "not logged in") && strings.Contains(flatten(l), "/login") {
			return true
		}
	}
	return false
}

func LoginProblemOnScreen(screen string) bool {
	return IsLoginMenu(screen) || IsOnboardingTheme(screen) || IsNotLoggedInReply(screen)
}

func StuckAtLogin(screen string) bool {
	return IsLoginMenu(screen) || IsOnboardingTheme(screen)
}
