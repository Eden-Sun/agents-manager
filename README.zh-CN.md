# AG Man（agents-manager）

[English](README.md) | [繁體中文](README.zh-TW.md) | 简体中文 | [日本語](README.ja.md)

**每一颗 coding agent，都是一个聊天室——Claude Code、Codex、Grok、Antigravity、Meta Muse Code 与 API 顾问，全部收进同一个网页，桌面、iPad、手机随时打开就能用。**

不用在终端标签页间切换：每颗 agent 都是一个像即时通讯应用的聊天室——发消息、收回复、点确认卡片、引用一段原文，或直接语音输入。每颗 bot 都显示执行中、完成或等你回应；需要你介入时，手机推送立刻通知。多颗 bot 还能相互协作分派工作，不用你介入也能继续。

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/en/desktop-light.png" alt="桌面画面：左侧项目与 bot 列表、中间对话区、顶部额度栏、右侧 outbox" /></td>
    <td width="24%"><img src="docs/screenshots/readme/en/mobile-light.png" alt="手机画面：同步对话、额度芯片与 bot 切换" /></td>
  </tr>
</table>

> 截图使用内置假数据后端（`VITE_MOCK=1`）；账号、bot 与消息皆为演示数据。

## 运作方式

AG Man 由一个轻量本机 Go daemon（`agents-managerd-go`，源码在 `godaemon/`）与内嵌网页界面组成。你像在使用即时通讯应用一样跟每颗 agent 对话——消息串、好点的确认与选择卡片、引用回复、语音转文字，bot 完成或需要你时也会推送通知你。Claude Code、Codex、Grok、Antigravity 与 Meta Muse Code 以 CLI bot 形式跑在你的机器上；API 顾问（Anthropic、OpenAI）则用你的 API key 直接在 daemon 里运行。所有数据都留在你自己的机器上。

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

CLI bot 可执行命令与编辑文件；API bot 专责问答与第二意见，可设每回合成本上限。可用模型与 effort 等级会从各 CLI 或提供商实时读取，CLI 支持时可直接在网页切换。每种 CLI 均支持多账号。

## 主要功能

**像即时通讯应用一样跟 agent 聊天**
- 每个 CLI 会话都变成按项目分组的聊天室，状态一目了然（执行中、完成、等你回应）。
- 回合执行中可直接排队下一条消息；确认与多选题自动转为可点击卡片。
- 随时中断、回退（rewind）、fork 接续上下文，或一键切回原始终端标签页。
- 可把回复中的一段引用到下一条消息；回退（rewind）也支持 AG Man 启动的 Antigravity（agy）bot，只回退对话、不动文件。
- 可用语音转文字输入消息（OpenAI，Gemini API 备援），也可将回复以 OpenAI 或 Gemini API 翻译成你的语言。

**任何设备都掌握进度**
- 支持桌面、iPad（竖／横屏，支持 Apple Pencil 悬停预览）与手机，局域网或 Tailscale 皆可连。
- 网页推送（Web Push）通知回合完成、等待回答、排程结果与额度重置；你正在看画面时自动静音。
- 网页推送会标明是哪一颗 bot 与哪个项目，点击即打开该 bot。

**让多颗 bot 组队协作**
- **团队角色（专家模式）**：为项目指派管理者 bot，由它派工给执行者并咨询顾问。
- 管理者可代项目执行者回答选择题，让工作没有你介入也能继续。
- **群集派工**：将同规格执行者组成群集，自动分配给闲置成员。
- **子 agent 与总管**：子 agent 会缩进挂在父 bot 下，完成或卡住时自动回报；另可选配总管 bot 巡检并收起闲置 bot。
- 管理者可在输入框上方看到自己派出、进行中的工作；专家也能看到自己派给执行者的工作。

**账号、额度与余额**
- 顶部单一额度栏实时显示各账号的订阅额度、重置倒计时与 Anthropic、OpenAI 与 Gemini API 余额（同一弹窗）。
- 在“身份（Identities）”页添加与登录隔离账号。
- Antigravity 的 Claude／GPT 额度独立成一条；周额度重置后会自动确认并开启新窗口（可在身份页按身份关闭）。
- Claude bot 撞到 5 小时上限，可手动或自动切到低优先级继续。

**自动化与主机健康**
- 项目排程（单次、间隔、每日、每周、多时段）并保留执行记录。
- 单键更新 herdr 与各 agent CLI。
- 闲置 bot 自动休眠并保留恢复上下文；侧栏实时显示各主机内存与 CPU 使用率。
- 主力 Claude 与 Antigravity bot 闲置时会保温，context 变大时自动压缩；达到 30 万 token 会提示建议压缩。
- 内置防护拦截广域 `pkill`/`killall`，避免误杀其他 agent。

**工作区增值工具**
- 对话旁直接预览 bot 的本机 dev server，支持切换手机与 iPad 尺寸。
- 跨 bot **文件暂存**与每颗 bot 的 **Outbox**，支持 `.html` 一键网页预览与产图内嵌聊天。
- **分享链接**：通过独立入口将受限或受信任的 bot 分享给团队成员使用。

提供中英文界面（于“设置 → Display”切换）。完整行为与限制见 [`docs/SPEC.md`](docs/SPEC.md)。

## 支持平台与需求

- **macOS（arm64）**、**Linux（x86_64、arm64）**和 **Windows 11 x64**（可原生运行，部分功能不支持；需要完整功能请用 WSL2）。
- **[herdr](https://herdr.dev)**——Homebrew 会自动安装；若使用预编译可执行文件或从源码构建，请先从 [herdr.dev](https://herdr.dev) 安装 `herdr`。
- **至少一个上表支持的 agent CLI 或 API key**。
- 从源码构建另需 Go 工具链（`go`）与 [Bun](https://bun.sh)。

设置页会自动检查各主机环境，缺少可选辅助工具（`rtk`、`zsh`、`jq`、`gh`）时主动提示。

## 快速开始

> **想先看界面、不装 daemon 或 herdr：**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**从 v0.3.3 升级？** Go 版会先备份数据库，再直接从 schema 122 升到 126。请保留这份备份，回退时要用它还原。详见 [v0.4.0 升级注意事项](https://github.com/Eden-Sun/agents-manager/blob/v0.4.0/docs/releases/v0.4.0.md)。

**方式一：Homebrew**（macOS 与 Linux，会自动安装 `herdr`）

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # 停止：brew services stop agents-manager
```

服务会在登录时自动启动，但只看得到 Homebrew 的 `bin` 与 `~/.local/bin`；若你的 agent CLI 装在其他位置，请改在 shell 运行 `agents-managerd serve`。

**方式二：预编译可执行文件**（已内嵌网页界面；release 归档仅含 `agents-managerd`、不含 `herdr`，请先从 [herdr.dev](https://herdr.dev) 安装 `herdr` 并确认在 `PATH` 中）。从 [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) 下载最新版：

```bash
VERSION=v0.4.0          # 请改为 Releases 页最新版本号
ASSET=linux-x86_64      # 或 linux-arm64 / macos-arm64
curl -fLO "https://github.com/Eden-Sun/agents-manager/releases/download/$VERSION/agents-managerd-$VERSION-$ASSET.tar.gz"
tar -xzf "agents-managerd-$VERSION-$ASSET.tar.gz"
install -m 755 "agents-managerd-$VERSION-$ASSET/agents-managerd" ~/.local/bin/
agents-managerd serve   # 请确认 ~/.local/bin 在 PATH 中
```

macOS 下载的可执行文件首次运行可能需要 `xattr -d com.apple.quarantine ~/.local/bin/agents-managerd`。

**方式三：从源码构建**（需先安装 `herdr`、Go 与 Bun）

```bash
git clone https://github.com/Eden-Sun/agents-manager.git
cd agents-manager
(cd web && bun install && bun run build)        # 构建网页并内嵌至 daemon
bash scripts/ops/go-daemon-build.sh --build-web
./target/release/agents-managerd-go serve
```

启动后打开 **http://127.0.0.1:7788**（自动登录；新安装默认仅监听本机 `127.0.0.1`，要从手机或其他设备连接请先到「环境设置 → 主机」开启「允许其他设备连接」并复制地址）。点击 **新增 Project**、再点击 **新增 Bot** 即可开始对话。

## Windows

**Go daemon 可直接在 Windows 11 x64 上原生运行并提供网页 UI。** v0.4.0 的 zip 包含未签名的可执行文件。CI 会在打包前运行冒烟测试，真机验证有限。

1. 用 `winget install --id Herdr.Herdr -e` 安装 [Windows 版 herdr](https://herdr.dev/docs/windows-beta/) 0.9.5 或更高版本，并至少安装一种 agent CLI。
2. 从 [Releases](https://github.com/Eden-Sun/agents-manager/releases) 下载 `agents-managerd-v0.4.0-windows-x64.zip` 并解压。
3. 双击 `agents-managerd.exe`（SmartScreen 拦截时点击“更多信息 → 仍要运行”），浏览器会打开 **http://127.0.0.1:7788**；关闭控制台窗口就会停止 daemon。启动时会列出缺少的 herdr／CLI 和安装命令，缺少时仍会启动。数据保存在 `%APPDATA%\agents-manager`，只有你的 Windows 账号能读取。

Windows 尚不支持：预览、SSH 远程主机、远程构建、一键更新、共享文件夹、受管的子 agent。需要完整功能请在 WSL2 内按 Linux 快速开始安装。全部限制和反馈方式见 [Windows 说明](docs/README-windows.md)。

## 数据与安全

- 设置与历史记录存于 `~/.config/agents-manager/`（可用 `AM_DATA_DIR` 覆盖）；远程项目数据留在各自远程主机。
- 该目录内的 `ui-token` 拥有完整网页权限，请妥善保管。
- 新安装只监听 `127.0.0.1`。要让手机经局域网或 Tailscale 连接，到「环境设置 → 主机」开启「允许其他设备连接」，再复制地址。**能连上的设备无需密码就有完整管理权限。** 开关立即生效。已经直接运行的 Linux／macOS 安装升级后保留外部连接。
- 付费第三方功能（Claude API、OpenAI API、消息翻译、分享入口）默认全部关闭，需手动启用。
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
