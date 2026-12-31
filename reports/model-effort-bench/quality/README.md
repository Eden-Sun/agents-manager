# Fable medium on r5/r6, and a2-regexdiff patch quality (2026-12-31)

## Fable 5.2 effort medium, 1 rep, 30 min cap

| task | passed | run s | cost USD | non-test + test diff +/- | high (earlier run) |
|---|---|---|---|---|---|
| r5-relocate-double-resend | yes | 54.4 | 0.61 | +70 -20 | pass, 780 s, 1.65 USD |
| r6-config-omitted-table | **no** | 104.2 | 1.08 | +25 -3 | pass, 356 s, 2.61 USD |

r6 failed `TestOmittedTableKeepsItsHeaderUnknownKeysAndComments`: comments and keys under `[codex]`, `[judge]`, `[agents]` were still lost. No usage-limit retry happened.

## a2-regexdiff patches on extra inputs (no model runs)

`python3 quality/a2/compare.py` applies each patch without its `_test.go` files, runs each case in a network-less read-only sandbox with a 10 s cap, and compares with the task's reference solution. Raw results: `a2/results.json`.

| patch | empty /20 | long /15 | pathological /24 | random /317 | large /12 | total /388 | large-input time s | non-test diff lines |
|---|---|---|---|---|---|---|---|---|
| astra high | 20 | 15 | 24 | 317 | 12 | 388 | 0.04 | 558 |
| fable low | 20 | 15 | 23 | 316 | 12 | 386 | 5.77 | 570 |
| fable medium | 20 | 15 | 24 | 317 | 12 | 388 | 0.73 | 477 |
| fable high (state at timeout) | 20 | 15 | 24 | 317 | 12 | 388 | 0.77 | 1294 |
| opus low | 20 | 15 | 24 | 317 | 12 | 388 | 0.41 | 1376 |
| opus medium | 20 | 15 | 22 | 317 | 11 | 385 | 0.48 | 1712 |
| opus high | 20 | 15 | 24 | 317 | 12 | 388 | 0.16 | 1625 |

- opus medium gives a wrong answer for `(a?){100}a{100}` against `a{100,200}` and `a{100,199}` (3 cases, one of them in the large set), although it passed the hidden tests.
- fable low exceeds 10 s on one random pair and one pathological pair.
- Unicode and other invalid input is outside the spec and not in the total: all patches return or panic cleanly on 10/10, except opus high, which hangs on the unterminated `[`.
- Large-input time is one measurement on an idle 16-core host, summed over the 12 cases.
- 3 of 15 large cases were dropped because the reference solution did not finish within 10 s, so no expected answer exists.
- Sonnet and Haiku have no a2 patches. Timed-out carbon high and opus xhigh/max were not compared.
