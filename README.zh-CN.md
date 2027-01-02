# AG Man：用手机指挥你所有的 coding agent

[English](README.md) | [繁體中文](README.zh-TW.md) | 简体中文 | [日本語](README.ja.md)

**AG Man 是架在你自己电脑上的网页，把 Claude Code、Codex 等 coding agent 变成一个个聊天室，任何设备打开就能用。**

```mermaid
flowchart TD
  P["你的手机"] --> AG["AG Man<br/>一个网页，运行在你的机器上"]
  D["你的电脑"] --> AG
  AG --> A["Claude Code bot<br/>账号 A<br/>你的机器"]
  AG --> B["Claude Code bot<br/>账号 B<br/>你的机器"]
  AG --> C["Codex bot<br/>账号 C<br/>另一台机器（SSH）"]
```

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/en/desktop-light.png" alt="桌面画面：左侧项目与 bot 列表、中间对话区、顶部额度栏、右侧 outbox" /></td>
    <td width="24%"><img src="docs/screenshots/readme/en/mobile-light.png" alt="手机画面：同步对话、额度芯片、bot 切换与绿色通话按钮" /></td>
  </tr>
</table>

> 截图使用内置假数据后端（`VITE_MOCK=1`）；账号、bot 与消息皆为演示数据。

## 为什么要用 AG Man

你让几个 agent 同时开工，然后离开座位。一个做完了，一个有问题要问你，另一个卡住了。一小时后你回到电脑前，找出对应的终端窗口，才发现这些事。

每个终端跑的是一家厂商的 CLI、一个登录，想让 Claude 和 Codex 合作同一件事，除非自己想办法连起来，不然就得在窗口之间复制粘贴。账号一多，还得自己记哪个还有额度。

```mermaid
flowchart TD
  subgraph BF["以前：坐在电脑前"]
    Y1["你，在电脑前"] --> T1["终端 1<br/>Claude Code"]
    Y1 --> T2["终端 2<br/>Claude Code"]
    Y1 --> T3["终端 3<br/>Codex"]
  end
  subgraph AF["用 AG Man：人在哪都行"]
    Y2["你，拿着手机"] --> W["AG Man"]
    W --> B1["Claude Code"]
    W --> B2["Claude Code"]
    W --> B3["Codex"]
  end
  T2 ~~~ Y2
```

### 1. 用手机控制所有 agent

打开一个网页，就能看到你在 AG Man 里的所有 agent，不管运行在哪台已连接的机器上：哪个在干活、哪个做完、哪个在等你。可以交代下一件事、点选答案，或叫停做错的 agent。你离开电脑，它们仍然继续工作。

- bot 需要你时，或你标星号的主力 bot 做完你交代的事时，手机会收到推送。推送会写明是哪个 bot、哪个项目，点一下就进入那个对话。
- 可以打字或用语音输入（语音输入需要 OpenAI 或 Gemini 的 API key），也可以给 Claude bot 打电话，边让它干活边聊（[所需条件](#call-requirements)）。

手机通过你自己的局域网或 Tailscale 连到电脑。请先开启「环境设置 → 主机 → 允许其他设备连接」，并看一下[安全说明](#security)：连接不需要密码。这个开关给的是 `http` 网址；推送和麦克风需要 HTTPS，例如在前面加一层 `tailscale serve`，iPhone 还要先把网页添加到主屏幕。

### 2. 不用盯着终端

每个 agent 就是一个聊天室，像聊天软件里的联系人：打字、附文件就好。问题，以及 CLI 仍会要求的确认，都会变成可以点的卡片，回复是排版好的文字，可以引用。添加项目和 agent、登录、换模型，也都在同一个网页。底层运行的仍是原来的 CLI，想看终端画面，点一下就有。

以前在终端里的麻烦，在 AG Man 怎么做：

| 在终端里 | 在 AG Man 里 |
|---|---|
| 长文字、多行文字不好输入，手机上更难 | 就是普通的输入框，用手机键盘打，或者直接说。草稿会保存，换一台设备接着写 |
| 先排好的消息只在那个窗口里 | 它还在做时，最多先排三条消息，哪台设备都看得到 |
| 能不能粘贴图片，要看你的终端程序 | 直接粘贴或附加图片和文件 |
| agent 做的文件躺在那台机器的文件夹里 | 它做给你的文件会在对话旁边放一小时，可以预览网页、PDF 和图片，或下载 |
| 想说前面哪一段，得自己重新输入 | 回复某一条消息，或引用其中一段 |
| 好主意和没做完的事，一滚动就不见了 | 在消息上点“追踪”，留在追踪清单里 |
| 要回到前面某一步，得用快捷键或命令再从菜单里挑（Claude Code 还能一起还原文件） | 在你之前的消息上点“倒回这里”（Claude Code 和 Antigravity；文件不会跟着还原） |
| 要用方向键和数字键回答问题 | 点一下答案 |
| 得挨个窗口看谁做完了 | 一张列表列出所有 agent，附未读标记，标星号的做完时手机会通知你 |
| 要找上星期说过的话，得先知道在哪个会话 | 一次搜索所有 bot，看哪些对话提到那个词 |
| 关掉窗口，工作就停住，要自己再接续 | 关掉网页没关系，agent 继续运行，回来时对话都还在 |
| 要记得用哪个快捷键才能停下它 | 点“中断” |

安装 AG Man 时可能还是要用终端，偶尔重新登录时也是。

### 3. 不同账号、不同模型的 agent 可以互相交办

你可以请 Claude Code 规划修改方式，交给 Codex 写，再请你另一个账号的 Claude 审查。它们直接把工作交给对方，结果会回到各自的聊天室，不必由你复制粘贴。也可以把项目切到专家模式，指定一个管理者 bot，由它自己派工、请教顾问。

```mermaid
sequenceDiagram
  participant M as 管理者 bot<br/>Claude Code<br/>账号 A
  participant E as 执行者 bot<br/>Codex<br/>账号 C
  participant V as 顾问 bot<br/>Claude Code<br/>账号 B
  M->>E: 1. 做登录页
  E-->>M: 2. 结果
  M->>V: 3. 这样安全吗？
  V-->>M: 4. 建议
```

- **模型和订阅自由混搭。** 每个 agent（这里叫 **bot**）都有自己的 CLI、账号、模型和思考强度，由你选，之后也能改（有些改动会重启 bot）。每个账号各自登录。
- **请求与结果。** AG Man 负责送达请求，对方在忙就先排队，再把答案送回来。双方说了什么你都看得到。
- **哪些 bot 可以。** Claude Code、Codex、Antigravity、Muse Code 的 bot 都能提问和回答。Grok bot 可以回答；由 Grok bot 提问的做法相同，但还没有实际用过。Claude 和 OpenAI 的 API bot 以顾问身份回答。
- **帮手。** 在专家模式以外，bot 也可以自己开一个帮手，用别的 CLI 或别的账号，做完会收到通知。

谁可以找谁，由项目的模式决定。bot 互相交办需要 Linux、macOS 或 WSL2，Windows 原生版还做不到。

<a id="主要功能"></a>

## 由此还能做到的事

**让 bot 组队**
- **专家模式**：指定一个管理者 bot 负责项目，由它把工作派给执行者、请教顾问，也能代你回答执行者的选择题。它还能从 Codex 或 Claude 成员分叉（fork）出新成员，沿用原来的上下文。
- **群集**：把规格相同的执行者编成一组，工作会交给有空而且还有额度的那一个。
- **工作模式**：开启后，你工作时会让专家模式项目里闲置的顾问保持预热；两小时没有你的消息就自动关闭。
- bot 开的帮手会列在侧栏里它的下方。另外可以选配一个总管 bot 巡视全部。

**账号与额度**
- 一条额度栏显示每个账号的订阅额度和重置时间，以及 Anthropic、OpenAI、Gemini 的 API 余额（可能是估算值）。
- 在“身份（Identities）”页添加并登录各自独立的账号。
- Antigravity 的 Claude／GPT 额度独立成一条。周额度重置后会自动确认并开启新窗口（可按身份关闭）。Codex 公布重置时间时会显示倒计时。

**聊天**
- 一回合还在跑时，最多可以先排三条消息。可以从 Claude Code、Codex 或 Grok bot 分叉（fork）出新的 bot，接着原来的上下文做。Antigravity bot 要由 AG Man 启动才能回退。
- 语音输入可以选语言（OpenAI 或 Gemini API，可互为备用），回复也能翻译成繁体中文（Claude、OpenAI 或 Gemini API）。
- Codex 收在“f2 to view”后面的警告，会直接显示在对话里。

**语音**
- **通话**：通过 Claude Code 自带的 `/voice call` 跟 Claude bot 说话（[所需条件](#call-requirements)）。
- **会议**：bot 可以加入语音会议，目前只支持一家网页会议服务，Google Meet、Zoom、Microsoft Teams 都不能用（[所需条件](#meeting-requirements)）。

**文件与预览**
- 每个 bot 有自己的 **Outbox**，放它做给你的文件，可以预览网页，图片直接显示在对话里。**文件暂存**把文件留在你的浏览器里 30 分钟，可以附到给任何 bot 的消息。
- 在对话旁边查看 bot 的本机 dev server。桌面端还能以手机或 iPad 尺寸预览 AG Man 本身，并调出模拟屏幕键盘。
- 在手机上双击屏幕可以截图，裁剪、画框后放进文件暂存。
- **分享链接**：让团队成员从独立入口使用受限或受信任的 bot。

**机器与维护**
- 通过 SSH 在其他 Linux 和 Mac 机器上运行 bot，侧栏能看到每台机器的内存和 CPU 用量。
- 定时工作：单次、固定间隔、每日（可一天多次）或每周，并保留执行记录。每日和每周的可以跳过台湾的法定节假日。
- 闲置的 bot 会休眠，恢复时上下文还在。主力的 Claude、Codex、Antigravity bot 会保温，context 变大时自动压缩，到 30 万 token 会提示。
- 一键更新 herdr 和各家 agent CLI。AG Man 换上新版后，网页会先列出更新内容，再由你刷新。从源码安装并自动更新时，有人在用手机或正在通话就会先等待。
- 定时工作的结果和额度用完也会推送；你正在看画面时不会响。
- 内置防护会拦下范围太广的 `pkill`／`killall`，避免误杀其他 agent。

网页支持桌面、iPad（竖屏与横屏，支持 Apple Pencil 悬停预览）和手机，界面有中文和英文（“环境设置 → 显示”）。完整行为与限制见 [`docs/SPEC.md`](docs/SPEC.md)。

## 和其他工具对比

截至 2027-01，根据各项目的公开文档整理，没有实际安装或测试。“文档未提”是指在它的文档里找不到，不代表做不到。这些产品更新很快，请以各自的网站为准。

|  | **AG Man** | [Orca](https://github.com/stablyai/orca) | [CLI Agent Orchestrator](https://github.com/awslabs/cli-agent-orchestrator) | [Sozoro](https://github.com/K9i-0/sozoro)（原 CC Pocket） | [Claude Code Remote Control](https://code.claude.com/docs/en/remote-control) | [Happy](https://github.com/slopus/happy) |
|---|---|---|---|---|---|---|
| **手机** | 网页，没有原生 app | iOS、Android app（beta）、网页 | 网页，含手机布局 | iOS、Android app | iOS、Android app、网页 | iOS、Android app、网页 |
| **平时要用终端** | 不用 | 不用 | 启动服务器时要 | 装好后不用 | 启动时要，或改用桌面程序 | 不用 |
| **能用的 agent** | Claude Code、Codex、Grok、Antigravity†、Muse Code†；Anthropic、OpenAI API | 任何 CLI agent | 列出 14 种，含 Claude Code、Codex | Codex、Claude、Antigravity；Copilot（实验） | 只有 Claude Code | Claude、Codex、Grok；其他为 beta |
| **同一家的多个账号并用** | 可以，每个 bot 各用一个† | 部分：Codex 终端 | 文档未提 | 文档未提 | 部分：每个账号一个文件夹，要自己设置 | 可以，还有账号池 |
| **每个 agent 自选模型与强度** | 可以，取决于各 CLI | 可以，限主要 agent | 可以；部分 CLI 可设强度 | 可以 | 可以，限 Claude 模型 | 可以 |
| **agent 互相派工并收回结果** | 可以，跨厂商、跨账号† | 可以，跨厂商；各自指定账号文档未提 | 可以，跨厂商；账号文档未提 | 可以，跨厂商；账号文档未提 | 部分：Claude 对话之间 | 可以，跨厂商；可指定账号 |
| **角色** | 管理者、执行者、顾问、专家† | 部分：协调者与工作者、有用途的 bot | 主管与工作者，可限制工具 | 部分：有角色的 bot 与工作者 | 部分：子代理；团队为实验功能 | 部分：各有职责的 bot |
| **额度显示** | 所有账号在同一栏† | 有，支持多家 | 文档未提 | 有 | 部分：当前登录的账号 | 个人版文档未提 |
| **依额度挑选** | 部分：自动挑人†会跳过用完的账号；运行中的 bot 不换账号 | 部分：可选择到上限时切换 | 文档未提 | 部分：靠自己写的规则 | 文档未提 | 部分：账号用完时账号池换下一个 |
| **其他机器** | SSH（Linux、macOS）† | SSH、Orca 服务器、云端 VM | 远程服务器、多机 | 每台机器一个桥接程序 | 任何正在运行它的机器 | 远程服务器、runner |
| **语音** | 语音输入；给 Claude bot 打电话†；一家网页会议服务† | 部分：语音输入 | 文档未提 | 部分：语音输入；与 Codex bot 通话（实验） | 部分：终端里的语音输入；桌面程序与云端会话可通话 | 手机 app 的语音助手（免费分钟数有限） |
| **手机通知** | 有，网页推送 | 有 | 部分：通过插件 | 有 | 有 | 有 |
| **连接方式** | 自己的网络或 Tailscale，没有中继 | 你的机器；可选用中继 | 自托管 | 自托管，没有中继 | 经过 Anthropic | 加密中继或直连 |
| **许可** | MIT | MIT | Apache-2.0 | MIT | 专有 | MIT |

† 在原生 Windows 上受限或不能用，见 [Windows](#windows)。

**别人做得更多的地方。** AG Man 没有原生手机 app，也没有内置中继，人在外面要靠 Tailscale 这类工具连接。它没有代码编辑器、diff 查看或 worktree 管理；Orca 和 Sozoro 有 diff 审阅与 worktree。Orca 和 CLI Agent Orchestrator 支持的 agent 更多。运行中的 bot 额度用完时，不会自动换到别的账号。开放其他设备连接后，能连上 AG Man 的设备无需密码就有完整控制权。

### AG Man 和 herdr

AG Man 建在 [herdr](https://herdr.dev) 之上，必须有它。herdr 让 agent 在终端里持续运行，并让程序能控制它们；AG Man 把这些变成聊天软件，加上账号、额度、角色，以及会送回来的结果。

| herdr 提供的 | 留给你自己处理的 | AG Man 加上的 |
|---|---|---|
| 断线后仍继续运行的终端 | 要在终端里读和打字 | 每个 agent 一个聊天室，答案用点的 |
| 通过 SSH app 在手机上使用 | 没有手机 app 或网页 | 手机、平板、桌面共用的网页，加上推送 |
| 显示哪些 agent 在干活、卡住或完成，并有桌面通知 | 没有谁问了什么的记录 | 排队消息、历史记录、送达确认 |
| 启动、发话、等待、读取 agent 的命令 | 交接流程由你或 agent 自己搭 | 请求的结果会送回提问的一方，可跨厂商、跨账号 |
| agent 可以取名 | 文档没有提到角色 | 专家模式与群集 |
| 可带任何 CLI 参数启动 agent | 文档没有提到账号、模型、额度界面 | 每个 bot 各自的账号、模型、强度，以及所有账号的额度栏 |
| 重启后恢复支持的 agent 会话 | 文档没有提到定时任务 | 定时工作与执行记录；闲置的 bot 会休眠、再接续 |
| 一个终端窗口连多台 SSH 机器 | 没有跨机器的网页界面 | 其他机器上的项目也在同一个网页 |
| 插件与 socket API | 文档没有提到语音 | 语音输入、给 Claude bot 打电话、分享链接、文件交换 |

资料来源：[Orca docs](https://github.com/stablyai/orca/tree/main/docs/site/content/docs), [CLI Agent Orchestrator docs](https://github.com/awslabs/cli-agent-orchestrator/tree/main/docs), [Sozoro docs](https://github.com/K9i-0/sozoro/tree/main/docs), [Claude Code docs](https://code.claude.com/docs/en/remote-control), [Happy docs](https://github.com/slopus/slopus.github.io/tree/main/content/desktop), [herdr docs](https://herdr.dev/docs/how-to-work/)。

## 使用示例

**人在外面，工作照样推进。** bot 停下来问能不能改数据库，你的手机收到通知。点开、看问题、选答案，它就继续做。

**请另一家公司的模型检查。** 项目里有一个 Claude bot，和一个运行中、叫 `reviewer` 的 Codex bot。你对 Claude bot 说：

> 把登录页做完，然后请 `reviewer` 检查，再修正它找到的问题。

Claude bot 会用下面的命令发出请求。答案会回到它的对话里，它再接着做。

```bash
herdr agent prompt reviewer --expect-result "检查这个分支上登录页的改动"
```

**一个项目用两份订阅。** 添加两个 Claude bot，各选一个账号。额度栏会同时显示两个账号，下一件工作就交给剩得比较多的那个。

## 运作方式

AG Man 是一个轻量的本机 Go daemon（`agents-managerd-go`，源码在 `godaemon/`），内嵌网页界面。CLI bot 运行在你的机器上，由 [herdr](https://herdr.dev) 管理它们的终端；API bot（Anthropic、OpenAI）用你的 API key 直接在 daemon 里运行。AG Man 的数据保存在你自己的机器上；你和 bot 发给云端 AI 提供商的内容，提供商会收到。

AG Man 不是 IDE：不提供代码编辑器、diff 审阅或 git worktree 管理，这些交由 agent 按各 repo 惯例自行处理。

## 支持的 agent

**直接用你已经付费的订阅。** Claude Code、Codex、Grok、Antigravity、Muse Code 的 bot 运行的是官方 CLI，用你自己的 Claude、ChatGPT、Grok、Antigravity 或 Muse 套餐登录，不需要 API key。想改成用多少付多少，也可以用 API key：`muse-claude`、`claude-api`、`openai-api`。

| kind | 说明 | 使用 |
|---|---|---|
| `claude` | Anthropic Claude Code CLI | 你的 Claude 订阅 |
| `codex` | OpenAI Codex CLI | 你的 ChatGPT 订阅 |
| `grok` | xAI Grok CLI | 你的 Grok 订阅 |
| `agy` | Google Antigravity CLI | 你的 Antigravity 订阅 |
| `muse` | Meta Muse Code CLI | 你的 Muse 订阅 |
| `muse-claude` | 通过 Claude Code CLI 执行 Meta API | Meta API key |
| `claude-api` | 直连 Anthropic API 使用 Claude 模型，无需安装 CLI | Anthropic API key |
| `openai-api` | 直连 OpenAI API 使用 OpenAI 模型，无需安装 CLI | OpenAI API key |

**API bot**（`claude-api`、`openai-api`）同样在网页上对话，费用由提供商按用量计算。它们也能在项目里执行命令、编辑文件：项目在 AG Man 这台机器上时，需要 Linux 和 `bwrap`（bubblewrap），在沙箱里执行；在已连接的远程主机上时，没有沙箱，以你的 SSH 账号的完整权限执行。使用方式：

- `openai-api`：把 key 存进“环境设置 → OpenAI API”显示的密钥文件，再启用 API。每回合成本上限可不设。
- `claude-api`：在“环境设置 → Claude API”粘贴 key 并启用，再到 `config.toml` 的 `[claude_api.api_bot]` 设置 `enabled = true` 和每回合成本上限（`max_turn_cost_microusd`，必填）。
- 然后在项目里添加这种 bot。

可用模型与 effort 等级来自各 CLI 或提供商，支持时可直接在网页切换。每种 CLI 均支持多账号。

## 支持平台与需求

- **macOS（arm64）**、**Linux（x86_64、arm64）**和 **Windows 11 x64**（可原生运行，部分功能不支持；需要完整功能请用 WSL2）。
- **[herdr](https://herdr.dev)**——Homebrew 会自动安装；若使用预编译可执行文件或从源码构建，请先从 [herdr.dev](https://herdr.dev) 安装 `herdr`。
- **至少一个上表支持的 agent**：用订阅登录的 CLI，或 API key。
- 从源码构建另需 Go 工具链（`go`）、[Bun](https://bun.sh) 与 Python 3。

设置页会自动检查各主机环境，缺少可选辅助工具（`rtk`、`zsh`、`jq`、`gh`）时主动提示。

## 快速开始

> **想先看界面、不装 daemon 或 herdr：**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**要升级？** 用同一个数据目录启动 v0.6.1 即可。从 v0.6.0 升级时，数据库不变。从 v0.5.0、v0.4.0、v0.3.3 或 v0.3.2 升级时，它会先备份数据库，再从 schema 129（v0.5.0）、126（v0.4.0）、122（v0.3.3）或 118（v0.3.2）升到 133。旧版无法打开升级后的数据库，回退时要用这份备份。详见 [v0.6.1 升级说明](https://github.com/Eden-Sun/agents-manager/blob/v0.6.1/docs/releases/v0.6.1.md)。

**方式一：Homebrew**（macOS 与 Linux，会自动安装 `herdr`）

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # 停止：brew services stop agents-manager
```

服务会在登录时自动启动，但只看得到 Homebrew 的 `bin` 与 `~/.local/bin`；若你的 agent CLI 装在其他位置，请改在 shell 运行 `agents-managerd serve`。

**方式二：预编译可执行文件**（已内嵌网页界面；release 归档包含 `agents-managerd`、README、`LICENSE` 和 `THIRD_PARTY_NOTICES.md`，不含 `herdr`，请先从 [herdr.dev](https://herdr.dev) 安装 `herdr` 并确认在 `PATH` 中）。Linux 可执行文件需要 glibc 2.34 或更高版本。从 [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) 下载最新版：

```bash
VERSION=v0.6.1          # 请改为 Releases 页最新版本号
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

**Go daemon 可直接在 Windows 11 x64 上原生运行并提供网页 UI。** 请搭配 Claude Code（2.1.139 或更高版本，建议 2.1.295 或更高）、Codex 或 Antigravity 使用。Grok 的 bot 也能启动，但没有拦截大范围终止命令的保护。Muse Code 的 bot 无法在 Windows 上原生启动，请在 WSL2 里运行。

1. 安装 [Windows 版 herdr](https://herdr.dev/docs/windows-beta/) 0.9.5 或更高版本：`winget install --id Herdr.Herdr -e`。
2. 安装 Claude Code、Codex 或 Antigravity，然后打开一个**新的** PowerShell 窗口，运行一次并登录。
3. 从 [Releases](https://github.com/Eden-Sun/agents-manager/releases) 下载 `agents-managerd-v0.6.1-windows-x64.zip`，解压到会长期保留的文件夹，不要放在“下载”里。
4. 双击 `agents-managerd.exe`。可执行文件未签名，SmartScreen 拦截时点击“更多信息 → 仍要运行”。浏览器会打开 **http://127.0.0.1:7788**。

关闭控制台窗口就会停止 daemon。启动时会列出缺少的 herdr／CLI 和安装命令，缺少时仍会启动。数据保存在 `%APPDATA%\agents-manager`，只有你的 Windows 账号能读取。

没有安装程序、不会随 Windows 自动启动，也没有一键更新。要更新时，关闭窗口，再替换 `agents-managerd.exe`，然后重新启动还在运行的 Antigravity bot。

Windows 另外还不支持：预览、SSH 远程主机、分享链接、给 bot 打电话、语音会议，以及读取 Claude 与 Antigravity 账号的额度。Windows 上的 bot 没有 `herdr` 和 `agm` 命令，所以不能开子 agent，也不能互相派工。可以从网页登录额外的 Claude Code、Codex 和 Grok 账号，但不支持独立的 Antigravity 账号。需要完整功能请在 WSL2 内按 Linux 快速开始安装。

测试到什么程度：每个版本打包前，都会在 CI 的 Windows 环境启动一次，但没有安装 herdr。另有一个流程测试 Claude Code 与 Codex 的消息送达，并启动一个 Antigravity bot，都没有使用真实账号。v0.6.1 没有在实体 Windows 电脑上测试过。全部限制和反馈方式见 [Windows 说明](docs/README-windows.md)。

<a id="call-requirements"></a>

## 通话所需条件

- 点一下电话按钮就能开口说话。AG Man 会在 bot 正在运行的对话里启动 Claude Code 自带的 `/voice call`，并接通你的麦克风和扬声器。bot 的上下文、权限模式和手头的工作都保持不变。
- 支持运行 AG Man 的那台 Linux 主机上的 Claude bot，以及已连接的 Mac 主机（Apple 芯片、macOS 14.2 或更高版本）。不支持远程 Linux 主机、Mac 上的 AG Man 呼叫本机的 bot、子 agent、已分享的 bot，以及使用 API key 或自定义 API 地址的 bot。
- 在 Linux 上通话需要 glibc 2.17 或更高版本，以及系统的 ALSA 库和配置文件（`/usr/share/alsa`）。Mac 主机需要安装 BlackHole 2ch（先运行 `brew install --cask blackhole-2ch`，再运行 `sudo killall coreaudiod`），并授予麦克风和系统音频录制权限；通话期间，那台 Mac 的默认输入会切换为 BlackHole。
- 浏览器须通过 HTTPS（或 `localhost`）打开才能使用麦克风。通话使用 bot 自己的 Claude 登录，账号能否通话由 Claude Code 决定。每台主机同一时间一通，最长 30 分钟；权限确认仍需在屏幕上操作。
- 你和 Claude 说的话会以文字显示在对话和通话栏中。bot 正在工作时，文字可能会晚几分钟才出现。
- 页面切到后台时通话保留最多 10 分钟。接通时 AG Man 会播一句简短的中文开场白（声音由已连接的 Mac 生成，没有时改播提示音）。

<a id="meeting-requirements"></a>

## 语音会议所需条件

- 目前只支持 AG Man 适配过的那一家网页会议服务，Google Meet、Zoom、Microsoft Teams 不能用。加入时 bot 会替自己同意会议页面的录音与文字记录条款，请先问过会议里的其他人。
- 先到「环境设置 → 语音与翻译」选一个可以加入会议的项目，没选之前不会出现这个功能。再从你自己的日历脚本送来的列表里挑一场。默认是加入并聆听、叫名字才发言，也可以静音加入。没播出的回答会标出来，最新一句可以请它再说一次。
- 另需能接电话的 bot、AG Man 主机上的 Chrome for Testing（`agent-browser install`）、允许访客的会议，以及一台已连接的 Mac 生成报名字和请它重说的声音。一次一场；会议里所有人说的话 bot 都听得到。

<a id="security"></a>

## 数据与安全

- 在网页上创建的 bot 执行命令前不会先征求许可。请只用在你能接受这一点的项目和机器上。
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
