# Agents Manager on Windows 11 x64

This is a **native preview**: `agents-managerd.exe serve` starts on Windows, stores its data in `%APPDATA%\agents-manager` and serves the web UI. Releases are built and packaged on a GitHub Actions Windows runner without running the Windows tests. Those run only in manual workflow runs. Physical Windows machines have yet to be verified.

## Install

1. Install herdr 0.9.5 or newer. Starting bots, chat and terminals all need it. Windows herdr is a beta that uses ConPTY and a named pipe.

   ```powershell
   winget install --id Herdr.Herdr -e
   ```

   `Herdr.HerdrCore` is a different product. The [herdr Windows guide](https://herdr.dev/docs/windows-beta/) lists other ways to install it.
2. Install and sign in to at least one agent CLI.

   | CLI | Command |
   |---|---|
   | Claude Code | `winget install --id Anthropic.ClaudeCode -e` |
   | Codex | `winget install --id OpenAI.Codex -e` |
   | Antigravity (`agy`) | `winget install --id Google.AntigravityCLI -e` |
   | Grok | `winget install --id xAI.GrokBuild -e` |

3. Download `agents-manager-<version>-windows-x64.zip` from a Windows pre-release in [Releases](https://github.com/Eden-Sun/agents-manager/releases) and extract it. A manual [Windows Preview run](https://github.com/Eden-Sun/agents-manager/actions/workflows/windows-preview.yml) has the same zip as an artifact.
4. Double-click `agents-managerd.exe` in the extracted directory. The executable is unsigned, so SmartScreen may block the first start: choose **More info → Run anyway**（其他資訊 → 仍要執行）.

A console window opens and, once the daemon is ready, your default browser opens <http://127.0.0.1:7788>. **Closing the console window stops Agents Manager.** Double-clicking again while it runs only opens the page. If it cannot start, the window shows the error until you press Enter.

To start it from PowerShell instead, open a **new** window after installing herdr and the CLIs, so that it sees the updated PATH. This does not open a browser; Ctrl-C stops the daemon.

```powershell
.\agents-managerd.exe serve
```

Run the daemon and herdr with the same privileges: an elevated herdr server only accepts elevated clients.

## Startup check

`serve` prints what it found and starts either way.

- herdr missing, older than 0.9.5 or unreachable: the web UI opens, but the main features do not work. After installing herdr, press **Check again** in the web UI; there is no need to restart.
- An agent CLI missing: bots of that kind cannot start.

**Settings → Setup** in the web UI shows the same list with commands to copy. Agents Manager does not run installers on Windows.

## Switching the default CLI account

This guidance comes from source review only. No Windows runtime test was performed for this review.

**Claude.** When a bot using the default account is idle, run `cswap switch`. With file-backed credentials, claude-swap 1.3.0 expects Claude Code to pick up the new account on the next message without a restart. When `~/.claude.json` is readable, cswap replaces only `oauthAccount`, preserving workspace trust and onboarding settings. The bot keeps its separate hook settings. Session continuity, single delivery and Stop replies remain unverified here. The sidebar shows the configured identity (such as `cc0`) even when the underlying account changes. [cswap switch implementation](https://github.com/realiti4/claude-swap/blob/d1c56c946ee338d87e5f5aca9111b78fbd762f09/src/claude_swap/switcher.py#L8595-L8620)

**Antigravity.** Stop the bot, switch the default account under the same Windows user, then start the bot again. The Python switcher updates the token file and active email, so the new account takes effect only if agy reads that file. The Go switcher also updates Windows Credential Manager by default. Neither implementation establishes which account a restarted bot actually uses with Google. [Python switch implementation](https://github.com/pr656d/agy-swap/blob/7b3a66dc84c81af75c875343ba89cf77b29dfe9c/agyswap/switcher.py#L406-L435) · [Go credential handling](https://github.com/aklkbqx/agy-swap/blob/70cb6e761d36ff6df83c4a8a75d5d0790143d3e5/internal/app/credentials.go)

## Data and permissions

`%APPDATA%\agents-manager` is created so that only your Windows account can open it. If the directory already exists and other accounts can reach it, `serve` refuses to start and prints an `icacls` command instead of changing the directory itself. `ui-token` in that directory grants full control of the UI.

## Not supported on Windows yet

The web UI shows "Not supported on Windows yet" for these, and the API answers `unsupported_on_windows`.

- Web previews, SSH remote hosts and external Cargo.
- One-click updates of Agents Manager, herdr and the CLIs. Update them with winget or by replacing the zip.
- Shared folders, the tool sandbox of API bots, and trusted transcript promotion.
- The `herdr`, `agm` and `cargo` wrappers that bots get on Linux and macOS. Bots cannot open managed child agents.
- Quota display for Claude and Codex accounts.
- The Claude status line and the Grok and Antigravity hooks. Replies of those bots are read from the terminal.
- Claude hooks when the path of `agents-managerd.exe` or of `%APPDATA%` contains a space and Git for Windows is not installed. Replies are then read from the terminal.
- Windows Service, installer, automatic start and code signing.

[WSL2](https://learn.microsoft.com/windows/wsl/install) has the complete feature set: follow the [Linux quick start](https://github.com/Eden-Sun/agents-manager#quick-start) there, with Linux herdr and the CLIs installed inside WSL2, and open `http://localhost:7788` from your Windows browser. It uses its own data directory. Do not run both daemons on port 7788 at once.

## Report a problem

File a [GitHub issue](https://github.com/Eden-Sun/agents-manager/issues) with the zip name, Windows version and build, `herdr --version`, the startup check and the error output. Remove credentials from any logs you attach.
