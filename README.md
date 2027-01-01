# AG Man (agents-manager)

English | [繁體中文](README.zh-TW.md) | [简体中文](README.zh-CN.md) | [日本語](README.ja.md)

**Every coding agent, in one chat app — Claude Code, Codex, Grok, Antigravity, Meta Muse Code, and API advisors, all in a single web page you open from your desk, iPad, or phone.**

No terminal tabs to juggle: each agent is a chat thread that works like a messaging app — send a message, get a reply, tap a confirmation card, quote a passage, or dictate instead of typing. You can even call a Claude bot and talk to it while it works. Every bot shows whether it is working, done, or waiting on you, and a push notification reaches your phone when one needs input. Bots can also coordinate with each other, handing tasks to teammates so work keeps moving.

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/en/desktop-light.png" alt="Desktop: projects and bots in the sidebar, chat in the middle, quota strip on top, outbox on the right" /></td>
    <td width="24%"><img src="docs/screenshots/readme/en/mobile-light.png" alt="Phone: the same chat with quota chips, a bot switcher, and the green call button" /></td>
  </tr>
</table>

> Screenshots use the built-in mock backend (`VITE_MOCK=1`); accounts, bots, and messages are demo data.

## How it works

AG Man is a lightweight local Go daemon (`agents-managerd-go`, source in `godaemon/`) with an embedded web UI. You chat with each agent like a contact in a messaging app — message threads, clickable confirmation and choice cards, quote-replies, voice-to-text input, and push notifications when a bot finishes or needs you. Claude Code, Codex, Grok, Antigravity, and Meta Muse Code run as CLI bots on your machines; API advisors (Anthropic, OpenAI) run directly in the daemon with your API keys. AG Man keeps its data on your machines; cloud AI providers receive what you and your bots send them.

AG Man is not an IDE: there is no code editor, diff viewer, or git worktree manager. Your agents handle those using each repository's own conventions.

## Supported agents

| Kind | What it is |
|---|---|
| `claude` | Anthropic Claude Code CLI |
| `codex` | OpenAI Codex CLI |
| `grok` | xAI Grok CLI |
| `agy` | Google Antigravity CLI |
| `muse` | Meta Muse Code CLI |
| `muse-claude` | Meta API executed through the Claude Code CLI |
| `claude-api` | Anthropic API directly (no CLI; advisor role) |
| `openai-api` | OpenAI API directly (no CLI; advisor role) |

CLI bots run commands and edit files. API bots answer questions and give second opinions; a per-turn cost ceiling is required for Claude API bots and optional for OpenAI ones. Available models and effort levels come from each CLI or provider and can be switched from the web UI where supported. Multiple accounts per CLI are supported.

## Features

**Call a Claude bot from your phone or browser**
- Tap the phone button and talk. AG Man starts Claude Code's own `/voice call` in the bot's running chat and connects your microphone and speaker. The bot keeps its context, its permission mode, and any work in progress.
- Works with Claude bots on the Linux machine running AG Man, or on a connected Mac host (Apple chip, macOS 14.2 or newer). Remote Linux hosts, a Mac calling its own bots, child agents, shared bots, and bots with an API key or custom API address are not supported.
- Calls on Linux need glibc 2.17 or newer and the system ALSA library with its configuration files (`/usr/share/alsa`). A Mac host needs BlackHole 2ch (`brew install --cask blackhole-2ch`, then `sudo killall coreaudiod`) and microphone and system audio recording permission; BlackHole is its default input during the call.
- You need HTTPS (or `localhost`) for the microphone, and the bot's own Claude login; Claude Code decides whether that account can call. Each host carries one call at a time, up to 30 minutes. Permission prompts still have to be answered on the screen.
- What you and Claude say appears as text in the chat and the call bar. While the bot is working, lines can arrive minutes late.
- A call is held for up to 10 minutes while the page is in the background. When it connects, AG Man plays a short opening line in Chinese (a connected Mac makes the sound; without one you hear a tone).

**Let a bot join a voice meeting**
- At present it works with ONE web meeting service only, the one AG Man was adapted to; Google Meet, Zoom and Microsoft Teams do not work. Joining accepts the meeting page's recording and transcript terms for the bot, so ask the others in the meeting first.
- First choose the one project whose bots may join, in **Settings → Voice & Translation**; until then the feature is hidden. You pick a meeting from the list your own calendar script supplies. By default the bot listens and speaks when called by name; you can have it join muted instead. Answers that were not played are marked, and you can ask for the latest one again.
- Also needs a bot that can take calls, Chrome for Testing on the AG Man machine (`agent-browser install`), a meeting that admits guests, and a connected Mac to make the spoken name and repeat request. One meeting at a time. Everyone in the meeting is heard by the bot.

**Chat with agents like a messaging app**
- Every CLI session becomes a chat grouped by project, with clear status (working, done, or waiting on you).
- Queue up to three follow-up messages while a turn is running; confirmations and multiple-choice questions turn into clickable cards.
- Interrupt, rewind, fork a bot to continue its context, or switch to the raw terminal tab anytime.
- Quote a passage from any reply into your next message. Rewind also works on AG Man–launched Antigravity (agy) bots, restoring the chat only and leaving files untouched.
- Dictate messages with voice-to-text (OpenAI or Gemini API, each can back up the other) in the language you choose, and translate replies with the Claude, OpenAI, or Gemini API.
- Warnings that Codex hides behind "f2 to view" appear in the chat.

**Stay in the loop from anywhere**
- Responsive UI for desktop, iPad (portrait/landscape, with Apple Pencil hover preview), and phones over LAN or Tailscale.
- On a phone, a one-row input card leaves more room for the chat. Double-tap to take a screenshot, crop it, mark it, and drop it on the File shelf.
- Web Push notifications for finished turns, prompts waiting on you, schedule results, and used-up quota — automatically silenced when you are already looking.
- Push notifications name the bot and project, and tapping one opens that bot.
- When a new version is running, the page shows what changed before you reload. Automatic updates of a source install wait while a phone is in use or a call is running.

**Let bots work as a team**
- **Team roles (Expert mode)**: put a manager bot in charge of a project to dispatch tasks to workers and consult advisors.
- Managers can answer multiple-choice prompts on behalf of project executors, so work keeps moving without waiting for you. They can also fork a Codex or Claude member to reuse its context.
- **Clusters**: group identical workers so tasks automatically go to whichever one is free.
- **Work mode**: switch it on for an Expert mode project to keep its idle advisors warm while you work; it turns off after two hours without a message from you.
- **Child agents & supervisor**: child agents appear nested under their parent with completion alerts; an optional supervisor bot patrols the fleet.
- Managers see their active workers above the composer; experts see the work they dispatched to executors.

**Accounts, quota, and balances**
- Live subscription quota, reset timers, and Anthropic, OpenAI, and Gemini API balances across every account — all in one top strip and one unified balance modal. API balances can be estimates.
- Add and log in to isolated accounts from the Identities page.
- Antigravity's Claude/GPT quota shows as its own bar. A weekly quota reset is confirmed and reopened automatically (switch it off per identity). An announced Codex reset shows a countdown.

**Automate and keep machines healthy**
- Project schedules (one-off, interval, daily, weekly, multi-slot) with a run history; daily and weekly ones can skip Taiwan's national holidays.
- One-click updates for herdr and each agent CLI.
- Idle bots sleep automatically and resume with context; host memory and CPU usage are always visible in the sidebar.
- Primary Claude, Codex, and Antigravity bots are kept warm and compacted when their context grows large, with a hint at 300K tokens.
- A built-in guard blocks broad `pkill`/`killall` commands that could take down other agents.

**Workspace extras**
- Dev server preview next to the chat. On a desktop, you can also view AG Man itself at phone or iPad size, with a simulated on-screen keyboard.
- Cross-bot **File shelf** and per-bot **Outbox** with one-click HTML page preview and inline generated images.
- **Share links** to expose a restricted or trusted bot to teammates through a separate entry point.

English and Chinese UI included (switches in Settings → Display). Full behavior and limits are in [`docs/SPEC.md`](docs/SPEC.md).

## Platforms and requirements

- **macOS (arm64)**, **Linux (x86_64, arm64)** and **Windows 11 x64** (native with some limits, or WSL2 for every feature).
- **[herdr](https://herdr.dev)** — installed automatically by Homebrew; for prebuilt binaries or source builds, install `herdr` from [herdr.dev](https://herdr.dev) first.
- **At least one agent CLI or API key** from the table above.
- Building from source also requires a Go toolchain (`go`), [Bun](https://bun.sh), and Python 3.

The Settings page checks each host and suggests optional helpers (`rtk`, `zsh`, `jq`, `gh`) if missing.

## Quick start

> **Try the UI first without installing the daemon or herdr:**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**Upgrading from v0.5.0, v0.4.0, v0.3.3 or v0.3.2?** Start v0.6.0 with the same data directory. It backs up the database first, then upgrades it from schema 129 (v0.5.0), 126 (v0.4.0), 122 (v0.3.3) or 118 (v0.3.2) to 133. Older versions cannot open the upgraded database, so going back needs that backup. See the [v0.6.0 upgrade notes](https://github.com/Eden-Sun/agents-manager/blob/v0.6.0/docs/releases/v0.6.0.md).

**Option 1: Homebrew** (macOS and Linux — installs `herdr` automatically)

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # stop: brew services stop agents-manager
```

The service starts at login. It only sees Homebrew's `bin` and `~/.local/bin`; if your agent CLIs live elsewhere, run `agents-managerd serve` from your shell instead.

**Option 2: Prebuilt binary** (web UI embedded; the release archive contains `agents-managerd`, the README, `LICENSE`, and `THIRD_PARTY_NOTICES.md`, but not `herdr` — install [herdr](https://herdr.dev) first and make sure it is in `PATH`). The Linux binary needs glibc 2.34 or newer. Download the latest archive from [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest):

```bash
VERSION=v0.6.0          # replace with the latest tag on Releases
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

**The Go daemon runs natively on Windows 11 x64 and serves the web UI.** The v0.6.0 zip contains an unsigned executable. CI smoke-tests it before packaging. Testing on physical Windows machines is limited.

1. Install [herdr for Windows](https://herdr.dev/docs/windows-beta/) 0.9.5 or newer with `winget install --id Herdr.Herdr -e`, plus at least one agent CLI.
2. Download `agents-managerd-v0.6.0-windows-x64.zip` from [Releases](https://github.com/Eden-Sun/agents-manager/releases) and extract it.
3. Double-click `agents-managerd.exe` (if SmartScreen blocks it: **More info → Run anyway**). Your browser opens **http://127.0.0.1:7788**; closing the console window stops the daemon. Startup prints which of herdr and the CLIs are missing and how to install them; it does not block on them. Data lives in `%APPDATA%\agents-manager`, readable only by your Windows account.

Previews, SSH remote hosts, one-click updates, shared folders, managed child agents, phone calls to bots and voice meetings are not supported on Windows yet. Use WSL2 with the Linux quick start for the complete feature set. See the [Windows guide](docs/README-windows.md) for all limits and how to report a problem.

## Data and security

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
