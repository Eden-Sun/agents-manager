package memproc

const dumpFixture = `  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 /bin/zsh -l
  402   401 820000 claude --dangerously-skip-permissions
  403   402  40000 node /x/worker.js
  404   400  20000 /bin/zsh -l
  405   404 640000 codex --yolo
  406   400  10000 /bin/zsh -l
  407   406 300000 claude --resume
  500     1  90000 claude --not-under-herdr
---AM-START---
  400 Wed Sep 24 10:00:00 2026
  401 Wed Sep 24 10:00:01 2026
  402 Wed Sep 24 10:00:02 2026
  403 Wed Sep 24 10:00:03 2026
  404 Wed Sep 24 10:00:04 2026
  405 Wed Sep 24 10:00:05 2026
  406 Wed Sep 24 10:00:06 2026
  407 Wed Sep 24 10:00:07 2026
  500 Wed Sep 24 10:00:08 2026
---AM-ENV---
  401 /bin/zsh -l HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  402 claude HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  403 node HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  404 /bin/zsh -l HERDR_PANE_ID=w2:p1
  405 codex HERDR_PANE_ID=w2:p1
  406 /bin/zsh -l
  407 claude
`

const killTreeFixture = `  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 -zsh
  402   401  20000 bash deploy.sh
  403   400  30000 -zsh
  404   403  20000 env -i /usr/bin/python3 -m http.server
  405   400  30000 -zsh
  406   405  20000 node dev.js
---AM-START---
  400 Wed Sep 24 10:00:00 2026
  401 Wed Sep 24 10:00:01 2026
  402 Wed Sep 24 10:00:02 2026
  403 Wed Sep 24 10:00:03 2026
  404 Wed Sep 24 10:00:04 2026
  405 Wed Sep 24 10:00:05 2026
  406 Wed Sep 24 10:00:06 2026
---AM-ENV---
  402 bash deploy.sh HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1 AM_PROJECT_ID=p1
  406 node dev.js HERDR_PANE_ID=w9:p9 AM_BOT_ID=someone-else
`

const listenFixture = `  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 -zsh
  402   401  20000 /home/u/.local/bin/agy
  403   401  20000 node /usr/lib/node_modules/@anthropic-ai/claude-code/bin/claude.js --resume
  404   401  20000 node next dev --port 3010
  405   401  20000 python3 -m http.server 8000
  406   401  20000 codex exec
---AM-ENV---
`
