# Agents Manager on Windows 11 x64

`agents-managerd.exe` is the Go daemon built natively for Windows. It stores its data in `%APPDATA%\agents-manager`, serves the web UI on `127.0.0.1:7788` and talks to herdr over a named pipe. The executable is unsigned. Nearly all testing happens on GitHub-hosted Windows runners, not on a physical PC: see [What has not been tried](#what-has-not-been-tried). The `windows-preview` workflow builds the daemon there, runs the Windows tests and the herdr tests with a real herdr, and starts Claude Code, Codex and Antigravity bots without real accounts. An upgrade from v0.6.0 and the first page load were also tried on such a runner.

**Where to get the Windows build.** Download `agents-managerd-v0.6.1-windows-x64.zip` from [Releases](https://github.com/Eden-Sun/agents-manager/releases). It contains `agents-managerd.exe`, this guide, `LICENSE` and `THIRD_PARTY_NOTICES.md`. The release workflow smoke-tests `serve` without herdr before packaging.

## Install

1. Install herdr 0.9.5 or newer. Starting bots, chat and terminals all need it. Windows herdr uses ConPTY and a named pipe.

   ```powershell
   winget install --id Herdr.Herdr -e
   ```

   `Herdr.HerdrCore` is a different product. The [herdr Windows guide](https://herdr.dev/docs/windows-beta/) lists other ways to install it.
2. Install and sign in to at least one agent CLI.

   | CLI | Command |
   |---|---|
   | Claude Code (2.1.139 or newer; 2.1.295 or newer recommended) | `winget install --id Anthropic.ClaudeCode -e` |
   | Codex | `winget install --id OpenAI.Codex -e` |
   | Antigravity (`agy`) | `winget install --id Google.AntigravityCLI -e` |
   | Grok | `winget install --id xAI.GrokBuild -e` |

3. Open a **new** PowerShell window so it picks up the updated `PATH`, verify `herdr`, and sign in to each CLI you installed once before starting Agents Manager:

   ```powershell
   herdr --version      # must be 0.9.5 or newer
   claude --version     # then run `claude` once to finish sign-in (or `codex` / `agy` / `grok`)
   ```

4. Extract the release zip to a permanent folder (for example `C:\Tools\agents-manager`, not inside `Downloads` where it may be cleaned up).
5. Double-click `agents-managerd.exe`. The executable is unsigned, so SmartScreen may block the first start: choose **More info → Run anyway**（其他資訊 → 仍要執行）.

A console window opens and, once the daemon is ready, your default browser opens <http://127.0.0.1:7788> (or the port in `[server] listen` of `config.toml`). The window prints the address and that **closing the console window stops Agents Manager**. A double-click is the same as `serve`.

- If an Agents Manager daemon is already running on that port, the double-click only opens the browser and exits.
- If another program uses the port, or the daemon cannot start, the window shows the error and waits for Enter.
- Set `AM_NO_BROWSER` to any value to skip opening the browser.

To start it from PowerShell instead, open a **new** window after installing herdr and the CLIs. This does not open a browser; Ctrl-C stops the daemon.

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

1. Open **Settings → Hosts → Allow other devices to connect** and turn it on. The switch takes effect immediately.
2. When Windows Defender Firewall prompts, allow access on **Private networks** (avoid Public networks).
3. Copy one of the LAN or Tailscale addresses shown in that panel and open it on your phone.

**Every device that can reach it gets full control without a password.** Use this only on a network you trust (such as home Wi-Fi or Tailscale).

## Updating on Windows

**Upgrading from v0.6.0?** Follow the steps below. The database stays at schema 133. Restart your Claude and Antigravity bots afterwards: running bots keep the hooks they were started with.

**Upgrading from v0.5.0, v0.4.0, v0.3.3 or v0.3.2?** Follow the same steps. On first startup the daemon backs up the database before upgrading it from schema 129 (v0.5.0), 126 (v0.4.0), 122 (v0.3.3) or 118 (v0.3.2) to 133. Older versions cannot open the upgraded database, so keep the backup and the old executable to go back. See the [v0.6.1 upgrade notes](https://github.com/Eden-Sun/agents-manager/blob/v0.6.1/docs/releases/v0.6.1.md).

One-click updates of Agents Manager, herdr and the agent CLIs are not supported on Windows. To update manually:

1. Stop the old version first: close the running `agents-managerd.exe` console window (or press Ctrl-C if started from PowerShell). If you double-click the new version while the old one runs, it only says "already running" and opens the old one.
2. Replace `agents-managerd.exe` with the new build. Your settings and history stay in `%APPDATA%\agents-manager`.
3. Update `herdr` and your agent CLIs with winget:

   ```powershell
   winget upgrade Herdr.Herdr
   ```

4. Double-click `agents-managerd.exe` again to restart.
5. Restart any Antigravity bot that kept running. Do the same after moving the executable to another folder: a running bot still calls the program at its old path.

## Startup check and herdr

`serve` prints a startup check and starts either way. It lists herdr (found on `PATH`, version 0.9.5 or newer, named pipe reachable) and each agent CLI (`.exe`, `.cmd` or `.bat` on `PATH`), with a winget command for every missing one.

- herdr missing, older than 0.9.5 or unreachable: the web UI opens, but the main features do not work. The daemon keeps retrying the connection.
- An agent CLI missing: bots of that kind cannot start.
- The daemon re-reads the system and user `Path` from the registry on every check, so a tool installed after the daemon started is found without restarting it. After installing, press **Check again** in the web UI.
- When herdr is installed but not reachable, the daemon starts the local herdr server and reconnects, both at startup and on **Check again**. This covers named herdr sessions, including `agents-manager`, the one Agents Manager uses by default; it does not start herdr's own `default` session or a herdr older than 0.9.5. Apart from those two moments, Agents Manager never restarts a stopped herdr server.
- The local herdr connection uses the named pipe of that session. `HERDR_SOCKET_PATH` (for example `\\.\pipe\<name>`) selects another pipe only when `config.toml` has `herdr_session = "default"` under `[server]`.

**Settings → Setup** in the web UI shows the same list with commands to copy. Agents Manager does not run installers on Windows.

## Switching the default CLI account

For a Claude bot using the default account, wait until it is idle, then run `cswap switch`. With claude-swap 1.3.0 and Claude Code 2.1.334, the next message used the new account in the same conversation. Each prompt was sent once, Stop hooks still delivered replies, and a new bot opened without a trust or onboarding prompt. The sidebar identity label stays the same when the underlying account changes. [Windows test with synthetic credentials](https://github.com/Eden-Sun/agents-manager/actions/runs/46851892140)

**Antigravity.** Neither switcher was tested end to end with a Google login. Stop the bot, switch the default account under the same Windows user, then start the bot again. The Python switcher updates the token file and active email, so the new account takes effect only if agy reads that file. The Go switcher also updates Windows Credential Manager by default. Neither implementation establishes which account a restarted bot actually uses with Google. [Python switch implementation](https://github.com/pr656d/agy-swap/blob/7b3a66dc84c81af75c875343ba89cf77b29dfe9c/agyswap/switcher.py#L406-L435) · [Go credential handling](https://github.com/aklkbqx/agy-swap/blob/70cb6e761d36ff6df83c4a8a75d5d0790143d3e5/internal/app/credentials.go)

## Data and permissions

Use a single-user machine. The daemon does not check the owner of the herdr named pipe. Keep your home directory and CLI transcripts on a local drive. AG Man refuses to read transcripts from UNC home directories or mapped network drives that resolve to UNC paths.

`%APPDATA%\agents-manager` (or the directory in `AM_DATA_DIR`) is created with an owner-only DACL: only your Windows account can open it, and the files inside, including the SQLite database, inherit it. `ui-token` and other private files are written owner-only; a file that is too open is tightened first and refused if it cannot be.

An existing data directory whose owner or access entries include anyone other than your account, SYSTEM and Administrators makes `serve` refuse to start. The error prints an `icacls` command to run in PowerShell; Agents Manager never changes an existing directory itself. `ui-token` grants full control of the UI.

The daemon refuses paths that go through links where it matters: transcripts are read only from the trusted `projects` and `sessions` folders after the real path is resolved (junctions and symbolic links included), and the folder browser does not list the data directory, `.ssh`, `.claude*` and similar private folders even when reached through a junction.

## Not supported on Windows

The web UI shows "Not supported on Windows yet" for these, and the API answers `422 unsupported_on_windows`.

- Web previews.
- SSH remote hosts (adding one or reconnecting).
- One-click updates of the daemon, herdr and the agent CLIs, and the CLI installer on this computer.
- Share links for bots.
- Trusted transcript promotion.
- Running POSIX shell commands on the local host.
- Signing in to or out of a separate Antigravity (`agy`) account on this computer. Signing in could overwrite the default account, so Agents Manager refuses it. Use the default account only, and do not run bots on a separate one: they would probably use the default account.

Phone calls and voice meetings do not work on a Windows daemon either, without that error code:

- A bot running on this computer cannot take a call: only Linux builds carry the audio plugin, and the call button explains that it is unavailable.
- Calls through a Mac host are not available, because SSH remote hosts are not supported.
- A bot cannot join a voice meeting: that needs a bot that can take calls, and the meeting browser is driven over a Unix pipe.

Also different on Windows:

- Bots do not get the `herdr`, `agm` and `cargo` wrappers that Linux and macOS bots get, so bots cannot open managed child agents or send each other work.
- Claude hooks run the daemon directly, so they work with or without Git Bash and with spaces in the path. This needs Claude Code 2.1.139 or newer; an older one is refused at start with "update Claude Code". Use 2.1.295 or newer: below that, or when the version cannot be read, the bot starts and the startup check warns, but a kill guard that cannot start lets the command through.
- The kill guard covers both the `Bash` and `PowerShell` tools (PowerShell commands, and those of Codex and Antigravity, are read with PowerShell quoting), blocking broad kills (`taskkill /IM`, `/FI`, wildcards, `Stop-Process`/`spps`/`kill` by name or piped process objects, `wmic process ... delete`/`terminate`, `Invoke-CimMethod ... Terminate`, including inside `powershell -Command`/`-EncodedCommand` and `cmd /c`) while allowing literal PIDs and `Get-NetTCPConnection -LocalPort <port>` owners.
- The Claude status line is not installed; the `statusline` command prints `unsupported_on_windows` and exits 0.
- Codex Stop and observation hooks run through PowerShell after you trust them; the default still returns turn results through Codex notify.
- Antigravity (`agy`) bots keep the broad-kill guard: their hooks run `agents-managerd.exe` directly, and a bot does not start if the guard does not answer. On a drive without short (8.3) file names this needs agy 1.5.8 or newer.
- Grok bots on Windows have no kill guard: they start without hooks and replies are read from the terminal. Starting one was tested only with a stand-in program, not the real Grok CLI.
- Muse Code (`muse`) bots cannot start on this computer: their launcher needs a POSIX shell.
- The quota strip cannot read the quota of Claude and Antigravity accounts on this computer.
- A separate Claude Code, Codex or Grok account can be signed in and out from the web page. Muse Code accounts are not supported here. The signed-in state of a separate account is not checked on this computer: once a sign-in has saved new credentials, the page changes "signed out" to unknown and the account's bots can start. To check it yourself, set the account's variable in PowerShell (for example `$env:CODEX_HOME`) and run `codex login status` or `claude auth status`.
- If you installed a CLI after herdr started, restart herdr before signing in to that CLI's default account from the web page, so the terminal finds the new command. Or sign in from a new PowerShell window.
- Windows Service, an installer, running in the background, automatic start and code signing do not exist.

[WSL2](https://learn.microsoft.com/windows/wsl/install) has the complete feature set: follow the [Linux quick start](https://github.com/Eden-Sun/agents-manager#quick-start) there, with Linux herdr and the CLIs installed inside WSL2, and open `http://localhost:7788` from your Windows browser. It uses its own data directory. Do not run both daemons on port 7788 at once.

## What has not been tried

Nobody has tried these on a real Windows PC yet:

- SmartScreen and firewall prompts.
- Signing in to real accounts.
- The real Antigravity CLI calling the kill guard during work.
- Starting after a Windows sign-in.
- Access from a phone.
- Sleep and wake.
- Antivirus software.

When a new terminal wrongly looks busy, a bot restart moves to another one. Only unit tests have proven that.

## Troubleshooting

- **SmartScreen blocks `agents-managerd.exe`**: Click **More info → Run anyway**（其他資訊 → 仍要執行）. The binary is currently unsigned.
- **`herdr` or a CLI shows as missing right after `winget install`**: Click **Check again** in the web UI; the daemon reads the updated `Path` itself and needs no restart. A PowerShell window that was already open keeps the old `PATH`, so open a new one to run the command there.
- **`herdr` is installed but unreachable**: Make sure `agents-managerd.exe` and `herdr` run at the same privilege level (both standard user or both Administrator).
- **Port 7788 is already in use**: Check whether another `agents-managerd.exe` window or a WSL2 daemon is already listening on 7788; stop one of them before starting again.
- **Refuses to start with a `%APPDATA%\agents-manager` permission error**: Run the `icacls` command printed in the console window so only your Windows account can access the data directory.
- **The window closes right away**: Start `.\agents-managerd.exe serve` from PowerShell to keep the error output visible.

## Report a problem

File a [GitHub issue](https://github.com/Eden-Sun/agents-manager/issues) with the build (artifact name or commit), Windows version and build, `herdr --version`, the startup check and the error output. Remove credentials from any logs you attach.
