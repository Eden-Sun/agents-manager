package admin

import (
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func ScriptCommonHeader() string {
	return rustFormat(tplCommonHeader, map[string]string{
		"dir_helpers":  dirIdentityHelpers,
		"file_helpers": fileIdentityHelpers(ShareLsof),
	})
}

func ResolveFolderScript(p, instance string, hasInstance bool) string {
	return rustFormat(tplResolveFolder, map[string]string{
		"header":   ScriptCommonHeader(),
		"d":        shQuote(p),
		"root_rel": hosts.RemoteRootFor(instance, hasInstance),
	})
}

func CreateFolderScript(root, name string) string {
	return rustFormat(tplCreateFolder, map[string]string{
		"header":      ScriptCommonHeader(),
		"root_quoted": shQuote(root),
		"name_quoted": shQuote(name),
	})
}

func rustFileName(p string) string {
	raw := strings.Split(p, "/")
	parts := []string{}
	for i, c := range raw {
		if c == "" || c == "." && (i > 0 || p == "" || strings.HasPrefix(p, "/")) {
			continue
		}
		parts = append(parts, c)
	}
	if len(parts) == 0 {
		return ""
	}
	last := parts[len(parts)-1]
	if last == "." || last == ".." {
		return ""
	}
	return last
}

func RemoveCreatedFolderScript(workspace string) string {
	return rustFormat(tplRemoveCreatedFolder, map[string]string{
		"header":      ScriptCommonHeader(),
		"ws_quoted":   shQuote(workspace),
		"base_quoted": shQuote(rustFileName(workspace)),
	})
}

func EnsureInboxScript(workspace string) string {
	return rustFormat(tplEnsureInbox, map[string]string{
		"header":    ScriptCommonHeader(),
		"ws_quoted": shQuote(workspace),
	})
}

func InstructionsScript(workspace string) string {
	return rustFormat(tplInstructions, map[string]string{
		"header":    ScriptCommonHeader(),
		"ws_quoted": shQuote(workspace),
	})
}

func WritePrivateFilesScript(dir string) string {
	return rustFormat(tplWritePrivateFiles, map[string]string{
		"header":     ScriptCommonHeader(),
		"dir_quoted": shQuote(dir),
		"ver":        RFSVersionTag,
		"done_tag":   RFSDoneTag,
	})
}

type PrivateFile struct {
	Name string
	Data []byte
}

func EncodePrivateFilesStdin(files []PrivateFile) []byte {
	buf := []byte(RFSVersionTag + "\n")
	for _, f := range files {
		n := len(f.Name) + 1 + len(f.Data)
		buf = append(buf, "FILE "+strconv.Itoa(n)+"\n"...)
		buf = append(buf, f.Name...)
		buf = append(buf, '\t')
		buf = append(buf, f.Data...)
		buf = append(buf, '\n')
	}
	return append(buf, RFSDoneTag+"\n"...)
}

func MarkShareKeepScript(outbox string, keep bool) string {
	flag := "0"
	if keep {
		flag = "1"
	}
	return rustFormat(tplMarkShareKeep, map[string]string{
		"header":        ScriptCommonHeader(),
		"outbox_quoted": shQuote(outbox),
		"keep_flag":     flag,
	})
}

func InboxWriteScript(workspace, storedName string, dataLen int, maxBytes uint64, maxFiles int, race string) string {
	return rustFormat(tplInboxWrite, map[string]string{
		"header":      ScriptCommonHeader(),
		"ws_quoted":   shQuote(workspace),
		"name_quoted": shQuote(storedName),
		"data_len":    strconv.Itoa(dataLen),
		"max_bytes":   strconv.FormatUint(maxBytes, 10),
		"max_files":   strconv.Itoa(maxFiles),
		"race":        race,
	})
}

func InboxHasScript(workspace string, names []string) string {
	var checks strings.Builder
	for _, n := range names {
		checks.WriteString(rustFormat(tplInboxHasCheck, map[string]string{"qn": shQuote(n)}))
	}
	return rustFormat(tplInboxHas, map[string]string{
		"header":    ScriptCommonHeader(),
		"ws_quoted": shQuote(workspace),
		"checks":    checks.String(),
	})
}

func OutboxListScript(outbox string) string {
	return rustFormat(tplOutboxList, map[string]string{
		"header":        ScriptCommonHeader(),
		"outbox_quoted": shQuote(outbox),
	})
}

func OutboxStreamScript(outbox, name string, max uint64) string {
	return rustFormat(tplOutboxStream, map[string]string{
		"header":        ScriptCommonHeader(),
		"outbox_quoted": shQuote(outbox),
		"name_quoted":   shQuote(name),
		"max":           strconv.FormatUint(max, 10),
	})
}

func OutboxReadScript(outbox, name string, max uint64) string {
	return rustFormat(tplOutboxRead, map[string]string{
		"header":        ScriptCommonHeader(),
		"outbox_quoted": shQuote(outbox),
		"name_quoted":   shQuote(name),
		"max":           strconv.FormatUint(max, 10),
	})
}

func relsJSON(rels [][]string) string {
	if rels == nil {
		rels = [][]string{}
	}
	norm := make([]any, len(rels))
	for i, r := range rels {
		parts := make([]any, len(r))
		for j, p := range r {
			parts[j] = p
		}
		norm[i] = parts
	}
	b, err := serdejson.MarshalSorted(norm)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func photoFallback(n int, tag, line string) string {
	var b strings.Builder
	for idx := 0; idx < n; idx++ {
		i := strconv.Itoa(idx)
		b.WriteString("payload=$(printf '%d\\t" + line + "' \"" + i + "\")\n")
		b.WriteString("len=$(printf '%s' \"$payload\" | wc -c | tr -d ' ')\n")
		b.WriteString("printf '" + tag + " %d\\n%s\\n' \"$len\" \"$payload\"\n")
	}
	return b.String()
}

func PhotoStatsScript(workspace string, rels [][]string) string {
	return rustFormat(tplPhotoStats, map[string]string{
		"header":        ScriptCommonHeader(),
		"ws_quoted":     shQuote(workspace),
		"rels_quoted":   shQuote(relsJSON(rels)),
		"fallback_body": photoFallback(len(rels), "STAT", "NONE"),
	})
}

func PhotoFetchScript(workspace string, rels [][]string, eachMax, totalMax uint64) string {
	return rustFormat(tplPhotoFetch, map[string]string{
		"header":        ScriptCommonHeader(),
		"ws_quoted":     shQuote(workspace),
		"rels_quoted":   shQuote(relsJSON(rels)),
		"each_max":      strconv.FormatUint(eachMax, 10),
		"total_max":     strconv.FormatUint(totalMax, 10),
		"fallback_body": photoFallback(len(rels), "PHOTO", "ERR\\tnot_found"),
	})
}

func MeasureScriptAt(workspace, outbox, race string) string {
	hook := ""
	if race != "" {
		hook = race + "\n"
	}
	return rustFormat(tplMeasure, map[string]string{
		"header":    ScriptCommonHeader(),
		"ws_quoted": shQuote(workspace),
		"ob_quoted": shQuote(outbox),
		"race_hook": hook,
	})
}

func PruneOutboxScript(outbox string, keepDays, capBytes uint64, capFiles int) string {
	return PruneOutboxScriptAt(outbox, keepDays, capBytes, capFiles, 0, false)
}

func PruneOutboxScriptAt(outbox string, keepDays, capBytes uint64, capFiles int, now uint64, hasNow bool) string {
	nowExpr := "$(date +%s)"
	if hasNow {
		nowExpr = strconv.FormatUint(now, 10)
	}
	return rustFormat(tplPruneOutbox, map[string]string{
		"header":    ScriptCommonHeader(),
		"ob_quoted": shQuote(outbox),
		"keep_days": strconv.FormatUint(keepDays, 10),
		"now_expr":  nowExpr,
		"cap_bytes": strconv.FormatUint(capBytes, 10),
		"cap_files": strconv.Itoa(capFiles),
	})
}

func ManagedSettingsScript() string { return managedSettingsScript }
