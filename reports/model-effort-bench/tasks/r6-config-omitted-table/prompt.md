You are working in a copy of a Go repository; the daemon lives under godaemon/. Work directly in this directory: do not create branches or worktrees, do not commit, do not look outside this directory and do not use the network. Ignore the workflow parts of AGENTS.md (worktrees, issue claims, check scripts, commits, reports, daemon restarts); keep its code rules (no code comments).

Fix the problem described below. Find the cause yourself. When you stop, the result is graded automatically: the module must build, go vet must be clean for the packages you touched, and tests you cannot see check the acceptance conditions. The existing tests of the packages you touch must still pass. Run go from godaemon/ (go build, go vet, go test are available).

Symptom: config.toml may hold keys the daemon does not know, and saving settings must preserve them. When a table's only content is such unknown keys, for example

[codex]
STOP_HOOK = true # keep

(unknown because key names are case-sensitive), or `[judge]` with `ENABLED = true # keep`, or `[agents]` with `MODEL_MODE = 'x' # keep`, then saving any unrelated setting through the config store (for example changing `server.herdr_session`) deletes the whole table: header, key and comment.

Acceptance: after such a save the file still starts with the original table text, unchanged (header, unknown keys, comments); the new value is written, parses, and is still there after the store is reopened. Keys the daemon owns inside such a table are still removed or updated as before, and a table that holds only daemon-owned keys and is left out of the new config is still removed whole.
