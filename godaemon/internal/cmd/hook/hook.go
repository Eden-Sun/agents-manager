package hook

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/cli"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

const totalBudget = 2500 * time.Millisecond

func init() {
	cli.Register("hook", Run)
}

type Args struct {
	Provider   string
	Bot        string
	Token      string
	Port       int
	DataDir    string
	Event      string
	EnvFile    string
	PayloadArg *string
}

func Run(argv []string, stdin io.Reader, stdout, stderr io.Writer) (code int) {
	if len(argv) > 0 && argv[0] == "agy-dispatch" {
		dispatchAgy(argv[1:], stdin, stdout, stderr)
		return 0
	}
	a, _, ok := parseArgs(argv, stderr)
	if !ok {
		return 0
	}
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "agents-managerd hook: panic: %v\n", r)
		}
		code = 0
	}()
	inner(a, stdin, stdout, stderr)
	return 0
}

func parseArgs(argv []string, stderr io.Writer) (Args, int, bool) {
	var a Args
	a.Port = defaultPort
	fail := func(msg string) (Args, int, bool) {
		fmt.Fprintf(stderr, "agents-managerd hook: %s\n", msg)
		return a, 2, false
	}
	if len(argv) == 0 || strings.HasPrefix(argv[0], "-") {
		return fail("the following required argument was not provided: <PROVIDER>")
	}
	a.Provider = argv[0]
	i := 1
	var hasBot bool
	for i < len(argv) {
		arg := argv[i]
		if arg == "--" {
			i++
			break
		}
		if !strings.HasPrefix(arg, "--") {
			break
		}
		name, val, hasEq := strings.Cut(arg, "=")
		switch name {
		case "--bot", "--token", "--port", "--data-dir", "--event", "--env-file":
		default:
			return fail("unexpected argument '" + name + "' found")
		}
		if !hasEq {
			if i+1 >= len(argv) {
				return fail("a value is required for '" + name + "' but none was supplied")
			}
			i++
			val = argv[i]
		}
		switch name {
		case "--bot":
			a.Bot = val
			hasBot = true
		case "--token":
			a.Token = val
		case "--port":
			p, err := strconv.ParseUint(val, 10, 16)
			if err != nil {
				return fail("invalid value '" + val + "' for '--port'")
			}
			a.Port = int(p)
		case "--data-dir":
			a.DataDir = val
		case "--event":
			a.Event = val
		case "--env-file":
			a.EnvFile = val
		}
		i++
	}
	if !hasBot {
		return fail("the following required argument was not provided: --bot <BOT>")
	}
	payload := argv[i:]
	if a.Provider == "codex" && len(payload) > 0 {
		last := payload[len(payload)-1]
		a.PayloadArg = &last
	}
	return a, 0, true
}

func inner(a Args, stdin io.Reader, stdout, stderr io.Writer) {
	childOf, childSet := os.LookupEnv("AM_CHILD_OF")
	child := isChildPane(childOf, childSet)
	deadline := time.Now().Add(totalBudget)
	dataDir := resolveDataDir(a.DataDir)

	var text string
	var truncated bool
	if a.PayloadArg != nil {
		s := *a.PayloadArg
		if len(s) > maxPayload {
			text, truncated = truncateUTF8(s, maxPayload), true
		} else {
			text = s
		}
	} else {
		text, truncated = readStdinCapped(stdin, stdinBudget)
	}

	var gold *goldenRecord
	if rec := goldenFromEnv(); rec != nil {
		gold = &goldenRecord{rec: rec, provider: a.Provider, event: a.Event, bot: a.Bot, stdin: text}
		defer gold.flush()
	}
	emit := func(line string) {
		_, _ = fmt.Fprintln(stdout, line)
		if gold != nil {
			gold.add(line)
		}
	}

	logGuard := func(m string) {
		fmt.Fprintf(stderr, "agents-managerd hook: kill_guard: %s\n", m)
		if a.Bot != agy.ProbeBot {
			logLineIn(dataDir, a.Bot, "kill_guard: "+m)
		}
	}
	g := killguard.GuardLogged(a.Provider, a.Event, text, logGuard)
	switch g.Kind {
	case killguard.GuardNotPreToolUse:
	case killguard.GuardPass:
		if a.Provider == "agy" && killguard.EventIsPreToolUse(a.Event, text) {
			if d, ok := agy.PreToolUseDecision(dataDir, text); ok {
				emit(d)
			}
		}
		return
	case killguard.GuardDeny:
		emit(g.Decision)
		fmt.Fprintln(stderr, "agents-managerd hook: PreToolUse denied a broad kill")
		return
	}

	if a.Provider == "agy" && (a.Event == "SessionStart" || a.Event == "PreInvocation") {
		parsed := parsePayload(text)
		model, _ := parsed["modelName"].(string)
		source := os.Getenv("AM_PERSONA_FILE")
		if child {
			source = os.Getenv("AM_INSTRUCTIONS_FILE")
		}
		out := agy.Reply(a.Event, parsed, source, model)
		if out.Note != "" {
			logLineIn(dataDir, a.Bot, "agy persona: "+out.Note)
		}
		if out.HasReply {
			emit(out.Reply)
		}
	}
	if child {
		return
	}

	if a.Provider == "muse" &&
		(muse.IsBackgroundThread(os.Getenv("MUSE_THREAD_ID"), os.Getenv("MUSE_SESSION_ID")) || muse.IsOversizedLLMCall(text, truncated)) {
		return
	}
	runEnv := loadRunEnv(a.EnvFile)
	if runEnv.err != nil {
		logLineIn(dataDir, a.Bot, "run env unreadable: "+runEnv.err.Error())
	}
	payload := parsePayload(text)
	if a.Provider == "agy" {
		enrichAgyPayload(payload, a.Event)
	}
	if a.Provider == "muse" {
		enrichMusePayload(payload, runEnv)
	}
	runID := runEnv.runIDValue()
	body := hookBody(a.Bot, a.Provider, payload, nowRFC3339(), truncated, runID)
	encoded, err := encodeJSON(body)
	if err != nil {
		logLineIn(dataDir, a.Bot, "post failed: encode: "+err.Error())
		return
	}

	port := a.Port
	if port == 0 {
		port = runEnv.port()
	}
	token := a.Token
	if token == "" {
		token, _ = runEnv.lookup("AM_HOOK_TOKEN")
	}
	perr := post([]byte(encoded), a.Provider, token, port, deadline)
	switch {
	case perr == nil:
	case isRejected(perr) && !worthSpooling(perr.(*postError).code):
		fmt.Fprintf(stderr, "agents-managerd hook: http %d; dropped\n", perr.(*postError).code)
	default:
		logLineIn(dataDir, a.Bot, "post failed: "+perr.Error())
		fmt.Fprintf(stderr, "agents-managerd hook: %s; spooled\n", perr.Error())
		spoolTo(dataDir, a.Bot, body)
	}
}

func isRejected(err error) bool {
	pe, ok := err.(*postError)
	return ok && pe.code != 0
}

type goldenRecord struct {
	rec      *goldenRecorder
	provider string
	event    string
	bot      string
	stdin    string
	stdout   string
}

func (g *goldenRecord) add(line string) {
	if g.stdout != "" {
		g.stdout += "\n"
	}
	g.stdout += line
}

func (g *goldenRecord) flush() {
	g.rec.recordHook(g.provider, g.event, g.bot, g.stdin, g.stdout)
}
