# AG Man（agents-manager）

[English](README.md) | [繁體中文](README.zh-TW.md) | 简体中文 | [日本語](README.ja.md)

**每一颗 coding agent，都是一个聊天室——Claude Code、Codex、Grok、Antigravity、Meta Muse Code 与 API 顾问，全部收进同一个网页，桌面、iPad、手机随时打开就能用。**

不用在终端标签页间切换：每颗 agent 都是一个像即时通讯应用的聊天室——发消息、收回复、点确认卡片、引用一段原文，或直接语音输入，还能给 Claude bot 打电话，边干活边聊。每颗 bot 都显示执行中、完成或等你回应；需要你介入时，手机推送立刻通知。多颗 bot 还能相互协作分派工作，不用你介入也能继续。

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/en/desktop-light.png" alt="桌面画面：左侧项目与 bot 列表、中间对话区、顶部额度栏、右侧 outbox" /></td>
    <td width="24%"><img src="docs/screenshots/readme/en/mobile-light.png" alt="手机画面：同步对话、额度芯片、bot 切换与绿色通话按钮" /></td>
  </tr>
</table>

> 截图使用内置假数据后端（`VITE_MOCK=1`）；账号、bot 与消息皆为演示数据。

## 运作方式

AG Man 由一个轻量本机 Go daemon（`agents-managerd-go`，源码在 `godaemon/`）与内嵌网页界面组成。你像在使用即时通讯应用一样跟每颗 agent 对话——消息串、好点的确认与选择卡片、引用回复、语音转文字，bot 完成或需要你时也会推送通知你。Claude Code、Codex、Grok、Antigravity 与 Meta Muse Code 以 CLI bot 形式跑在你的机器上；API 顾问（Anthropic、OpenAI）则用你的 API key 直接在 daemon 里运行。AG Man 的数据保存在你自己的机器上；你和 bot 发给云端 AI 提供商的内容，提供商会收到。

AG Man 不是 IDE：不提供代码编辑器、diff 审阅或 git worktree 管理，这些交由 agent 按各 repo 惯例自行处理。

## 支持的 agent

| kind | 说明 |
|---|---|
| `claude` | Anthropic Claude Code CLI |
| `codex` | OpenAI Codex CLI |
| `grok` | xAI Grok CLI |
| `agy` | Google Antigravity CLI |
| `muse` | Meta Muse Code CLI |
| `muse-claude` | 通过 Claude Code CLI 执行 Meta API |
| `claude-api` | 直连 Anthropic API（无需 CLI；担任顾问） |
| `openai-api` | 直连 OpenAI API（无需 CLI；担任顾问） |

CLI bot 可执行命令与编辑文件；API bot 专责问答与第二意见；每回合成本上限对 Claude API bot 是必填项，对 OpenAI bot 是可选项。可用模型与 effort 等级来自各 CLI 或提供商，支持时可直接在网页切换。每种 CLI 均支持多账号。

## 主要功能

**用手机或浏览器给 Claude bot 打电话**
- 点一下电话按钮就能开口说话。AG Man 会在 bot 正在运行的对话里启动 Claude Code 自带的 `/voice call`，并接通你的麦克风和扬声器。bot 的上下文、权限模式和手头的工作都保持不变。
- 支持运行 AG Man 的那台 Linux 主机上的 Claude bot，以及已连接的 Mac 主机（Apple 芯片、macOS 14.2 或更高版本）。不支持远程 Linux 主机、Mac 上的 AG Man 呼叫本机的 bot、子 agent、已分享的 bot，以及使用 API key 或自定义 API 地址的 bot。
- 在 Linux 上通话需要 glibc 2.17 或更高版本，以及系统的 ALSA 库和配置文件（`/usr/share/alsa`）。Mac 主机需要安装 BlackHole 2ch（先运行 `brew install --cask blackhole-2ch`，再运行 `sudo killall coreaudiod`），并授予麦克风和系统音频录制权限；通话期间，那台 Mac 的默认输入会切换为 BlackHole。
- 浏览器须通过 HTTPS（或 `localhost`）打开才能使用麦克风。通话使用 bot 自己的 Claude 登录，账号能否通话由 Claude Code 决定。每台主机同一时间一通，最长 30 分钟；权限确认仍需在屏幕上操作。
- 你和 Claude 说的话会以文字显示在对话和通话栏中。bot 正在工作时，文字可能会晚几分钟才出现。
- 页面切到后台时通话保留最多 10 分钟。接通时 AG Man 会播一句简短的中文开场白（声音由已连接的 Mac 生成，没有时改播提示音）。

**让 bot 参加语音会议**
- 目前只支持 AG Man 适配过的那一家网页会议服务，Google Meet、Zoom、Microsoft Teams 不能用。加入时 bot 会替自己同意会议页面的录音与文字记录条款，请先问过会议里的其他人。
- 先到「环境设置 → 语音与翻译」选一个可以加入会议的项目，没选之前不会出现这个功能。再从你自己的日历脚本送来的列表里挑一场。默认是加入并聆听、叫名字才发言，也可以静音加入。没播出的回答会标出来，最新一句可以请它再说一次。
- 另需能接电话的 bot、AG Man 主机上的 Chrome for Testing（`agent-browser install`）、允许访客的会议，以及一台已连接的 Mac 生成报名字和请它重说的声音。一次一场；会议里所有人说的话 bot 都听得到。

**像即时通讯应用一样跟 agent 聊天**
- 每个 CLI 会话都变成按项目分组的聊天室，状态一目了然（执行中、完成、等你回应）。
- 回合执行中最多可排队三条消息；确认与多选题自动转为可点击卡片。
- 随时中断、回退（rewind）、fork 接续上下文，或一键切回原始终端标签页。
- 可把回复中的一段引用到下一条消息；回退（rewind）也支持 AG Man 启动的 Antigravity（agy）bot，只回退对话、不动文件。
- 可用语音转文字输入消息（OpenAI 或 Gemini API，可互为备用），并选择语音输入的语言；也可用 Claude、OpenAI 或 Gemini API 翻译回复。
- Codex 收在“f2 to view”后面的警告，会直接显示在对话里。

**任何设备都掌握进度**
- 支持桌面、iPad（竖／横屏，支持 Apple Pencil 悬停预览）与手机，局域网或 Tailscale 皆可连。
- 手机的输入卡片平时只占一行，给对话留出更多空间；双击屏幕可截图，裁剪、画框后放进文件暂存。
- 网页推送（Web Push）通知回合完成、等待回答、排程结果与额度用完；你正在看画面时自动静音。
- 网页推送会标明是哪一颗 bot 与哪个项目，点击即打开该 bot。
- 换上新版后，页面会先列出更新内容，再由你刷新。从源码安装并自动更新时，有人在用手机或正在通话就会先等待。

**让多颗 bot 组队协作**
- **团队角色（专家模式）**：为项目指派管理者 bot，由它派工给执行者并咨询顾问。
- 管理者可代项目执行者回答选择题，让工作没有你介入也能继续；还可以从 Codex 或 Claude 成员分叉（fork）出新成员，沿用原有上下文。
- **群集派工**：将同规格执行者组成群集，自动分配给闲置成员。
- **工作模式**：在专家模式的项目开启后，你工作时闲置的顾问会保温；两小时没有你的消息就自动关闭。
- **子 agent 与总管**：子 agent 会缩进挂在父 bot 下，完成或卡住时自动回报；另可选配总管 bot 巡检。
- 管理者可在输入框上方看到自己派出、进行中的工作；专家也能看到自己派给执行者的工作。

**账号、额度与余额**
- 顶部单一额度栏实时显示各账号的订阅额度、重置倒计时与 Anthropic、OpenAI 与 Gemini API 余额（同一弹窗）；API 余额可能是估算值。
- 在“身份（Identities）”页添加与登录隔离账号。
- Antigravity 的 Claude／GPT 额度独立成一条；周额度重置后会自动确认并开启新窗口（可在身份页按身份关闭）。Codex 公布重置时间时会显示倒计时。

**自动化与主机健康**
- 项目排程（单次、间隔、每日、每周、多时段）并保留执行记录；每日和每周排程可跳过台湾的法定节假日。
- 单键更新 herdr 与各 agent CLI。
- 闲置 bot 自动休眠并保留恢复上下文；侧栏实时显示各主机内存与 CPU 使用率。
- 主力 Claude、Codex 与 Antigravity bot 闲置时会保温，context 变大时自动压缩；达到 30 万 token 会提示建议压缩。
- 内置防护拦截广域 `pkill`/`killall`，避免误杀其他 agent。

**工作区增值工具**
- 对话旁直接预览 bot 的本机 dev server；桌面端还能以手机或 iPad 尺寸预览 AG Man 本身，并调出模拟屏幕键盘。
- 跨 bot **文件暂存**与每颗 bot 的 **Outbox**，支持 `.html` 一键网页预览与产图内嵌聊天。
- **分享链接**：通过独立入口将受限或受信任的 bot 分享给团队成员使用。

提供中英文界面（于「环境设置 → 显示」切换）。完整行为与限制见 [`docs/SPEC.md`](docs/SPEC.md)。

## 支持平台与需求

- **macOS（arm64）**、**Linux（x86_64、arm64）**和 **Windows 11 x64**（可原生运行，部分功能不支持；需要完整功能请用 WSL2）。
- **[herdr](https://herdr.dev)**——Homebrew 会自动安装；若使用预编译可执行文件或从源码构建，请先从 [herdr.dev](https://herdr.dev) 安装 `herdr`。
- **至少一个上表支持的 agent CLI 或 API key**。
- 从源码构建另需 Go 工具链（`go`）、[Bun](https://bun.sh) 与 Python 3。

设置页会自动检查各主机环境，缺少可选辅助工具（`rtk`、`zsh`、`jq`、`gh`）时主动提示。

## 快速开始

> **想先看界面、不装 daemon 或 herdr：**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**从 v0.5.0、v0.4.0、v0.3.3 或 v0.3.2 升级？** 用同一个数据目录启动 v0.6.0 即可。它会先备份数据库，再从 schema 129（v0.5.0）、126（v0.4.0）、122（v0.3.3）或 118（v0.3.2）升到 133。旧版无法打开升级后的数据库，回退时要用这份备份。详见 [v0.6.0 升级说明](https://github.com/Eden-Sun/agents-manager/blob/v0.6.0/docs/releases/v0.6.0.md)。

**方式一：Homebrew**（macOS 与 Linux，会自动安装 `herdr`）

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # 停止：brew services stop agents-manager
```

服务会在登录时自动启动，但只看得到 Homebrew 的 `bin` 与 `~/.local/bin`；若你的 agent CLI 装在其他位置，请改在 shell 运行 `agents-managerd serve`。

**方式二：预编译可执行文件**（已内嵌网页界面；release 归档包含 `agents-managerd`、README、`LICENSE` 和 `THIRD_PARTY_NOTICES.md`，不含 `herdr`，请先从 [herdr.dev](https://herdr.dev) 安装 `herdr` 并确认在 `PATH` 中）。Linux 可执行文件需要 glibc 2.34 或更高版本。从 [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) 下载最新版：

```bash
VERSION=v0.6.0          # 请改为 Releases 页最新版本号
ASSET=linux-x86_64      # 或 linux-arm64 / macos-arm64
curl -fLO "https://github.com/Eden-Sun/agents-manager/releases/download/$VERSION/agents-managerd-$VERSION-$ASSET.tar.gz"
tar -xzf "agents-managerd-$VERSION-$ASSET.tar.gz"
mkdir -p ~/.local/bin
install -m 755 "agents-managerd-$VERSION-$ASSET/agents-managerd" ~/.local/bin/
agents-managerd serve   # 请确认 ~/.local/bin 在 PATH 中
```

macOS 下载的可执行文件首次运行可能需要 `xattr -d com.apple.quarantine ~/.local/bin/agents-managerd`。

**方式三：从源码构建**（需先安装 `herdr`、Go、Bun 与 Python 3）

```bash
git clone https://github.com/Eden-Sun/agents-manager.git
cd agents-manager
bash scripts/ops/go-daemon-build.sh --build-web  # 构建网页并内嵌至 Go daemon
./target/release/agents-managerd-go serve
```

启动后打开 **http://127.0.0.1:7788**（自动登录；新安装默认仅监听本机 `127.0.0.1`，要从手机或其他设备连接请先到「环境设置 → 主机」开启「允许其他设备连接」并复制地址）。点击 **新增 Project**、再点击 **新增 Bot** 即可开始对话。

## Windows

**Go daemon 可直接在 Windows 11 x64 上原生运行并提供网页 UI。** v0.6.0 的 zip 包含未签名的可执行文件。CI 会在打包前运行冒烟测试，真机验证有限。

1. 用 `winget install --id Herdr.Herdr -e` 安装 [Windows 版 herdr](https://herdr.dev/docs/windows-beta/) 0.9.5 或更高版本，并至少安装一种 agent CLI。
2. 从 [Releases](https://github.com/Eden-Sun/agents-manager/releases) 下载 `agents-managerd-v0.6.0-windows-x64.zip` 并解压。
3. 双击 `agents-managerd.exe`（SmartScreen 拦截时点击“更多信息 → 仍要运行”），浏览器会打开 **http://127.0.0.1:7788**；关闭控制台窗口就会停止 daemon。启动时会列出缺少的 herdr／CLI 和安装命令，缺少时仍会启动。数据保存在 `%APPDATA%\agents-manager`，只有你的 Windows 账号能读取。

Windows 尚不支持：预览、SSH 远程主机、一键更新、共享文件夹、受管的子 agent、给 bot 打电话、语音会议。需要完整功能请在 WSL2 内按 Linux 快速开始安装。全部限制和反馈方式见 [Windows 说明](docs/README-windows.md)。

## 数据与安全

- 设置与历史记录存于 `~/.config/agents-manager/`（可用 `AM_DATA_DIR` 覆盖），远程项目的聊天记录也保存在这里；远程项目的工作文件留在各自的主机上。
- 该目录内的 `ui-token` 拥有完整网页权限，请妥善保管。
- 新安装只监听 `127.0.0.1`。要让手机经局域网或 Tailscale 连接，到「环境设置 → 主机」开启「允许其他设备连接」，再复制地址。**能连上的设备无需密码就有完整管理权限。** 开关立即生效。已经直接运行的 Linux／macOS 安装升级后保留外部连接。
- 付费第三方功能（Claude、OpenAI、Gemini 与 Meta API、消息翻译）与分享入口默认全部关闭，需手动启用。
- 网页推送经由各浏览器厂商推送服务传递（内容加密，但推送服务可见发送时间与对象）。

## 开发

```bash
scripts/check.sh changed    # 只验证相对于 origin/main 的改动
./target/release/agents-managerd-go serve  # daemon (:7788)；Vite (:5173) 另跑 (cd web && bun run dev)
```

详见 [`docs/FRONTEND.md`](docs/FRONTEND.md)、[`docs/AGENT-VERIFY.md`](docs/AGENT-VERIFY.md) 与 [`docs/BUILD-CACHE.md`](docs/BUILD-CACHE.md)。

## 为什么先用 Rust，后来改用 Go

AG Man 的 daemon 从 2026-09-05 的第一个 commit 起就用 Rust 编写。Rust 让我们只需要一个内嵌网页界面的可执行文件，漏处理某种状态的代码也无法通过编译。

项目增长到约 45 万行 Rust 之后，构建成了瓶颈。这个仓库有许多 agent 同时开发，各用各的 worktree，每次构建都要花时间、内存和磁盘空间。大型 async 函数造成的栈溢出，也让我们修了好几次。

daemon 大部分时间都在等 socket、子进程和 SQLite，用不到 Rust 的运行速度。在同一台 16 核机器上，daemon 的完整构建从 Rust 的约 7 分钟降到 Go 的约 30 秒，构建时的内存峰值从约 3.4 GB 降到 1 GB。Rust 的数字取自之前的记录，差距请视为概略值。

代价是 Go 编译器能拦下的错误比较少。我们用 `go vet`、`staticcheck`、`exhaustive` 和竞态测试补上一部分。

Go 版在 2026-12-07 动工，2026-12-12 接管正式环境，2026-12-21 随 v0.4.0 发布。最后的 Rust 版保留在 [`rust-legacy`](https://github.com/Eden-Sun/agents-manager/tree/rust-legacy) 分支。

## 文档索引

| 文档 | 内容 |
|---|---|
| [`docs/SPEC.md`](docs/SPEC.md) | 完整行为规格：bot、hook、主机、额度、身份、专家模式、排程 |
| [`docs/API.md`](docs/API.md) | HTTP／WebSocket API |
| [`docs/HOOK.md`](docs/HOOK.md) | 各 CLI hook 回报机制 |
| [`docs/UI-DECISIONS.md`](docs/UI-DECISIONS.md) | 已定案的界面取舍 |
| [`docs/PACKAGING.md`](docs/PACKAGING.md) | 打包与安装 daemon |
| [`docs/README-windows.md`](docs/README-windows.md) | Windows 11 x64 安装教程、手机连接、更新方式、限制与排错 |

## 许可

[MIT](LICENSE)
