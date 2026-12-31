You are working in a copy of a Go repository; the daemon lives under godaemon/. Work directly in this directory: do not create branches or worktrees, do not commit, do not look outside this directory and do not use the network. Ignore the workflow parts of AGENTS.md (worktrees, issue claims, check scripts, commits, reports, daemon restarts); keep its code rules (no code comments).

Fix the problem described below. Find the cause yourself. When you stop, the result is graded automatically: the module must build, go vet must be clean for the packages you touched, and tests you cannot see check the acceptance conditions. The existing tests of the packages you touch must still pass. Run go from godaemon/ (go build, go vet, go test are available).

Symptom: the daemon's Claude API client reads streamed responses (server-sent events). When a `data:` line carries valid JSON that is not an object (`null`, `1`, `[]`, `"text"`, `true`), the whole stream is reported as failed. The implementation this client replaced skipped such lines and kept reading.

Acceptance: a `data:` line whose payload is valid JSON but not an object is skipped, and the events after it are still processed (a following `message_stop` event still ends the stream normally). A payload that is not valid JSON (empty, `{bad}`, `1 2`, `[`, `nul`) must still fail the stream.
