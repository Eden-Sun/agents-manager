# Model x effort benchmark (Fable vs Opus, 5 efforts)

- `tasks/<id>/task.json`, `prompt.md`, `hidden/` (tests copied in after the model stops); algorithm tasks also have `base/` (stub module) and `reference/` (solution and the checks that validated the hidden tests).
- `make_tasks.py` writes the task folders; `verify_candidate.py <sha>` checks that a commit's tests fail at its parent and pass at the fix.
- `bench.py prepare` builds the base trees and proves every task with the real grader (base fails, fix passes) into `results/prepare.json`.
- `bench.py run --reps 2 --jobs 3` runs every task x model x effort cell in random order, skipping cells already in `results/runs.jsonl`; `--only "task=a;model=fable;effort=low,max"` limits it.
- `bench.py summary` prints one line per cell.
- Results: `results/runs.jsonl` (one record per run), `raw/` (CLI JSON and stderr), `patches/` (the model's diff), `grade/` (build, vet and test output), `attempts.jsonl` (retried infrastructure errors), `progress.log`.
- Work trees and the account map (`accounts.json`, model alias to CLAUDE_CONFIG_DIR, or for an agy alias an optional `{"account": "<label>", "home": "<HOME of that login>"}`; only the label is recorded, default `ag0`) live in `~/.cache/model-effort-bench/`, outside the repo.

## Other CLIs

- Model aliases `astra` (`codex exec`, `gpt-6.3-astra`), `carbon` (`agy -p`, `gemini-4-carbon-high`) and `neon` (`agy -p`, `gemini-4-neon-high`) run through the same tree, grader and timeout; they use the CLI's existing default login and raw output is `raw/<run>.jsonl`.
- `--lanes` runs one worker per model (at most 3), each taking tasks in the order given in `--only task=...`. `BENCH_RESULTS=<dir under this folder>` keeps a separate result set.
- `tool_calls` counts tool uses for every CLI; `num_turns` is whatever the CLI reports (codex and agy report one turn per prompt). The `web_access` flag marks web tools or `curl`/`wget` to a remote host.
- agy has no switch that turns `search_web` off (a deny rule in `--settings` is ignored under `--dangerously-skip-permissions`).

```sh
BENCH_MODELS=fable,astra,carbon BENCH_RESULTS=results/three-models BENCH_INFRA_ATTEMPTS=2 python3 bench.py run --reps 1 --lanes --only "task=a2-regexdiff,r6-config-omitted-table,r5-relocate-double-resend;effort=high"
```
