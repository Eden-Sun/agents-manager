# AG Man（agents-manager）

[English](README.md) | [繁體中文](README.zh-TW.md) | [简体中文](README.zh-CN.md) | 日本語

**すべての coding agent が、1 つのチャットアプリに——Claude Code、Codex、Grok、Antigravity、Meta Muse Code、API アドバイザーを 1 つの Web ページに集約。デスクトップ、iPad、スマートフォンのどこからでも開けます。**

端末タブの切り替えは不要です。各 agent はメッセージアプリのようなチャットスレッドとして動作します。メッセージを送り、返信を受け、確認カードをタップし、引用返信や音声入力も使えます。作業中の Claude bot に電話をかけて話すこともできます。各 bot は作業中・完了・入力待ちを表示し、対応が必要なときはスマートフォンへプッシュ通知が届きます。bot 同士が連携してタスクを振り分けることもでき、ユーザーが介入せずとも作業は進みます。

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/en/desktop-light.png" alt="デスクトップ画面：左にプロジェクトと bot 一覧、中央にチャット、上部にクォータバー、右に outbox" /></td>
    <td width="24%"><img src="docs/screenshots/readme/en/mobile-light.png" alt="スマートフォン画面：同期されたチャット、クォータチップ、bot 切り替え、緑の通話ボタン" /></td>
  </tr>
</table>

> スクリーンショットは内蔵モックバックエンド（`VITE_MOCK=1`）を使用しています。アカウント、bot、メッセージはデモデータです。

## 仕組み

AG Man は軽量なローカル Go daemon（`agents-managerd-go`、ソースは `godaemon/`）と埋め込み Web UI で構成されます。各 agent とはメッセージアプリの連絡先のようにチャットします。メッセージスレッド、タップ可能な確認・選択カード、引用返信、音声入力、そして bot の完了や対応依頼時のプッシュ通知を備えています。Claude Code、Codex、Grok、Antigravity、Meta Muse Code は自分のマシン上の CLI bot として動作し、API アドバイザー（Anthropic、OpenAI）は API キーで daemon 内から直接動作します。AG Man のデータは自分のマシンに保存されますが、あなたや bot がクラウドの AI プロバイダーに送った内容はプロバイダーに渡ります。

AG Man は IDE ではありません。コードエディタ、diff レビュー、git worktree 管理は提供せず、各リポジトリの慣習に従って agent が扱います。

## 対応エージェント

| kind | 概要 |
|---|---|
| `claude` | Anthropic Claude Code CLI |
| `codex` | OpenAI Codex CLI |
| `grok` | xAI Grok CLI |
| `agy` | Google Antigravity CLI |
| `muse` | Meta Muse Code CLI |
| `muse-claude` | Claude Code CLI 経由で Meta API を実行 |
| `claude-api` | Anthropic API 直結（CLI 不要・アドバイザー専用） |
| `openai-api` | OpenAI API 直結（CLI 不要・アドバイザー専用） |

CLI bot はコマンド実行やファイル編集を行い、API bot は質問応答やセカンドオピニオンに特化しています。ターンごとのコスト上限は、Claude API bot では必須、OpenAI bot では任意です。利用可能なモデルや effort レベルは各 CLI／プロバイダーのもので、対応している場合は Web UI から切り替えられます。各 CLI で複数アカウントに対応します。

## 主な機能

**スマートフォンやブラウザから Claude bot に電話**
- 電話ボタンをタップして話すだけです。AG Man が bot の実行中のチャットで Claude Code 自身の `/voice call` を開始し、お使いのマイクとスピーカーをつなぎます。文脈、権限モード、進行中の作業はそのままです。
- 対象は、AG Man を動かしている Linux マシン上の Claude bot と、接続済みの Mac ホスト（Apple シリコン、macOS 14.2 以降）上の Claude bot です。リモートの Linux ホスト、Mac 上の AG Man から同じ Mac の bot への通話、子 agent、共有中の bot、API キーや独自の API アドレスを使う bot には対応していません。
- Linux での通話には、glibc 2.17 以降と、システムの ALSA ライブラリおよび設定ファイル（`/usr/share/alsa`）が必要です。Mac ホストには BlackHole 2ch（`brew install --cask blackhole-2ch` の後に `sudo killall coreaudiod` を実行）と、マイクおよびシステム音声録音の許可が必要です。通話中は、その Mac の既定の入力が BlackHole に切り替わります。
- マイクを使うには HTTPS（または `localhost`）で開く必要があります。通話には bot 自身の Claude ログインを使い、そのアカウントで通話できるかは Claude Code が判断します。通話はホストごとに同時に 1 件、最長 30 分です。権限の確認には画面上で答える必要があります。
- あなたと Claude の発言は、チャットと通話バーに文字で表示されます。bot の作業中は、表示が数分遅れることがあります。
- ページがバックグラウンドの間、通話は最長 10 分保留されます。接続すると、AG Man が中国語の短い挨拶を再生します（音声は接続済みの Mac が作成し、ない場合は通知音が鳴ります）。

**bot を音声会議に参加させる**
- 現時点で対応しているのは、AG Man が合わせ込んだ 1 つの Web 会議サービスだけです。Google Meet、Zoom、Microsoft Teams は使えません。参加時に bot が会議ページの録音と文字起こしの条項に同意するため、事前にほかの参加者に確認してください。
- まず **Settings → Voice & Translation** で、会議に参加できるプロジェクトを 1 つ選びます。選ぶまでこの機能は表示されません。会議は、自分のカレンダースクリプトが送る一覧から選びます。既定では参加して聞き、名前を呼ばれたら話します。ミュートで参加することもできます。再生されなかった回答には印が付き、最新のものはもう一度言ってもらえます。
- ほかに、通話できる bot、AG Man のマシン上の Chrome for Testing（`agent-browser install`）、ゲスト参加を許可した会議、名前と再発言の依頼の音声を作る接続済みの Mac が必要です。会議は同時に 1 件です。会議の参加者全員の発言が bot に聞こえます。

**メッセージアプリのように agent とチャット**
- 各 CLI セッションをプロジェクト別のチャットとして一覧表示（実行中／完了／入力待ちが一目で分かります）。
- ターン実行中でも、続きのメッセージを 3 件までキューに入れられます。確認や選択式の質問はクリックできるカードになります。
- 中断、巻き戻し（rewind）、文脈を引き継ぐ fork、生の端末タブへの切り替えがいつでも行えます。
- 返信の一部を引用して次のメッセージに添付できます。巻き戻し（rewind）は AG Man が起動した Antigravity（agy）bot でも使え、会話のみを戻しファイルには触れません。
- 音声入力をテキスト化でき（OpenAI または Gemini API、相互に予備として利用可能）、入力言語も選べます。返信は Claude／OpenAI／Gemini API で翻訳できます。
- Codex が「f2 to view」の奥に隠している警告も、チャットに表示します。

**どのデバイスからでも状況を把握**
- デスクトップ、iPad（縦／横、Apple Pencil ホバープレビュー対応）、スマートフォンに対応。LAN や Tailscale 経由で接続できます。
- スマートフォンの入力カードは普段 1 行で、チャットを広く表示します。画面をダブルタップするとスクリーンショットを撮り、切り抜きや枠の書き込みをして File shelf に置けます。
- ターン完了、応答待ち、スケジュール結果、クォータ切れを Web Push で通知。すでに閲覧中のときは自動で抑止します。
- Web Push 通知に bot 名とプロジェクト名が表示され、タップするとその bot が開きます。
- 新しい版に切り替わると、再読み込みの前に変更点を表示します。ソース版の自動更新は、スマートフォンの使用中や通話中は待機します。

**複数の bot をチームで動かす**
- **チーム役割（エキスパートモード）**：プロジェクトに管理者 bot を置き、ワーカーへの作業割り当てやアドバイザーへの相談を任せられます。
- マネージャーはプロジェクトの実行者の選択式質問に代わって回答でき、ユーザーの介入なしに作業を進められます。Codex や Claude のメンバーを fork し、文脈を引き継いだメンバーを増やすこともできます。
- **クラスタ**：同一構成のワーカーをまとめ、空いているメンバーに自動で振り分けます。
- **ワークモード**：エキスパートモードのプロジェクトでオンにすると、作業中は待機中のアドバイザーを保温します。2 時間あなたのメッセージがなければ自動でオフになります。
- **子 agent とスーパーバイザー**：子 agent は親の下に表示され、完了やスタックを親へ通知。任意のスーパーバイザー bot が全体を巡回します。
- マネージャーは入力欄の上に、自分が割り振って進行中の作業を表示できます。エキスパートは実行者に割り振った作業を確認できます。

**アカウント、クォータ、残高**
- 全アカウントのサブスク残量、リセット時刻、Anthropic／OpenAI／Gemini API 残高を上部の 1 本のバーと統一モーダルに集約表示。API 残高は推定値の場合があります。
- Identities ページから分離アカウントの追加・ログインが可能。
- Antigravity の Claude／GPT クォータは独立したバーで表示されます。週次クォータのリセットは自動で確認され、新しいウィンドウが開きます（ID ごとに無効化可能）。Codex のリセットが予告されると、カウントダウンを表示します。

**自動化とマシン管理**
- プロジェクトスケジュール（単発、一定間隔、毎日、毎週、複数時間帯）と実行履歴。毎日・毎週のスケジュールは台湾の祝日を除外できます。
- herdr と各 agent CLI をワンクリック更新。
- アイドル bot の自動スリープ＆文脈保持復帰、サイドバーでのメモリ・CPU 使用率表示。
- 主力の Claude、Codex、Antigravity bot は、アイドル時に文脈を保温し、文脈が大きくなると自動で圧縮します。30 万トークンで圧縮を提案します。
- 他の agent を巻き込む広範囲な `pkill`/`killall` を内蔵ガードで遮断。

**ワークスペース補助機能**
- チャットの横にローカル開発サーバーのプレビューを表示。デスクトップでは AG Man 自体をスマートフォンや iPad のサイズで確認でき、画面キーボードも再現できます。
- bot 間で共有する **File shelf** と、HTML ページ即時プレビュー・生成画像インライン表示を備えた **Outbox**。
- **共有リンク**：制限付きまたは信頼済み bot を専用 URL からチームメンバーへ共有可能。

英語・中国語 UI に対応（Settings → Display で切り替え）。詳細な仕様と制限は [`docs/SPEC.md`](docs/SPEC.md) をご覧ください。

## 対応プラットフォームと要件

- **macOS（arm64）**、**Linux（x86_64、arm64）**、**Windows 11 x64** に対応します（ネイティブ動作。一部機能は未対応で、すべての機能が必要な場合は WSL2 を使用）。
- **[herdr](https://herdr.dev)** — Homebrew では自動インストールされます。事前ビルドバイナリやソースビルドの場合は、先に [herdr.dev](https://herdr.dev) から `herdr` を導入してください。
- **上表のいずれか 1 つ以上の agent CLI または API キー**。
- ソースビルド時は Go ツールチェーン（`go`）、[Bun](https://bun.sh)、Python 3 も必要です。

設定ページが各ホストを診断し、任意の補助ツール（`rtk`、`zsh`、`jq`、`gh`）が不足していれば案内します。

## クイックスタート

> **daemon や herdr を入れずに UI を先に試す：**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**v0.5.0、v0.4.0、v0.3.3、v0.3.2 からのアップグレード**では、同じデータディレクトリで v0.6.0 を起動してください。最初にデータベースをバックアップし、スキーマ 129（v0.5.0）、126（v0.4.0）、122（v0.3.3）、118（v0.3.2）から 133 に更新します。古い版は更新後のデータベースを開けないため、戻すにはそのバックアップが必要です。[v0.6.0 のアップグレード手順](https://github.com/Eden-Sun/agents-manager/blob/v0.6.0/docs/releases/v0.6.0.md)を参照してください。

**方法 1：Homebrew**（macOS / Linux・`herdr` も同時インストール）

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # 停止：brew services stop agents-manager
```

ログイン時に自動起動します。サービスから見える PATH は Homebrew の `bin` と `~/.local/bin` のみのため、agent CLI が別パスにある場合はシェルから `agents-managerd serve` を実行してください。

**方法 2：事前ビルドバイナリ**（Web UI 内蔵。リリースアーカイブには `agents-managerd`、README、`LICENSE`、`THIRD_PARTY_NOTICES.md` が含まれます。`herdr` は同梱されないため、先に [herdr.dev](https://herdr.dev) から `herdr` を導入し `PATH` に通してください）。Linux 用バイナリには glibc 2.34 以降が必要です。[Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) から最新版を取得：

```bash
VERSION=v0.6.0          # Releases ページの最新タグに置き換えてください
ASSET=linux-x86_64      # または linux-arm64 / macos-arm64
curl -fLO "https://github.com/Eden-Sun/agents-manager/releases/download/$VERSION/agents-managerd-$VERSION-$ASSET.tar.gz"
tar -xzf "agents-managerd-$VERSION-$ASSET.tar.gz"
mkdir -p ~/.local/bin
install -m 755 "agents-managerd-$VERSION-$ASSET/agents-managerd" ~/.local/bin/
agents-managerd serve   # ~/.local/bin が PATH に含まれていることを確認してください
```

macOS では初回のみ `xattr -d com.apple.quarantine ~/.local/bin/agents-managerd` が必要な場合があります。

**方法 3：ソースからビルド**（`herdr`・Go・Bun・Python 3 が必要）

```bash
git clone https://github.com/Eden-Sun/agents-manager.git
cd agents-manager
bash scripts/ops/go-daemon-build.sh --build-web  # Web UI をビルドして Go daemon に埋め込み
./target/release/agents-managerd-go serve
```

起動後、ブラウザで **http://127.0.0.1:7788** を開きます（自動サインイン。新規インストールでは `127.0.0.1` のみで待ち受けるため、スマートフォンや別端末から接続する場合は **Settings → Hosts → Allow other devices to connect** を有効にし、表示されたアドレスをコピーしてください）。**Add Project** → **Add Bot** を選べばチャットを始められます。

## Windows

**Go 版 daemon は Windows 11 x64 上でネイティブに動作し、Web UI を提供します。** v0.6.0 の zip に含まれる実行ファイルは未署名です。パッケージ化の前に CI でスモークテストを実行します。実機での検証は限られています。

1. `winget install --id Herdr.Herdr -e` で [Windows 版 herdr](https://herdr.dev/docs/windows-beta/) 0.9.5 以降をインストールし、agent CLI も 1 つ以上インストールします。
2. [Releases](https://github.com/Eden-Sun/agents-manager/releases) から `agents-managerd-v0.6.0-windows-x64.zip` をダウンロードして展開します。
3. `agents-managerd.exe` をダブルクリックします（SmartScreen にブロックされたら「詳細情報 → 実行」）。ブラウザで **http://127.0.0.1:7788** が開きます。コンソールウィンドウを閉じると daemon も停止します。起動時に、見つからない herdr／CLI とインストールコマンドを表示します。不足していても起動は続きます。データは `%APPDATA%\agents-manager` に保存し、あなたの Windows アカウントだけが読み取れます。

プレビュー、SSH リモートホスト、ワンクリック更新、共有フォルダー、管理対象の子 agent、bot への通話、音声会議は、Windows ではまだ使えません。すべての機能が必要な場合は、WSL2 内で Linux のクイックスタートに従ってください。制限の一覧と問題の報告方法は [Windows ガイド](docs/README-windows.md) を参照してください。

## データとセキュリティ

- 設定と履歴は `~/.config/agents-manager/` に保存されます（`AM_DATA_DIR` で変更可能）。リモートプロジェクトのチャット履歴もここに保存され、作業ファイルは各ホストに残ります。
- 同ディレクトリの `ui-token` は Web UI の全権限を持つため、厳重に管理してください。
- 新規インストールでは `127.0.0.1` のみで待ち受けます。LAN や Tailscale 経由でスマートフォンを接続するには、**Settings → Hosts → Allow other devices to connect** を有効にし、表示されたアドレスをコピーしてください。**接続できる端末はパスワードなしで全権限を得ます。** 設定は即時に反映され、既存の Linux／macOS のスタンドアロン版はアップグレード後も外部接続を維持します。
- 課金を伴う外部機能（Claude、OpenAI、Gemini、Meta の各 API、メッセージ翻訳）と共有機能は、明示的に有効化するまでオフです。
- Web Push は各ブラウザベンダーのプッシュサービスを経由します（本文は暗号化されますが、送信メタデータはサービス側から見えます）。

## 開発

```bash
scripts/check.sh changed    # origin/main との差分のみ検証
./target/release/agents-managerd-go serve  # daemon (:7788)；Vite (:5173) は別途 (cd web && bun run dev)
```

詳細は [`docs/FRONTEND.md`](docs/FRONTEND.md)、[`docs/AGENT-VERIFY.md`](docs/AGENT-VERIFY.md)、[`docs/BUILD-CACHE.md`](docs/BUILD-CACHE.md) を参照してください。

## 最初は Rust、その後 Go に移行した理由

AG Man の daemon は、2026-09-05 の最初のコミットから Rust で書かれていました。Rust のおかげで Web UI を内蔵した単一の実行ファイルで配布でき、状態の処理漏れもコンパイル時に検出できました。

コードが約 45 万行に増えると、ビルドがボトルネックになりました。このリポジトリでは多数のエージェントがそれぞれの worktree で並行して開発しており、ビルドのたびに時間、メモリ、ディスク容量を消費します。大きな async 関数によるスタックオーバーフローも繰り返し修正していました。

daemon の処理の大半はソケット、子プロセス、SQLite の待ち時間なので、Rust の実行速度は必要ありませんでした。同じ 16 コアのマシンで、daemon のフルビルドは Rust の約 7 分から Go の約 30 秒に、ビルド時のメモリ使用量のピークは約 3.4 GB から 1 GB に減りました。Rust の数値は過去の記録によるため、差はおおよその目安です。

その代わり、Go のコンパイラが検出できる誤りは少なくなります。その一部を `go vet`、`staticcheck`、`exhaustive`、競合検出テストで補っています。

Go 版は 2026-12-07 に着手し、2026-12-12 に本番環境を引き継ぎ、2026-12-21 に v0.4.0 としてリリースしました。最後の Rust 版は [`rust-legacy`](https://github.com/Eden-Sun/agents-manager/tree/rust-legacy) ブランチに残しています。

## ドキュメント

| ドキュメント | 内容 |
|---|---|
| [`docs/SPEC.md`](docs/SPEC.md) | 全体の動作仕様（bot、hook、ホスト、クォータ、アカウント、エキスパートモード、スケジュール） |
| [`docs/API.md`](docs/API.md) | HTTP / WebSocket API |
| [`docs/HOOK.md`](docs/HOOK.md) | 各 CLI の hook による応答通知 |
| [`docs/UI-DECISIONS.md`](docs/UI-DECISIONS.md) | 確定済みの UI 設計判断 |
| [`docs/PACKAGING.md`](docs/PACKAGING.md) | daemon のパッケージングとインストール |
| [`docs/README-windows.md`](docs/README-windows.md) | Windows 11 x64 のセットアップ手順、スマホ接続、更新、制限事項、トラブルシューティング |

## ライセンス

[MIT](LICENSE)
