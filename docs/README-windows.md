# Agents Manager on Windows 11 x64

v0.3.0 is the **first stable release that includes Windows**: `agents-managerd.exe` runs natively, stores its data in `%APPDATA%\agents-manager` and serves the web UI. The executable is unsigned. Releases are built and packaged on a GitHub Actions Windows runner without running the Windows tests, which run only in manual workflow runs. Verification on physical Windows machines is limited.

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

3. Open a **new** PowerShell window so it picks up the updated `PATH`, verify `herdr`, and sign in to each CLI you installed once before starting Agents Manager:

   ```powershell
   herdr --version      # must be 0.9.5 or newer
   claude --version     # then run `claude` once to finish sign-in (or `codex` / `agy` / `grok`)
   ```

4. Download `agents-managerd-<version>-windows-x64.zip` from [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) and extract it to a permanent folder (for example `C:\Tools\agents-manager`, not inside `Downloads` where it may be cleaned up). The `.sha256` file next to it has the checksum.
5. Double-click `agents-managerd.exe` in the extracted directory. The executable is unsigned, so SmartScreen may block the first start: choose **More info → Run anyway**（其他資訊 → 仍要執行）.

A console window opens and, once the daemon is ready, your default browser opens <http://127.0.0.1:7788>. **Closing the console window stops Agents Manager.** Double-clicking again while it runs only opens the page. If it cannot start, the window shows the error until you press Enter.

To start it from PowerShell instead, open a **new** window after installing herdr and the CLIs, so that it sees the updated PATH. This does not open a browser; Ctrl-C stops the daemon.

```powershell
.\agents-managerd.exe serve
```

Run the daemon and herdr with the same privileges: an elevated herdr server only accepts elevated clients.

## First project and bot

1. Open <http://127.0.0.1:7788> (signed in automatically on this computer).
2. If the Setup banner reports a missing `herdr` or CLI, install it with the command shown, open a new terminal to verify it is in `PATH`, and press **Check again** in the web UI.
3. Click **Add Project** and enter a Windows folder path (for example `C:\Users\<you>\code\my-repo`).
4. Click **Add Bot**, pick the installed CLI kind (`claude`, `codex`, `agy`, or `grok`), and send your first message.

## Connect from your phone or another device

Only this computer (`127.0.0.1`) can open the page by default.

1. Open **Environment Settings → Hosts → Allow other devices to connect** and turn it on. The switch takes effect immediately.
2. When Windows Defender Firewall prompts, allow access on **Private networks** (avoid Public networks).
3. Copy one of the LAN or Tailscale addresses shown in that panel and open it on your phone.

**Every device that can reach it gets full control without a password.** Use this only on a network you trust (such as home Wi-Fi or Tailscale).

## Updating on Windows

One-click updates are not supported on Windows yet. To update manually:

1. Close the running `agents-managerd.exe` console window (or press Ctrl-C if started from PowerShell).
2. Download the new `agents-managerd-<version>-windows-x64.zip` from [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) and extract it over the old folder. Your settings and history stay in `%APPDATA%\agents-manager` and are preserved.
3. Update `herdr` and your agent CLIs with winget:

   ```powershell
   winget upgrade Herdr.Herdr
   ```

4. Double-click `agents-managerd.exe` again to restart.

## Startup check

`serve` prints what it found and starts either way.

- herdr missing, older than 0.9.5 or unreachable: the web UI opens, but the main features do not work. After installing herdr, press **Check again** in the web UI; there is no need to restart.
- An agent CLI missing: bots of that kind cannot start.

**Settings → Setup** in the web UI shows the same list with commands to copy. Agents Manager does not run installers on Windows.

## Switching the default CLI account

For a Claude bot using the default account, wait until it is idle, then run `cswap switch`. With claude-swap 1.3.0 and Claude Code 2.1.334, the next message used the new account in the same conversation. Each prompt was sent once, Stop hooks still delivered replies, and a new bot opened without a trust or onboarding prompt. The sidebar identity label stays the same when the underlying account changes. [Windows test with synthetic credentials](https://github.com/Eden-Sun/agents-manager/actions/runs/46851892140)

**Antigravity.** Neither switcher was tested end to end with a Google login. Stop the bot, switch the default account under the same Windows user, then start the bot again. The Python switcher updates the token file and active email, so the new account takes effect only if agy reads that file. The Go switcher also updates Windows Credential Manager by default. Neither implementation establishes which account a restarted bot actually uses with Google. [Python switch implementation](https://github.com/pr656d/agy-swap/blob/7b3a66dc84c81af75c875343ba89cf77b29dfe9c/agyswap/switcher.py#L406-L435) · [Go credential handling](https://github.com/aklkbqx/agy-swap/blob/70cb6e761d36ff6df83c4a8a75d5d0790143d3e5/internal/app/credentials.go)

## Data and permissions

`%APPDATA%\agents-manager` is created so that only your Windows account can open it. If the directory already exists and other accounts can reach it, `serve` refuses to start and prints an `icacls` command instead of changing the directory itself. `ui-token` in that directory grants full control of the UI.

## Not supported on Windows yet

The web UI shows "Not supported on Windows yet" for these, and the API answers `unsupported_on_windows`.

- Web previews, SSH remote hosts and external Cargo.
- One-click updates of Agents Manager, herdr and the CLIs. Update them with winget or by replacing the zip.
- Shared folders, the tool sandbox of API bots, and trusted transcript promotion.
- The `herdr`, `agm` and `cargo` wrappers that bots get on Linux and macOS. Bots cannot open managed child agents.
- Quota display for Claude and Antigravity accounts. Codex quota is implemented but has not been verified with a real account on Windows.
- The Claude status line and the Grok and Antigravity hooks. Replies of those bots are read from the terminal.
- Claude hooks when the path of `agents-managerd.exe` or of `%APPDATA%` contains a space and Git for Windows is not installed. Replies are then read from the terminal.
- Windows Service, installer, automatic start and code signing.

[WSL2](https://learn.microsoft.com/windows/wsl/install) has the complete feature set: follow the [Linux quick start](https://github.com/Eden-Sun/agents-manager#quick-start) there, with Linux herdr and the CLIs installed inside WSL2, and open `http://localhost:7788` from your Windows browser. It uses its own data directory. Do not run both daemons on port 7788 at once.

## Troubleshooting

- **SmartScreen blocks `agents-managerd.exe`**: Click **More info → Run anyway**（其他資訊 → 仍要執行）. The binary is currently unsigned.
- **`herdr` or a CLI shows as missing right after `winget install`**: Windows updates `PATH` only for newly opened processes. Close and restart `agents-managerd.exe` (or open a new PowerShell window) and click **Check again** in the web UI.
- **`herdr` is installed but unreachable**: Make sure `agents-managerd.exe` and `herdr` run at the same privilege level (both standard user or both Administrator).
- **Port 7788 is already in use**: Check whether another `agents-managerd.exe` window or a WSL2 daemon is already listening on 7788; stop one of them before starting again.
- **Refuses to start with a `%APPDATA%\agents-manager` permission error**: Run the `icacls` command printed in the console window so only your Windows account can access the data directory.

## Report a problem

File a [GitHub issue](https://github.com/Eden-Sun/agents-manager/issues) with the zip name, Windows version and build, `herdr --version`, the startup check and the error output. Remove credentials from any logs you attach.
