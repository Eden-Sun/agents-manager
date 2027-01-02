# AG Man: run your coding agents from your phone

English | [繁體中文](README.zh-TW.md) | [简体中文](README.zh-CN.md) | [日本語](README.ja.md)

**AG Man is a self-hosted web app that turns Claude Code, Codex, and other coding agents on your own computers into chats you can open on any device.**

```mermaid
flowchart TD
  P["Your phone"] --> AG["AG Man<br/>one web page, runs on your machine"]
  D["Your computer"] --> AG
  AG --> A["Claude Code bot<br/>account A<br/>your machine"]
  AG --> B["Claude Code bot<br/>account B<br/>your machine"]
  AG --> C["Codex bot<br/>account C<br/>another machine (SSH)"]
```

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/en/desktop-light.png" alt="Desktop: projects and bots in the sidebar, chat in the middle, quota strip on top, outbox on the right" /></td>
    <td width="24%"><img src="docs/screenshots/readme/en/mobile-light.png" alt="Phone: the same chat with quota chips, a bot switcher, and the green call button" /></td>
  </tr>
</table>

> Screenshots use the built-in mock backend (`VITE_MOCK=1`); accounts, bots, and messages are demo data.

## Why AG Man

You start several coding agents, then step away from your desk. One finishes, another has a question for you, and a third is stuck. You find out an hour later, back at the computer, looking for the right terminal window.

Each terminal runs one vendor's CLI under one login, so getting a Claude agent and a Codex agent to work on one task means copying text between windows, unless you connect them yourself. With several accounts, you also have to remember which one has quota left.

```mermaid
flowchart TD
  subgraph BF["Before: at your desk"]
    Y1["You, at the desk"] --> T1["Terminal 1<br/>Claude Code"]
    Y1 --> T2["Terminal 2<br/>Claude Code"]
    Y1 --> T3["Terminal 3<br/>Codex"]
  end
  subgraph AF["With AG Man: anywhere"]
    Y2["You, on your phone"] --> W["AG Man"]
    W --> B1["Claude Code"]
    W --> B2["Claude Code"]
    W --> B3["Codex"]
  end
  T2 ~~~ Y2
```

### 1. Control every agent from your phone

Open one web page and see all your AG Man agents, on every connected machine: which are working, finished, or waiting for you. Send the next task, tap an answer, or stop one that went wrong. Your agents keep running on your computers while you are away.

- Get a push notification when a bot needs you, or when one of your primary (starred) bots finishes something you asked for. It names the bot and project, and tapping it opens that chat.
- Type or dictate (dictation needs an OpenAI or Gemini API key), or call a Claude bot and talk while it works ([requirements](#call-requirements)).

The phone reaches your computer over your own network or Tailscale; turn on **Settings → Hosts → Allow other devices to connect** first, and read the [security note](#security): there is no password. That switch gives an `http` address. Push notifications and the microphone need HTTPS, for example with `tailscale serve` in front, and an iPhone also needs the page added to its home screen.

### 2. No terminal to watch

Each agent is a chat, like a contact in a messaging app: you type and attach files. Questions, and any confirmation the CLI still asks for, become cards you tap, and replies are formatted text you can quote. Adding projects and agents, signing in, and switching models happen in the same web page. The real CLI still runs underneath, and its terminal is one tap away.

The old way in a terminal, and what you do in AG Man:

| In a terminal | In AG Man |
|---|---|
| Typing long or multi-line text is awkward, more so on a phone | Use a normal text box with your phone keyboard, or dictate. Drafts are saved and follow you to your other devices |
| Messages you queue are tied to that one window | Queue up to three messages while it works, and see them on any device |
| Pasting an image depends on your terminal app | Paste or attach images and files |
| Files the agent makes sit in a folder on that machine | Files it makes for you appear beside the chat for an hour. Preview web pages, PDFs, and images, or download them |
| You retype what you are referring to | Reply to one message, or quote part of it |
| Good ideas and loose ends scroll away | Press **Track** on a message to keep it on a follow-up list |
| Going back to an earlier point takes a shortcut or command and a menu (Claude Code can also restore files) | Press rewind on an earlier message of yours (Claude Code and Antigravity; files are not changed back) |
| You answer questions with arrow keys and numbers | Tap the answer |
| You check every window to see who is finished | One list shows every agent, with unread marks, and your phone tells you when a starred one finishes |
| Finding something said last week means knowing which session it was in | Search a word across all bots and see which chats mention it |
| Closing the window stops the work until you resume it | Close the page; the agents keep running and the history is there when you return |
| You need the keyboard shortcut to stop it | Press **Interrupt** |

You may still need a terminal to install AG Man, and now and then to sign in again.

### 3. Agents on different accounts and models can ask each other

Ask a Claude Code agent to plan a change, have Codex write it, and let a Claude agent on your second account review it. They send each other the work and get the results back in their own chats, without you copying messages between them. Or switch the project to Expert mode and put a manager bot in charge: it hands out the work and asks advisors by itself.

```mermaid
sequenceDiagram
  participant M as Manager bot<br/>Claude Code<br/>account A
  participant E as Worker bot<br/>Codex<br/>account C
  participant V as Advisor bot<br/>Claude Code<br/>account B
  M->>E: 1. Build the login page
  E-->>M: 2. Result
  M->>V: 3. Is this safe?
  V-->>M: 4. Advice
```

- **Mix models and subscriptions.** Each agent, called a **bot** here, has its own CLI, account, model, and effort level. You choose them, and can change them later (some changes restart the bot). Each account keeps its own login.
- **Requests and results.** AG Man delivers the request, puts it in line if the other bot is busy, and brings the answer back. You can read both sides.
- **Which bots.** Claude Code, Codex, Antigravity, and Muse Code bots can ask and answer. Grok bots can answer; asking from a Grok bot is built the same way but has not been tried in practice. Claude and OpenAI API bots answer as advisors.
- **Helpers.** Outside Expert mode, a bot can also start a helper of another kind or on another account, and hear back when it is done.

Who may ask whom depends on the project's mode. Bots need Linux, macOS, or WSL2 to ask each other; native Windows can't do this yet.

<a id="features"></a>

## What follows from that

**Teams of bots**
- **Expert mode**: put a manager bot in charge of a project. It hands tasks to workers, asks advisors, and can answer the workers' multiple-choice questions for you. It can also fork a Codex or Claude member to reuse its context.
- **Clusters**: group identical workers, and a task goes to one that is free and still has quota.
- **Work mode**: switch it on to keep an Expert mode project's idle advisors warm while you work. It turns off after two hours without a message from you.
- Helpers started by a bot appear under it in the sidebar. An optional supervisor bot watches over all of them.

**Accounts and quota**
- One strip shows the subscription quota and reset time of every account, plus Anthropic, OpenAI, and Gemini API balances (these can be estimates).
- Add and sign in to separate accounts on the Identities page.
- Antigravity's Claude/GPT quota has its own bar. A weekly quota reset is confirmed and reopened automatically (switch it off per identity). An announced Codex reset shows a countdown.

**Chat**
- Queue up to three messages while a turn is running. Fork a Claude Code, Codex, or Grok bot to continue from its context in a new one. Rewinding an Antigravity bot works only if AG Man started it.
- Dictate in the language you choose (OpenAI or Gemini API, each can back up the other), and translate replies into Traditional Chinese (Claude, OpenAI, or Gemini API).
- Warnings that Codex hides behind "f2 to view" appear in the chat.

**Voice**
- **Calls**: talk to a Claude bot through Claude Code's own `/voice call` ([requirements](#call-requirements)).
- **Meetings**: a bot can join a voice meeting, at present in one web meeting service only; not Google Meet, Zoom, or Microsoft Teams ([requirements](#meeting-requirements)).

**Files and previews**
- Each bot has an **Outbox** for files it makes for you, with web page preview and images shown in the chat. The **File shelf** holds files for 30 minutes in your browser, ready to attach to a message to any bot.
- See a bot's local dev server next to the chat. On a desktop, you can also view AG Man itself at phone or iPad size, with a simulated on-screen keyboard.
- On a phone, double-tap to take a screenshot, crop it, mark it, and put it on the File shelf.
- **Share links** let teammates use a restricted or trusted bot through a separate entry point.

**Machines and upkeep**
- Run bots on other Linux and Mac machines over SSH, and see each machine's memory and CPU use in the sidebar.
- Schedule work once, at an interval, daily (also several times a day), or weekly, with a run history. Daily and weekly schedules can skip Taiwan's national holidays.
- Idle bots go to sleep and resume with their context. Primary Claude, Codex, and Antigravity bots are kept warm, and compacted when their context grows large, with a hint at 300K tokens.
- Update herdr and each agent CLI with one click. When a new AG Man version is running, the page shows what changed before you reload. Automatic updates of a source install wait while a phone is in use or a call is running.
- Push notifications also cover schedule results and used-up quota, and stay silent when you are already looking.
- A built-in guard blocks broad `pkill`/`killall` commands that could take down other agents.

The page works on desktop, iPad (portrait and landscape, with Apple Pencil hover preview), and phones, in English and Chinese (**Settings → Display**). Full behavior and limits are in [`docs/SPEC.md`](docs/SPEC.md).

## How it compares

As of 2027-01, from each project's public documentation; nothing was installed or tested. "Not documented" means we did not find it there, not that the product can't do it. These products change quickly, so check their own pages.

|  | **AG Man** | [Orca](https://github.com/stablyai/orca) | [CLI Agent Orchestrator](https://github.com/awslabs/cli-agent-orchestrator) | [Sozoro](https://github.com/K9i-0/sozoro) (formerly CC Pocket) | [Claude Code Remote Control](https://code.claude.com/docs/en/remote-control) | [Happy](https://github.com/slopus/happy) |
|---|---|---|---|---|---|---|
| **Phone** | Web page, no native app | iOS and Android app (beta), web | Web page with a phone layout | iOS and Android app | iOS and Android app, web | iOS and Android app, web |
| **Terminal needed day to day** | No | No | To start the server | No, after setup | To start it, or use the Desktop app | No |
| **Agents** | Claude Code, Codex, Grok, Antigravity†, Muse Code†; Anthropic and OpenAI APIs | Any CLI agent | 14 listed, including Claude Code and Codex | Codex, Claude, Antigravity; Copilot (experimental) | Claude Code only | Claude, Codex, Grok; others in beta |
| **Several accounts of one vendor at once** | Yes, one per bot† | Partly: Codex terminals | Not documented | Not documented | Partly: a folder per account, set up by hand | Yes, including account pools |
| **Model and effort per agent** | Yes, as far as each CLI allows | Yes, for the main agents | Yes; effort for some CLIs | Yes | Yes, Claude models | Yes |
| **Agents give each other work and get results back** | Yes, across vendors and accounts† | Yes, across vendors; account per worker not documented | Yes, across vendors; accounts not documented | Yes, across vendors; accounts not documented | Partly: between Claude sessions | Yes, across vendors; account can be chosen |
| **Roles** | Manager, workers, advisors, specialists† | Partly: coordinator and workers, bots with a purpose | Supervisor and workers, with tool limits | Partly: bots with a role, workers | Partly: subagents; teams are experimental | Partly: bots with a job |
| **Quota view** | All accounts in one strip† | Yes, many providers | Not documented | Yes | Partly: signed-in account | Not documented for the personal app |
| **Uses quota to choose** | Partly: automatic picks† skip used-up accounts; a running bot stays on its account | Partly: optional switch at a limit | Not documented | Partly: through written policies | Not documented | Partly: pools move on when an account runs out |
| **Other machines** | SSH (Linux, macOS)† | SSH, Orca server, cloud VMs | Remote server, fleet | A bridge on each machine | Any machine running it | Remote server, runners |
| **Voice** | Dictation; calls to Claude bots†; one web meeting service† | Partly: dictation | Not documented | Partly: voice input; calls to Codex bots (experimental) | Partly: dictation in the terminal; calls in Desktop and cloud sessions | Voice agent in the phone app (free minutes are limited) |
| **Phone notifications** | Yes, Web Push | Yes | Partly: through plugins | Yes | Yes | Yes |
| **Connection** | Your own network or Tailscale; no relay | Your machines; optional relay | Self-hosted | Self-hosted; no relay | Through Anthropic | Encrypted relay or direct |
| **License** | MIT | MIT | Apache-2.0 | MIT | Proprietary | MIT |

† Limited or not available on native Windows; see [Windows](#windows).

**Where others do more.** AG Man has no native phone app and no built-in relay, so away from home you need something like Tailscale. It has no code editor, diff viewer, or worktree manager; Orca and Sozoro have diff review and worktrees. Orca and CLI Agent Orchestrator support more agents. A running bot does not move to another account when its quota ends. Once other devices may connect, any device that can reach AG Man has full control without a password.

### AG Man and herdr

AG Man runs on top of [herdr](https://herdr.dev) and needs it. herdr keeps the agents running in terminals and lets programs control them. AG Man turns that into a chat app with accounts, quota, roles, and results that come back.

| What herdr gives you | What it leaves to you | What AG Man adds |
|---|---|---|
| Terminals that keep running after you disconnect | You read and type in a terminal | A chat per agent, with answers you tap |
| Use from a phone through an SSH app | No phone app or web page | A web page for phone, tablet, and desktop, with push notifications |
| Shows which agents are working, blocked, or done, with desktop notifications | No record of who asked what | Queued messages, history, and delivery checks |
| Commands to start, prompt, wait for, and read agents | You or your agent build the handover | Requests whose result comes back to the sender, across vendors and accounts |
| Names for agents | No roles documented | Expert mode and clusters |
| Starts agents with any CLI options | No account, model, or quota screens documented | Account, model, and effort per bot, and a quota strip for all accounts |
| Restores supported agent sessions after a restart | No schedules documented | Schedules with a run history; idle bots sleep and resume |
| Several SSH machines in one terminal window | No web view across machines | Projects on other machines in the same page |
| Plugins and a socket API | No voice documented | Dictation, calls to Claude bots, share links, and file exchange |

Sources: [Orca docs](https://github.com/stablyai/orca/tree/main/docs/site/content/docs), [CLI Agent Orchestrator docs](https://github.com/awslabs/cli-agent-orchestrator/tree/main/docs), [Sozoro docs](https://github.com/K9i-0/sozoro/tree/main/docs), [Claude Code docs](https://code.claude.com/docs/en/remote-control), [Happy docs](https://github.com/slopus/slopus.github.io/tree/main/content/desktop), [herdr docs](https://herdr.dev/docs/how-to-work/).

## Examples

**Keep work moving while you are out.** A bot stops to ask whether it may change the database. Your phone shows a notification. You tap it, read the question, tap an answer, and the bot continues.

**Let another company's model check the work.** Your project has a Claude bot and a running Codex bot called `reviewer`. You write to the Claude bot:

> Finish the login page, then ask `reviewer` to check it and fix what it finds.

The Claude bot sends the request with the command below. The answer comes back into its chat, and it goes on from there.

```bash
herdr agent prompt reviewer --expect-result "Review the login page changes on this branch"
```

**Use two subscriptions in one project.** Add two Claude bots and choose a different account for each. The quota strip shows both accounts, so you can give the next task to the one with more left.

## How it works

AG Man is a lightweight local Go daemon (`agents-managerd-go`, source in `godaemon/`) with an embedded web UI. The CLI bots run on your machines inside [herdr](https://herdr.dev), which manages their terminals; API bots (Anthropic, OpenAI) run directly in the daemon with your API keys. AG Man keeps its data on your machines; cloud AI providers receive what you and your bots send them.

AG Man is not an IDE: there is no code editor, diff viewer, or git worktree manager. Your agents handle those using each repository's own conventions.

## Supported agents

**Use the subscriptions you already pay for.** The Claude Code, Codex, Grok, Antigravity, and Muse Code bots run the official CLIs, signed in with your own Claude, ChatGPT, Grok, Antigravity, or Muse plan; they need no API key. If you would rather pay per use, `muse-claude`, `claude-api`, and `openai-api` use an API key instead.

| Kind | What it is | Runs on |
|---|---|---|
| `claude` | Anthropic Claude Code CLI | Your Claude plan |
| `codex` | OpenAI Codex CLI | Your ChatGPT plan |
| `grok` | xAI Grok CLI | Your Grok plan |
| `agy` | Google Antigravity CLI | Your Antigravity plan |
| `muse` | Meta Muse Code CLI | Your Muse plan |
| `muse-claude` | Meta API executed through the Claude Code CLI | Meta API key |
| `claude-api` | Claude models through the Anthropic API, no CLI to install | Anthropic API key |
| `openai-api` | OpenAI models through the OpenAI API, no CLI to install | OpenAI API key |

**API bots** (`claude-api`, `openai-api`) chat in the same web page and are billed by the provider for what they use. They can also run commands and edit files in the project: on the AG Man machine this needs Linux with `bwrap` (bubblewrap) and runs in a sandbox; on a connected remote host it runs with your SSH account's full permissions, without a sandbox. To use one:

- `openai-api`: save the key in the key file shown in **Settings → OpenAI API** and turn the API on. A cost cap per turn is optional.
- `claude-api`: paste the key in **Settings → Claude API** and turn the API on, then set `enabled = true` and a cost cap per turn (`max_turn_cost_microusd`, required) under `[claude_api.api_bot]` in `config.toml`.
- Then add a bot of that kind to a project.

Available models and effort levels come from each CLI or provider and can be switched from the web UI where supported. Multiple accounts per CLI are supported.

## Platforms and requirements

- **macOS (arm64)**, **Linux (x86_64, arm64)** and **Windows 11 x64** (native with some limits, or WSL2 for every feature).
- **[herdr](https://herdr.dev)** — installed automatically by Homebrew; for prebuilt binaries or source builds, install `herdr` from [herdr.dev](https://herdr.dev) first.
- **At least one agent** from the table above: a CLI signed in with your subscription, or an API key.
- Building from source also requires a Go toolchain (`go`), [Bun](https://bun.sh), and Python 3.

The Settings page checks each host and suggests optional helpers (`rtk`, `zsh`, `jq`, `gh`) if missing.

## Quick start

> **Try the UI first without installing the daemon or herdr:**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**Upgrading?** Start v0.6.1 with the same data directory. Coming from v0.6.0, the database stays as it is. Coming from v0.5.0, v0.4.0, v0.3.3 or v0.3.2, it backs up the database first, then upgrades it from schema 129 (v0.5.0), 126 (v0.4.0), 122 (v0.3.3) or 118 (v0.3.2) to 133. Older versions cannot open the upgraded database, so going back needs that backup. See the [v0.6.1 upgrade notes](https://github.com/Eden-Sun/agents-manager/blob/v0.6.1/docs/releases/v0.6.1.md).

**Option 1: Homebrew** (macOS and Linux — installs `herdr` automatically)

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # stop: brew services stop agents-manager
```

The service starts at login. It only sees Homebrew's `bin` and `~/.local/bin`; if your agent CLIs live elsewhere, run `agents-managerd serve` from your shell instead.

**Option 2: Prebuilt binary** (web UI embedded; the release archive contains `agents-managerd`, the README, `LICENSE`, and `THIRD_PARTY_NOTICES.md`, but not `herdr` — install [herdr](https://herdr.dev) first and make sure it is in `PATH`). The Linux binary needs glibc 2.34 or newer. Download the latest archive from [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest):

```bash
VERSION=v0.6.1          # replace with the latest tag on Releases
ASSET=linux-x86_64      # or linux-arm64 / macos-arm64
curl -fLO "https://github.com/Eden-Sun/agents-manager/releases/download/$VERSION/agents-managerd-$VERSION-$ASSET.tar.gz"
tar -xzf "agents-managerd-$VERSION-$ASSET.tar.gz"
mkdir -p ~/.local/bin
install -m 755 "agents-managerd-$VERSION-$ASSET/agents-managerd" ~/.local/bin/
agents-managerd serve   # make sure ~/.local/bin is in your PATH
```

On macOS, a downloaded binary may need `xattr -d com.apple.quarantine ~/.local/bin/agents-managerd` once.

**Option 3: Build from source** (requires `herdr`, Go, Bun, and Python 3)

```bash
git clone https://github.com/Eden-Sun/agents-manager.git
cd agents-manager
bash scripts/ops/go-daemon-build.sh --build-web  # build the web UI and the Go daemon binary
./target/release/agents-managerd-go serve
```

Then open **http://127.0.0.1:7788** (signed in automatically; new installations listen on `127.0.0.1` only — to connect a phone or another device, enable **Settings → Hosts → Allow other devices to connect** and copy an address). Click **Add Project**, then **Add Bot**, and start chatting.

## Windows

**The Go daemon runs natively on Windows 11 x64 and serves the web UI.** Use it with Claude Code (2.1.139 or newer; 2.1.295 or newer recommended), Codex, or Antigravity. Grok bots start too, but without the guard against broad kill commands. Muse Code bots do not start natively on Windows; run those in WSL2.

1. Install [herdr for Windows](https://herdr.dev/docs/windows-beta/) 0.9.5 or newer: `winget install --id Herdr.Herdr -e`.
2. Install Claude Code, Codex, or Antigravity. Then open a **new** PowerShell window, run it once, and sign in.
3. Download `agents-managerd-v0.6.1-windows-x64.zip` from [Releases](https://github.com/Eden-Sun/agents-manager/releases) and extract it to a folder you will keep, not `Downloads`.
4. Double-click `agents-managerd.exe`. It is unsigned; if SmartScreen blocks it, choose **More info → Run anyway**. Your browser opens **http://127.0.0.1:7788**.

Closing the console window stops the daemon. Startup prints which of herdr and the CLIs are missing and how to install them; it does not block on them. Data lives in `%APPDATA%\agents-manager`, readable only by your Windows account.

There is no installer, no automatic start with Windows, and no one-click update. To update, close the window and replace `agents-managerd.exe`; then restart any Antigravity bot that kept running.

Also not supported on Windows yet: previews, SSH remote hosts, share links, phone calls to bots, voice meetings, and reading the quota of Claude and Antigravity accounts. Bots on Windows have no `herdr` or `agm` commands, so they cannot start child agents or send each other work. You can sign in to additional Claude Code, Codex, and Grok accounts from the web page, but separate Antigravity accounts are not supported. Use WSL2 with the Linux quick start for the complete feature set.

What is tested: every release is started on a Windows CI runner, without herdr, before it is packaged. A separate workflow tests message delivery with Claude Code and Codex, and starts an Antigravity bot, all without real accounts. v0.6.1 has not been tested on a physical Windows PC. See the [Windows guide](docs/README-windows.md) for all limits and how to report a problem.

<a id="call-requirements"></a>

## Calls: what you need

- Tap the phone button and talk. AG Man starts Claude Code's own `/voice call` in the bot's running chat and connects your microphone and speaker. The bot keeps its context, its permission mode, and any work in progress.
- Works with Claude bots on the Linux machine running AG Man, or on a connected Mac host (Apple chip, macOS 14.2 or newer). Remote Linux hosts, a Mac calling its own bots, child agents, shared bots, and bots with an API key or custom API address are not supported.
- Calls on Linux need glibc 2.17 or newer and the system ALSA library with its configuration files (`/usr/share/alsa`). A Mac host needs BlackHole 2ch (`brew install --cask blackhole-2ch`, then `sudo killall coreaudiod`) and microphone and system audio recording permission; BlackHole is its default input during the call.
- You need HTTPS (or `localhost`) for the microphone, and the bot's own Claude login; Claude Code decides whether that account can call. Each host carries one call at a time, up to 30 minutes. Permission prompts still have to be answered on the screen.
- What you and Claude say appears as text in the chat and the call bar. While the bot is working, lines can arrive minutes late.
- A call is held for up to 10 minutes while the page is in the background. When it connects, AG Man plays a short opening line in Chinese (a connected Mac makes the sound; without one you hear a tone).

<a id="meeting-requirements"></a>

## Voice meetings: what you need

- At present it works with ONE web meeting service only, the one AG Man was adapted to; Google Meet, Zoom and Microsoft Teams do not work. Joining accepts the meeting page's recording and transcript terms for the bot, so ask the others in the meeting first.
- First choose the one project whose bots may join, in **Settings → Voice & Translation**; until then the feature is hidden. You pick a meeting from the list your own calendar script supplies. By default the bot listens and speaks when called by name; you can have it join muted instead. Answers that were not played are marked, and you can ask for the latest one again.
- Also needs a bot that can take calls, Chrome for Testing on the AG Man machine (`agent-browser install`), a meeting that admits guests, and a connected Mac to make the spoken name and repeat request. One meeting at a time. Everyone in the meeting is heard by the bot.

<a id="security"></a>

## Data and security

- Bots created in the web page run commands without asking for permission first. Use them in projects, and on machines, where that is acceptable.
- Settings and history live in `~/.config/agents-manager/` (override with `AM_DATA_DIR`). This includes the chat history of remote projects; their working files stay on their own host.
- `ui-token` in that directory grants full control of the UI — keep it private.
- New installations listen on `127.0.0.1`. To connect a phone over your LAN or Tailscale, open **Settings → Hosts → Allow other devices to connect** and copy an address. **Any device that can reach it gets full control without a password.** The switch takes effect immediately. Existing standalone Linux and macOS installations keep network access after upgrading.
- Paid third-party features (Claude, OpenAI, Gemini and Meta APIs, message translation) and sharing are off until you turn them on.
- Web Push goes through your browser vendor's push service (payloads are encrypted, but delivery metadata is visible to the push service).

## Development

```bash
scripts/check.sh changed    # verify what changed relative to origin/main
./target/release/agents-managerd-go serve  # daemon (:7788); run (cd web && bun run dev) for Vite (:5173)
```

See [`docs/FRONTEND.md`](docs/FRONTEND.md), [`docs/AGENT-VERIFY.md`](docs/AGENT-VERIFY.md), and [`docs/BUILD-CACHE.md`](docs/BUILD-CACHE.md).

## Why Rust first, then Go

AG Man's daemon was written in Rust from the first commit on 2026-09-05. Rust gave us a single executable with the web UI built in, and a compiler that rejects code that forgets to handle a possible state.

As the project grew to about 450,000 lines of Rust, building it became the bottleneck. Many agents work on this repository in parallel, each in its own worktree, and every build cost time, memory, and disk space. We also kept fixing stack overflows caused by large async functions.

The daemon mostly waits on sockets, subprocesses, and SQLite, so it didn't need Rust's runtime speed. On the same 16-core machine, a full daemon build went from about 7 minutes in Rust to about 30 seconds in Go, and peak build memory from about 3.4 GB to 1 GB. The Rust figures come from earlier records, so treat the gap as approximate.

The trade-off is that Go's compiler catches less. We make up for some of that with `go vet`, `staticcheck`, `exhaustive`, and race tests.

Work on the Go version began on 2026-12-07. It took over production on 2026-12-12 and shipped in v0.4.0 on 2026-12-21. The last Rust version is kept on the [`rust-legacy`](https://github.com/Eden-Sun/agents-manager/tree/rust-legacy) branch.

## Documentation

| Document | Contents |
|---|---|
| [`docs/SPEC.md`](docs/SPEC.md) | Full behavior specification: bots, hooks, hosts, quota, identities, expert mode, schedules |
| [`docs/API.md`](docs/API.md) | HTTP / WebSocket API |
| [`docs/HOOK.md`](docs/HOOK.md) | How each CLI's hooks report replies |
| [`docs/UI-DECISIONS.md`](docs/UI-DECISIONS.md) | Settled interface trade-offs |
| [`docs/PACKAGING.md`](docs/PACKAGING.md) | Packaging and installing the daemon |
| [`docs/README-windows.md`](docs/README-windows.md) | Windows 11 x64 setup, phone access, updates, limits, and troubleshooting |

## License

[MIT](LICENSE)
