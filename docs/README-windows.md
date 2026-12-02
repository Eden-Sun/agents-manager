# Agents Manager on Windows 11 x64

This is a **native packaging preview**. The GitHub Actions Windows runner builds the MSVC executable and runs a subset of platform tests. Physical Windows machines have yet to be verified.

1. Install [herdr for Windows](https://herdr.dev) 0.9.5 or newer. Make sure PowerShell can find herdr with `herdr --version`. Windows herdr uses ConPTY and a named pipe.
2. Download `agents-manager-<version>-windows-x64.zip` from a Windows pre-release in [Releases](https://github.com/Eden-Sun/agents-manager/releases). A manual [Windows Preview run](https://github.com/Eden-Sun/agents-manager/actions/workflows/windows-preview.yml) provides an Actions artifact containing that same zip. Extract the package and open PowerShell inside the extracted directory.
3. Verify the extracted executable.

   ```powershell
   .\agents-managerd.exe --version
   ```

The zip includes the daemon with the web UI embedded and the project license. Install herdr and your agent CLI separately. The Unix `agm` launcher and the desktop app are outside this package.

## Daemon startup and limits

The daemon command is `.\agents-managerd.exe serve`. The default data directory is `%APPDATA%\agents-manager`, also written as `$env:APPDATA\agents-manager` in PowerShell. In this preview, `serve` exits with `unsupported_on_windows` before creating that directory or opening SQLite because Windows data-directory locking is unavailable. The UI cannot be served natively yet.

Owner-only file writes, trusted file operations, previews, SSH remote hosts, POSIX shell and process operations, deployment scripts and systemd are also unavailable on Windows. Installer, Windows Service, automatic updates and code signing are deferred to B2.

## Use WSL2 for normal operation

Open a WSL2 Linux distribution and follow the [Linux quick start](https://github.com/Eden-Sun/agents-manager#quick-start) there. Install Linux herdr and your agent CLI inside WSL2. Start `agents-managerd serve` in that environment and open `http://localhost:7788` from your Windows browser. WSL2 uses the Linux package and Linux data directory.

## Report a problem

File a [GitHub issue](https://github.com/Eden-Sun/agents-manager/issues) with the zip name or Actions run link, Windows version and build, the command you ran, and its error output. Remove credentials from any logs you attach.
