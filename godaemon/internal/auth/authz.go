package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
)

const expertNoChild = "專家模式沒有 child：用 agm peers 找同專案的頂層執行者／顧問，以 herdr agent prompt bot:<id> --expect-result 派工；管理者缺人手用 agm hire 增聘執行者。"

func (rv Resolver) Authorize(r *http.Request) (Principal, *Rejection) {
	rv = rv.perRequest()
	escaped := r.URL.EscapedPath()
	if r.Method == http.MethodPost && voiceTranscriptionPath(escaped) && (rv.bodyRejectsVoice(r.Header)) {
		return Principal{}, userOnly()
	}
	if escaped == "/api/session" && CarriesMachineCredentials(r.Header) {
		return Principal{}, userOnly()
	}
	p, rej := rv.Resolve(r)
	if rej != nil {
		return Principal{}, rej
	}
	if rej := rv.Check(p, r); rej != nil {
		return Principal{}, rej
	}
	return p, nil
}

func (rv Resolver) bodyRejectsVoice(h http.Header) bool {
	if present(h, headerBotID) || present(h, headerBotToken) || present(h, headerServiceID) ||
		present(h, headerServiceTok) || present(h, headerChildSpawn) || present(h, headerChildToken) {
		return true
	}
	return !present(h, headerUIToken) || !tokenMatches(rv.UIToken, h.Get(headerUIToken))
}

func voiceTranscriptionPath(escaped string) bool {
	segs, ok := decodedSegments(escaped)
	return ok && len(segs) == 5 && segs[0] == "api" && segs[1] == "bots" && segs[3] == "voice" && segs[4] == "transcriptions"
}

func (rv Resolver) Check(p Principal, r *http.Request) *Rejection {
	rv = rv.perRequest()
	method := r.Method
	escaped := r.URL.EscapedPath()
	if p.Kind != User && uiOnlyPath(escaped) {
		return unauthorized()
	}
	if isSpawnAuthority(method, escaped) && p.Kind != Bot {
		return forbiddenJSON(map[string]string{"error": "forbidden"})
	}
	switch p.Kind {
	case User:
		return nil
	case Service:
		if !serviceAllows(p.ServiceID, method, escaped) {
			return forbiddenJSON(map[string]string{"error": "service scope denied", "service": p.ServiceID})
		}
		return nil
	case Bot:
		return rv.botCheck(p.BotID, r)
	case Child:
		return rv.childCheck(p, r)
	case Unauthenticated:
		return unauthorized()
	}
	return unauthorized()
}

func uiOnlyPath(escaped string) bool {
	return escaped == "/ws" || patternMatches("/api/hosts/{name}/shells/{pane_id}/stream", escaped)
}

func isSpawnAuthority(method, escaped string) bool {
	return method == http.MethodGet && escaped == "/api/spawn-authority"
}

func (rv Resolver) botCheck(bot string, r *http.Request) *Rejection {
	escaped := r.URL.EscapedPath()
	segs, decodeOK := decodedSegments(escaped)
	ctx := configcheck.WithHTTPCaller(r.Context(), configcheck.DescribeRequest(r, &bot, nil))
	if rej := rv.botSection(ctx, bot, r.Method, r.URL, segs, decodeOK); rej != nil {
		return rej
	}
	if rej := rv.agmGate(bot, r.Method, escaped); rej != nil {
		return rej
	}
	if isGetOrHead(r.Method) && handlerUserOnly(escaped) {
		return userOnly()
	}
	if isSpawnAuthority(r.Method, escaped) {
		return rv.spawnAuthority(bot)
	}
	return nil
}

func handlerUserOnly(escaped string) bool {
	for _, pattern := range handlerUserOnlyGET {
		if patternMatches(pattern, escaped) {
			return true
		}
	}
	return false
}

func (rv Resolver) botSection(ctx context.Context, caller, method string, u *url.URL, segs []string, decodeOK bool) *Rejection {
	pol, hasPol := policyFor(method, u)
	role, err := rv.roleOf(caller)
	if err != nil {
		return unavailable()
	}
	pathDecided := false
	if hasPol {
		if rej := policyRefuses(pol, role != "", caller, segs); rej != nil {
			return rej
		}
		allowed, decided, err := rv.policyAllows(ctx, pol, role != "", caller, method, u, segs, decodeOK)
		if err != nil {
			return unavailable()
		}
		if !allowed {
			return userOnly()
		}
		pathDecided = decided
	}
	if !decodeOK {
		return botScopeDenied(caller, "")
	}
	if !pathDecided {
		if rej, err := rv.authorizeBotPath(ctx, caller, method, segs); err != nil {
			return unavailable()
		} else if rej != nil {
			return rej
		}
	}
	return rv.shareGuard(method, segs)
}

func (rv Resolver) policyAllows(ctx context.Context, pol policy, isRole bool, caller, method string, u *url.URL, segs []string, decodeOK bool) (allowed, pathDecided bool, err error) {
	switch pol {
	case policyUserOrSameProjectBot:
		if !decodeOK {
			return false, false, nil
		}
		ok, err := rv.scheduleReadAllows(ctx, caller, true, segs)
		return ok, ok, err
	case policyManagerAnswer:
		if !decodeOK {
			return false, false, nil
		}
		ok, err := rv.managerAnswerAllows(caller, segs)
		return ok, ok, err
	case policyUserOrAgm:
		if isRole {
			return true, false, nil
		}
		if !decodeOK {
			return false, false, nil
		}
		ok, err := rv.agmExceptionAllows(ctx, caller, method, u, segs)
		return ok, false, err
	case policyUserOnly:
		if !decodeOK {
			return false, false, nil
		}
		if method == http.MethodPost && len(segs) == 4 && segs[0] == "api" && segs[1] == "turns" && segs[3] == "withdraw" && rv.senderMayWithdraw(segs[2], caller) {
			return true, false, nil
		}
		ok, err := rv.managerBaseSnapshot(caller, segs)
		if err != nil || ok {
			return ok, false, err
		}
		ok, err = rv.fleetCodexStopHookRoute(ctx, caller, method, segs)
		return ok, false, err
	case policyAnyBot, policyAgmRole, policyServiceOnly, policyUIOnly:
	}
	return true, false, nil
}

func policyRefuses(pol policy, isRole bool, caller string, segs []string) *Rejection {
	if pol == policyAgmRole && !isRole {
		return forbiddenJSON(map[string]string{"error": "forbidden", "reason": "role_required", "bot_id": caller,
			"message": "這支只給 AGM 角色（巡檢／協調者）：這顆 bot 證明得了自己，但它不是巡檢也不是協調者"})
	}
	if pol == policyUIOnly {
		return forbiddenJSON(map[string]string{"error": "forbidden", "reason": "ui_only",
			"message": "這支只給使用者在 UI 上按；bot 要做請照 SPEC §18.10 申請核准"})
	}
	if pol == policyServiceOnly && len(segs) > 2 {
		return forbiddenJSON(map[string]string{"error": "forbidden", "reason": "service_only", "service": segs[2]})
	}
	return nil
}

func (rv Resolver) agmExceptionAllows(ctx context.Context, caller, method string, u *url.URL, segs []string) (bool, error) {
	allowed := false
	if confirm := method == http.MethodDelete && u.Query().Has("confirm"); !confirm {
		ok, err := rv.managerMayStart(caller, method, segs)
		if err != nil {
			return false, err
		}
		if !ok {
			if ok, err = rv.fleetOperatorRoute(ctx, caller, method, segs); err != nil {
				return false, err
			}
		}
		allowed = ok
	}
	topLevel := len(segs) == 3 && segs[0] == "api"
	if (method == http.MethodPatch && topLevel && segs[1] == "projects") || (method == http.MethodDelete && topLevel && segs[1] == "identities") {
		ok, err := rv.isFleetOperator(ctx, caller)
		if err != nil {
			return false, err
		}
		allowed = allowed || ok
	}
	return allowed, nil
}

func (rv Resolver) agmGate(bot, method, escaped string) *Rejection {
	if !gatedRoute(method, escaped) {
		return nil
	}
	return rv.roleRequired(bot)
}

func (rv Resolver) roleRequired(bot string) *Rejection {
	role, err := rv.roleOf(bot)
	if err != nil {
		return unavailable()
	}
	if role != "" {
		return nil
	}
	return AGMRoleRequired(bot)
}

func AGMRoleRequired(bot string) *Rejection {
	return forbiddenJSON(map[string]string{
		"error":   "forbidden",
		"reason":  "role_required",
		"message": "這支只給 AGM 角色（巡檢／協調者）或沒有 bot 身份的使用者：這顆 bot 證明得了自己，但它不是巡檢也不是協調者",
		"bot_id":  bot,
	})
}

func IsAgmGatedPattern(pattern string) bool {
	for _, g := range agmGatePairs {
		if g.pattern == pattern {
			return true
		}
	}
	return false
}

func (rv Resolver) AgmGate405(p Principal, pattern string) *Rejection {
	if p.Kind != Bot || !IsAgmGatedPattern(pattern) {
		return nil
	}
	return rv.roleRequired(p.BotID)
}

func gatedRoute(method, escaped string) bool {
	m := method
	if m == http.MethodHead {
		m = http.MethodGet
	}
	for _, g := range agmGatePairs {
		if g.method == m && patternMatches(g.pattern, escaped) {
			return true
		}
	}
	return false
}

func (rv Resolver) spawnAuthority(id string) *Rejection {
	b, found, err := rv.bot(id)
	if err != nil {
		return unavailable()
	}
	if !found || b.deleted.Valid {
		return forbiddenJSON(map[string]string{"error": "forbidden"})
	}
	p, found, err := rv.project(b.projectID)
	if err != nil {
		return unavailable()
	}
	if !found || p.deleted.Valid {
		return forbiddenJSON(map[string]string{"error": "forbidden"})
	}
	if b.parent.Valid || b.managedBy == "child" {
		return forbiddenJSON(map[string]string{"error": "forbidden", "reason": "child_cannot_spawn"})
	}
	if p.mode == "expert" {
		return forbiddenJSON(map[string]string{"error": "forbidden", "reason": "expert_no_child", "message": expertNoChild})
	}
	return nil
}

func (rv Resolver) shareGuard(method string, segs []string) *Rejection {
	switch {
	case method == http.MethodDelete && len(segs) == 3 && segs[0] == "api" && segs[1] == "bots":
		return rv.shareBotGuard(segs[2])
	case method == http.MethodPost && len(segs) == 4 && segs[0] == "api" && segs[1] == "bots" && segs[3] == "stop":
		return rv.shareBotGuard(segs[2])
	case method == http.MethodDelete && len(segs) == 3 && segs[0] == "api" && segs[1] == "projects":
		id, found, err := rv.scalarString(
			"SELECT r.bot_id FROM shared_bots r JOIN bots b ON b.id = r.bot_id AND b.deleted_at IS NULL WHERE b.project_id = ? LIMIT 1",
			segs[2],
		)
		if err != nil {
			return shareProtected("")
		}
		if found {
			return shareProtected(id)
		}
	}
	return nil
}

func (rv Resolver) shareBotGuard(id string) *Rejection {
	shared, err := rv.isShareBot(id)
	if err != nil {
		return shareProtected("")
	}
	if shared {
		return shareProtected(id)
	}
	return nil
}

func shareProtected(id string) *Rejection {
	return forbiddenJSON(map[string]string{"error": "forbidden", "reason": "share_bot_protected", "bot_id": id})
}

func decodedSegments(escaped string) ([]string, bool) {
	var out []string
	for _, part := range strings.Split(escaped, "/") {
		if part == "" {
			continue
		}
		seg, ok := decodeSegment(part)
		if !ok {
			return nil, false
		}
		out = append(out, seg)
	}
	return out, true
}

func decodeSegment(s string) (string, bool) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			out = append(out, s[i])
			continue
		}
		if i+2 >= len(s) {
			return "", false
		}
		hi, ok1 := hexVal(s[i+1])
		lo, ok2 := hexVal(s[i+2])
		if !ok1 || !ok2 {
			return "", false
		}
		out = append(out, hi*16+lo)
		i += 2
	}
	if !utf8.Valid(out) {
		return "", false
	}
	return string(out), true
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func forbiddenJSON(v map[string]string) *Rejection {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return unavailable()
	}
	return &Rejection{Status: http.StatusForbidden, Body: strings.TrimSuffix(buf.String(), "\n")}
}

func botScopeDenied(caller, resource string) *Rejection {
	body := map[string]string{"error": "forbidden", "reason": "bot_resource_scope", "bot_id": caller}
	if resource != "" {
		body["resource"] = resource
	}
	return forbiddenJSON(body)
}

func userOnly() *Rejection {
	return &Rejection{Status: http.StatusForbidden, Body: bodyUserOnly}
}

func (rv Resolver) authorizeBotPath(ctx context.Context, caller, method string, segs []string) (*Rejection, error) {
	if len(segs) == 0 || segs[0] != "api" {
		return nil, nil
	}
	resource := ""
	switch {
	case len(segs) >= 3 && segs[1] == "bots" && segs[2] != "deleted" && segs[2] != "restart-idle":
		verdict, err := rv.botTargetVerdict(ctx, caller, method, segs)
		if err != nil {
			return nil, err
		}
		switch verdict {
		case verdictAllow:
			return nil, nil
		case verdictDenyNoResource:
			return botScopeDenied(caller, ""), nil
		case verdictTargetBot:
			resource = "bot"
		}
	case len(segs) >= 3 && segs[1] == "projects":
		proj, found, err := rv.project(segs[2])
		if err != nil {
			return nil, err
		}
		if found {
			ok, err := rv.projectInBotTree(caller, proj.id)
			if err != nil || ok {
				return nil, err
			}
			if method == http.MethodPatch && len(segs) == 3 {
				fleet, err := rv.isFleetOperator(ctx, caller)
				if err != nil || fleet {
					return nil, err
				}
			}
			resource = "project"
		}
	case len(segs) >= 3 && segs[1] == "turns":
		owner, found, err := rv.scalarString("SELECT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE t.id = ?", segs[2])
		if err != nil {
			return nil, err
		}
		if found {
			if ok, err := rv.descendsOrIs(caller, owner); err != nil || ok {
				return nil, err
			}
			if isGetOrHead(method) {
				if ok, err := rv.expertOver(caller, owner); err != nil || ok {
					return nil, err
				}
			}
			if method == http.MethodPost && len(segs) == 4 && segs[3] == "withdraw" && rv.senderMayWithdraw(segs[2], caller) {
				return nil, nil
			}
			resource = "turn"
		}
	case len(segs) >= 3 && segs[1] == "attachments":
		owner, found, err := rv.scalarString("SELECT bot_id FROM attachments WHERE id = ?", segs[2])
		if err != nil {
			return nil, err
		}
		if found {
			if ok, err := rv.descendsOrIs(caller, owner); err != nil || ok {
				return nil, err
			}
			if isGetOrHead(method) {
				if ok, err := rv.expertOver(caller, owner); err != nil || ok {
					return nil, err
				}
			}
			resource = "attachment"
		}
	case len(segs) >= 4 && segs[1] == "supervisor" && segs[2] == "assignments":
		owner, found, err := rv.scalarString("SELECT target_bot_id FROM supervisor_assignments WHERE id = ?", segs[3])
		if err != nil {
			return nil, err
		}
		if found {
			explicit := (len(segs) == 4 && method == http.MethodGet) || (len(segs) == 5 && segs[4] == "review" && method == http.MethodPost)
			if ok, err := rv.descendsOrIs(caller, owner); err != nil || ok {
				return nil, err
			}
			if explicit {
				role, err := rv.roleOf(caller)
				if err != nil || role != "" {
					return nil, err
				}
			}
			resource = "assignment"
		}
	}
	if resource == "" {
		return nil, nil
	}
	return botScopeDenied(caller, resource), nil
}

func isGetOrHead(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}
