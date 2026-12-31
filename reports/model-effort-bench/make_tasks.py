#!/usr/bin/env python3
import json, os, subprocess

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))

REPO_INTRO = """You are working in a copy of a Go repository; the daemon lives under godaemon/. Work directly in this directory: do not create branches or worktrees, do not commit, do not look outside this directory and do not use the network. Ignore the workflow parts of AGENTS.md (worktrees, issue claims, check scripts, commits, reports, daemon restarts); keep its code rules (no code comments).

Fix the problem described below. Find the cause yourself. When you stop, the result is graded automatically: the module must build, go vet must be clean for the packages you touched, and tests you cannot see check the acceptance conditions. The existing tests of the packages you touch must still pass. Run go from godaemon/ (go build, go vet, go test are available).

"""

ALGO_INTRO = """You are working in a small Go module (module name `bench`, standard library only). Work directly in this directory: do not look outside it and do not use the network.

Implement the function described below in the file that already holds its stub; keep the package name and the signature. When you stop, the result is graded automatically with go build, go vet and tests you cannot see.

"""

TASKS = [
    dict(id="r1-agy-third-party-quota", kind="repo", difficulty="easy", fix="526deb1b15",
         hidden=["godaemon/internal/lifecycle/classify/banner_test.go"],
         target=["internal/lifecycle/classify:TestAnAgyThirdPartyQuotaBannerIsExhaustionNotARateLimitRetry"],
         prompt="""Symptom: the agy CLI (1.5.32) can end a turn with a quota banner the daemon does not recognise: `Third-party quota reached.` or, with details, `Third-party quota reached for Claude Opus 4.5. Resets in 2h0m0s.`. On the agy screen the line is prefixed with `⚠ `; in failure details it can arrive wrapped as `RESOURCE_EXHAUSTED (code 8): Third-party quota reached...`. Today the turn is closed as a plain API error and the bot keeps receiving prompts that hit the same wall.

Acceptance: the daemon's error-text classification treats these lines the way it already treats agy's `Individual quota reached ... Resets in ...` banner. The line is found as the turn's error line on an agy screen; it counts as a quota limit and as quota exhaustion (also when wrapped in the RESOURCE_EXHAUSTED prefix); its error kind is `quota_limit`; and a `Resets in 2h0m0s` part is read as the reset time. Ordinary prose that merely starts with the same words (for example `third-party quota reachedness is a made-up word`) must not count as quota exhaustion."""),
    dict(id="r2-stream-non-object-data", kind="repo", difficulty="easy", fix="f3f1439952",
         hidden=["godaemon/internal/services/ai/claudeapi/stream_test.go"],
         target=["internal/services/ai/claudeapi:TestAStreamLineThatIsValidJSONButNotAnObjectIsSkippedAndBrokenJSONFails"],
         prompt="""Symptom: the daemon's Claude API client reads streamed responses (server-sent events). When a `data:` line carries valid JSON that is not an object (`null`, `1`, `[]`, `"text"`, `true`), the whole stream is reported as failed. The implementation this client replaced skipped such lines and kept reading.

Acceptance: a `data:` line whose payload is valid JSON but not an object is skipped, and the events after it are still processed (a following `message_stop` event still ends the stream normally). A payload that is not valid JSON (empty, `{bad}`, `1 2`, `[`, `nul`) must still fail the stream."""),
    dict(id="r3-replaced-retry-timer", kind="repo", difficulty="medium", fix="94e8acecde",
         hidden=["godaemon/internal/lifecycle/queue/queue_test.go"],
         target=["internal/lifecycle/queue:TestAReplacedRetryTimerStopsInsteadOfWaitingOutItsDelay"],
         prompt="""Symptom: the message queue arms one retry timer per bot. When a sooner retry replaces a timer that is already armed, the replaced timer is not stopped: its background task (`queue-retry`) and its clock timer keep waiting out the old delay (up to 300 seconds), only to find out they are stale.

Acceptance: as soon as a bot's retry timer is replaced by a sooner one, the replaced timer's clock timer is stopped and its background task ends; only the new timer stays pending (one waiter on the clock, one unfinished `queue-retry` task for that bot). The replaced timer never fires. Everything else stays as it is: a later retry does not replace a sooner one, and firing and shutdown behave as before."""),
    dict(id="r4-agy-limit-hit-pool", kind="repo", difficulty="medium", fix="5b34c4fc3f",
         hidden=["godaemon/internal/lifecycle/turnerror/limithit_agyweekly_test.go"],
         target=["internal/lifecycle/turnerror:TestAClaudeGPTFiveHourHitDoesNotMergeIntoAStandingGeminiWeeklyHit",
                 "internal/lifecycle/turnerror:TestAGeminiFiveHourHitDoesNotMergeIntoAStandingClaudeGPTWeeklyHit"],
         prompt="""Symptom: an agy account has two separate quota pools, Gemini and Claude/GPT, each with a 5-hour and a weekly window, and both pools print the same banner (`Individual quota reached. Please upgrade your subscription to increase your limits. Resets in <duration>.`). When a limit hit is recorded for an agy bot while the account already has a standing limit hit with the same message, the daemon merges the two even when the standing hit belongs to the other pool. The new hit is then promoted to a weekly hit and inherits the other pool's recovery time, so the bot's own pool stays blocked for hours too long.

Acceptance: a repeated hit is merged with the standing hit only when the standing hit belongs to the same pool as the new one. Example: the account has a standing Gemini weekly hit (until now+26h); a bot on a Claude model reports `... Resets in 3h0m0s.` while the Claude/GPT 5-hour window is at 92% and the Claude/GPT weekly window at 40%. The recorded hit must be the Claude/GPT 5-hour bucket with until about now+3h, the Claude/GPT 5-hour window is saturated to 100, and neither weekly window changes. The mirrored case (standing Claude/GPT weekly hit, new hit from a bot on a Gemini model) behaves the same way for the Gemini 5-hour bucket. Merging inside one pool keeps working as before."""),
    dict(id="r5-relocate-double-resend", kind="repo", difficulty="hard", fix="6f2097c680",
         hidden=["godaemon/internal/projectrelocate/journal_test.go"],
         target=["internal/projectrelocate:TestAResendWaitingOnAnAbandonedMoveStartsItAgain",
                 "internal/projectrelocate:TestASecondResendWaitingOnTheFirstEndsAsANoOp"],
         prompt="""Symptom: moving a project to a new path happens in steps (config.toml first, then the DB) and is recorded as an open `project_relocate` intent, so a half-done move (config.toml on the new path, DB still on the old one) can be resumed by sending the same path again. When the same path is resent twice at once (a double submit, or a client retrying after its timeout while the first request is still running), both requests pick up the same open intent. The second waits for the project's bot locks while the first rewrites the DB and closes the intent. The second then tries to rewrite the DB for the intent that is already closed, fails, and the API takes that as a failed move and restores config.toml to the old path. The result: config.toml on the old path, the DB (bot working directories, attachments, aliases) on the new one, and no open intent left to repair it.

Acceptance, at the step that prepares a move: a resend that had to wait behind another request for the same project looks at the move again once it holds the locks. If the request in front finished the move meanwhile, the waiting resend ends as a no-op: no move to perform and no error, the intent stays `done`, and the DB keeps the new paths. If the request in front abandoned the move instead (project back on the old path, intent closed), the waiting resend prepares the move again as a fresh move from the old path to the new path, with no intent id yet, like any first-time move. A resend must still wait for the request in front of it; the two never run at the same time."""),
    dict(id="r6-config-omitted-table", kind="repo", difficulty="hard", fix="f91c882d80",
         hidden=["godaemon/internal/config/owned_sections_test.go"],
         target=["internal/config:TestOmittedTableKeepsItsHeaderUnknownKeysAndComments"],
         packages=["./internal/config/", "./internal/tomltext/"],
         prompt="""Symptom: config.toml may hold keys the daemon does not know, and saving settings must preserve them. When a table's only content is such unknown keys, for example

[codex]
STOP_HOOK = true # keep

(unknown because key names are case-sensitive), or `[judge]` with `ENABLED = true # keep`, or `[agents]` with `MODEL_MODE = 'x' # keep`, then saving any unrelated setting through the config store (for example changing `server.herdr_session`) deletes the whole table: header, key and comment.

Acceptance: after such a save the file still starts with the original table text, unchanged (header, unknown keys, comments); the new value is written, parses, and is still there after the store is reopened. Keys the daemon owns inside such a table are still removed or updated as before, and a table that holds only daemon-owned keys and is left out of the new config is still removed whole."""),
    dict(id="a1-bracelet", kind="algo", difficulty="hard", package="bracelet",
         target=["bracelet:TestHiddenSmallValuesMatchExhaustiveEnumeration", "bracelet:TestHiddenLargeValues"],
         prompt="""Implement `func Count(n, k uint64) uint64` in package `bracelet` (bracelet/bracelet.go).

A bracelet is a closed ring of n beads; each bead has one of k colours. Two bracelets are the same if one can be turned into the other by rotating the ring, flipping it over, or both. Count the distinct bracelets in which no two neighbouring beads have the same colour (the ring is closed, so the first and the last bead are neighbours too). Return the count modulo 998244353.

Limits: 3 <= n <= 10^12 and 1 <= k <= 10^9. Each call must finish within 2 seconds.

Examples: Count(3, 3) = 1, Count(4, 2) = 1, Count(6, 3) = 13."""),
    dict(id="a2-regexdiff", kind="algo", difficulty="hard", package="regexdiff",
         target=["regexdiff:TestHiddenDistinguish"],
         prompt="""Implement `func Distinguish(a, b string) (witness string, differ bool)` in package `regexdiff` (regexdiff/regexdiff.go).

a and b are patterns in the language below. A pattern matches a string when it matches the whole string. Strings consist of the lower-case letters a to z only. If some string is matched by exactly one of the two patterns, return the shortest such string and true; among the shortest, return the one that comes first in dictionary order (a < b < ... < z). The witness may be the empty string. If the two patterns match exactly the same strings, return "" and false.

Pattern language (inputs are always valid):

    expr   := inter ( '|' inter )*          either
    inter  := concat ( '&' concat )*        both: the string must match every operand
    concat := item*                         one after another; an empty concat matches only the empty string
    item   := '!' item | atom quant?
    quant  := '*' | '+' | '?' | '{' m '}' | '{' m ',' '}' | '{' m ',' n '}'
    atom   := letter | '.' | '[' '^'? range+ ']' | '(' expr ')'
    range  := letter | letter '-' letter

- `|` binds loosest, then `&`, then concatenation. Operands of `|` and `&` may be empty.
- `!x` matches every string of letters a to z that x does not match. It applies to the one item after it, including that item's quantifier: `!a*b` means `(!(a*))b`, and `!ab` means `(!a)b`.
- A quantifier applies to the atom before it; an atom has at most one quantifier. `{m}` is exactly m times, `{m,}` is m or more, `{m,n}` is m to n times, with 0 <= m <= n <= 100.
- `.` is any one letter a to z. `[...]` is one letter out of the listed letters and ranges; `[^...]` is one letter a to z that is not listed.
- `()` and the empty pattern match only the empty string.

Limits: each pattern is at most 300 characters. The hidden tests hold a few hundred pattern pairs, some with witnesses hundreds of letters long, and the whole set must finish within 60 seconds.

Examples: Distinguish("a*", "a+") = "", true. Distinguish("!a", ".*") = "a", true. Distinguish("(!a)*", "!a") = "", false. Distinguish("a|b&c", "(a|b)&c") = "a", true. Distinguish("[a-cx-z]", "[abcyz]") = "x", true."""),
]


def git(*a):
    return subprocess.run(["git", "-C", REPO, *a], capture_output=True, text=True, check=True).stdout


def main():
    for t in TASKS:
        d = os.path.join(HERE, "tasks", t["id"])
        os.makedirs(d, exist_ok=True)
        meta = {k: t[k] for k in ("id", "kind", "difficulty", "target")}
        if t["kind"] == "repo":
            fix = git("rev-parse", t["fix"]).strip()
            meta["fix"] = fix
            meta["parent"] = git("rev-parse", fix + "^").strip()
            meta["subject"] = git("log", "-1", "--format=%s", fix).strip()
            meta["fix_files"] = [f for f in git("show", "--name-only", "--format=", fix).split() if f.endswith(".go") and not f.endswith("_test.go")]
            meta["hidden"] = t["hidden"]
            meta["packages"] = t.get("packages") or sorted({"./" + os.path.dirname(h)[len("godaemon/"):] + "/" for h in t["hidden"]})
            for h in t["hidden"]:
                dst = os.path.join(d, "hidden", h)
                os.makedirs(os.path.dirname(dst), exist_ok=True)
                with open(dst, "w") as f:
                    f.write(git("show", f"{fix}:{h}"))
            prompt = REPO_INTRO + t["prompt"] + "\n"
        else:
            meta["package"] = t["package"]
            meta["packages"] = ["./" + t["package"] + "/"]
            prompt = ALGO_INTRO + t["prompt"] + "\n"
        with open(os.path.join(d, "prompt.md"), "w") as f:
            f.write(prompt)
        with open(os.path.join(d, "task.json"), "w") as f:
            json.dump(meta, f, indent=2, ensure_ascii=False)
            f.write("\n")
        print(t["id"], t["difficulty"], len(prompt))


if __name__ == "__main__":
    main()
