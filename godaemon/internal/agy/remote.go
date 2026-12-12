package agy

import (
	_ "embed"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

var (
	//go:embed assets/remote_enrich.py
	remoteEnrichPy string
	//go:embed assets/remote_persona_reply.py
	remotePersonaReplyPy string
	//go:embed assets/remote_dispatch.sh
	remoteDispatchTemplate string
)

func RemoteDispatchScript(root, instance string) string {
	gate := "[ -z \"${AM_INSTANCE:-}\" ] || { cat >/dev/null 2>&1; am_reply; exit 0; }\n"
	if instance != "" {
		gate = "[ \"${AM_INSTANCE:-}\" = " + hosts.SHQuote(instance) + " ] || { cat >/dev/null 2>&1; am_reply; exit 0; }\n"
	}
	return strings.NewReplacer(
		"__AM_GATE__", gate,
		"__AM_ROOT__", root,
		"__AM_PY__", remoteEnrichPy,
		"__AM_REPLY_PY__", remotePersonaReplyPy,
		"__AM_FALLBACK_REPLY__", hosts.SHQuote(injectReply([]any{AttributionStep("")})),
	).Replace(remoteDispatchTemplate)
}

func WriteRemoteDispatcherScript(path, text string) string {
	delim := "AM_AGY_DISPATCH_EOF"
	for strings.Contains(text, delim) {
		delim += "_"
	}
	return "set -e\numask 077\nW=" + hosts.SHQuote(path) + "\nmkdir -p \"$(dirname \"$W\")\"\nWT=$(mktemp \"$W.tmp.XXXXXX\")\ntrap 'rm -f \"$WT\"' EXIT\ncat > \"$WT\" <<'" + delim + "'\n" + text + delim + "\nchmod 700 \"$WT\"\nmv -f \"$WT\" \"$W\"\nprintf 'AM_AGY_DISPATCH_OK\\n'\n"
}
