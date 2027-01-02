# AG Man：スマートフォンから coding agent を動かす

[English](README.md) | [繁體中文](README.zh-TW.md) | [简体中文](README.zh-CN.md) | 日本語

**AG Man は自分のパソコンで動かす Web アプリです。Claude Code や Codex などの coding agent を、どのデバイスからでも開けるチャットにします。**

```mermaid
flowchart TD
  P["スマートフォン"] --> AG["AG Man<br/>自分のマシンで動く<br/>1 つの Web ページ"]
  D["パソコン"] --> AG
  AG --> A["Claude Code bot<br/>アカウント A<br/>自分のマシン"]
  AG --> B["Claude Code bot<br/>アカウント B<br/>自分のマシン"]
  AG --> C["Codex bot<br/>アカウント C<br/>別のマシン（SSH）"]
```

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/en/desktop-light.png" alt="デスクトップ画面：左にプロジェクトと bot 一覧、中央にチャット、上部にクォータバー、右に outbox" /></td>
    <td width="24%"><img src="docs/screenshots/readme/en/mobile-light.png" alt="スマートフォン画面：同期されたチャット、クォータチップ、bot 切り替え、緑の通話ボタン" /></td>
  </tr>
</table>

> スクリーンショットは内蔵モックバックエンド（`VITE_MOCK=1`）を使用しています。アカウント、bot、メッセージはデモデータです。

## なぜ AG Man を使うのか

いくつかの agent に作業を任せて、席を離れます。1 つは終わり、1 つは質問への返事待ち、もう 1 つは行き詰まっています。それに気づくのは 1 時間後、パソコンに戻って該当する端末ウィンドウを探し当てたときです。

1 つの端末で動くのは 1 社の CLI、ログインも 1 つです。Claude と Codex に同じ仕事をさせるには、自分でつなぐ仕組みを作らない限り、ウィンドウの間をコピーして貼り付けることになります。アカウントが増えると、どれにクォータが残っているかも自分で覚えておかなければなりません。

```mermaid
flowchart TD
  subgraph BF["これまで：机の前で"]
    Y1["机の前のあなた"] --> T1["端末 1<br/>Claude Code"]
    Y1 --> T2["端末 2<br/>Claude Code"]
    Y1 --> T3["端末 3<br/>Codex"]
  end
  subgraph AF["AG Man：どこからでも"]
    Y2["スマホを持つあなた"] --> W["AG Man"]
    W --> B1["Claude Code"]
    W --> B2["Claude Code"]
    W --> B3["Codex"]
  end
  T2 ~~~ Y2
```

### 1. すべての agent をスマートフォンから操作

Web ページを 1 つ開くだけで、接続済みのどのマシンで動いていても、AG Man の agent がすべて見えます。作業中か、終わったか、返事を待っているかがひと目で分かります。次の作業を頼む、答えをタップする、間違った方向に進んだ agent を止める、といった操作ができます。席を離れている間も、agent はパソコンで動き続けます。

- bot が対応を必要としたとき、または星を付けた主力の bot があなたの頼んだ作業を終えたときに、プッシュ通知が届きます。通知には bot とプロジェクトの名前が表示され、タップするとそのチャットが開きます。
- 入力はキーボードでも音声でもできます（音声入力には OpenAI または Gemini の API キーが必要）。Claude bot に電話をかけ、作業をさせながら話すこともできます（[必要な条件](#call-requirements)）。

スマートフォンは、自分の LAN または Tailscale 経由でパソコンに接続します。先に **Settings → Hosts → Allow other devices to connect** を有効にし、[セキュリティの注意](#security)を確認してください。接続にパスワードはありません。この設定で得られるのは `http` のアドレスです。プッシュ通知とマイクには HTTPS が必要で、たとえば `tailscale serve` を前段に置きます。iPhone ではページをホーム画面に追加する必要もあります。

### 2. 端末を見張らなくていい

agent はそれぞれ、メッセージアプリの連絡先のようなチャットになります。文字を打ち、ファイルを添付するだけです。質問や、CLI がそれでも求める確認は、タップできるカードになり、返信は整形された文章で、引用もできます。プロジェクトや agent の追加、ログイン、モデルの切り替えも同じ Web ページでできます。裏側で動くのは本物の CLI で、端末の画面もタップ 1 つで見られます。

端末で困っていたことと、AG Man でのやり方：

| 端末では | AG Man では |
|---|---|
| 長い文や複数行の入力が面倒で、スマートフォンではなおさら | 普通の入力欄にスマートフォンのキーボードで打つか、音声で入力。下書きは保存され、別のデバイスで続きを書けます |
| 待たせたメッセージは、そのウィンドウでしか見えない | 作業中でもメッセージを 3 件まで待たせておけ、どのデバイスからも見えます |
| 画像を貼れるかどうかは端末アプリ次第 | 画像やファイルを貼り付けるか添付 |
| agent が作ったファイルはそのマシンのフォルダーの中 | あなた向けに作ったファイルはチャットの横に 1 時間表示。Web ページ、PDF、画像をプレビューするか、ダウンロード |
| どの話のことか、自分で打ち直す | 特定のメッセージに返信するか、一部を引用 |
| よい案ややり残しがスクロールで流れていく | メッセージの **Track** を押して、フォローアップの一覧に残す |
| 前の時点に戻るには、ショートカットかコマンドの後にメニューから選ぶ（Claude Code はファイルも戻せる） | 自分の以前のメッセージで巻き戻しを押す（Claude Code と Antigravity。ファイルは元に戻りません） |
| 質問には矢印キーと数字キーで答える | 答えをタップ |
| どれが終わったか、ウィンドウを順番に見て回る | 1 つの一覧に全 agent が未読マーク付きで並び、星を付けた bot が終わるとスマートフォンに通知 |
| 先週の話を探すには、どのセッションだったか覚えておく必要がある | 全 bot を一度に検索し、その言葉が出てくるチャットを確認 |
| ウィンドウを閉じると、再開するまで作業が止まる | ページを閉じても agent は動き続け、戻れば履歴も残っています |
| 止めるにはショートカットキーが必要 | **Interrupt** を押す |

AG Man のインストール時と、ときどきの再ログインには、端末が必要になることがあります。

### 3. アカウントやモデルが違う agent 同士で頼み合える

Claude Code に変更の計画を頼み、Codex に書かせ、もう 1 つのアカウントの Claude にレビューさせる、といった使い方ができます。agent 同士が直接作業を渡し、結果はそれぞれのチャットに返ってくるので、自分でコピーして貼り付ける必要はありません。プロジェクトをエキスパートモードにしてマネージャー bot を置けば、作業の割り振りもアドバイザーへの相談も任せられます。

```mermaid
sequenceDiagram
  participant M as マネージャー bot<br/>Claude Code<br/>アカウント A
  participant E as 実行者 bot<br/>Codex<br/>アカウント C
  participant V as アドバイザー bot<br/>Claude Code<br/>アカウント B
  M->>E: 1. ログインページを作って
  E-->>M: 2. 結果
  M->>V: 3. これは安全？
  V-->>M: 4. 助言
```

- **モデルとサブスクリプションを自由に組み合わせる。** 各 agent（ここでは **bot** と呼びます）は、それぞれの CLI、アカウント、モデル、effort レベルを持ちます。自分で選べて、後から変更もできます（変更によっては bot が再起動します）。ログインはアカウントごとに別です。
- **依頼と結果。** AG Man が依頼を届け、相手が作業中なら順番待ちにし、答えを持ち帰ります。双方のやり取りを読めます。
- **対応する bot。** Claude Code、Codex、Antigravity、Muse Code の bot は、依頼することも答えることもできます。Grok bot は答えられます。Grok bot からの依頼も同じ仕組みですが、実際に使った例はまだありません。Claude と OpenAI の API bot は、アドバイザーとして答えます。
- **補助の agent。** エキスパートモード以外では、bot が別の種類の CLI や別のアカウントで補助の agent を起動し、完了の知らせを受け取ることもできます。

誰が誰に頼めるかは、プロジェクトのモードで決まります。bot 同士の依頼には Linux、macOS、または WSL2 が必要で、ネイティブの Windows ではまだできません。

<a id="主な機能"></a>

## そこから広がる機能

**bot のチーム**
- **エキスパートモード**：マネージャー bot にプロジェクトを任せます。実行者に作業を割り振り、アドバイザーに相談し、実行者の選択式の質問にあなたの代わりに答えることもできます。Codex や Claude のメンバーを fork し、文脈を引き継いだメンバーを増やすこともできます。
- **クラスタ**：同じ構成の実行者をまとめると、手が空いていてクォータも残っている 1 つに作業が渡ります。
- **ワークモード**：オンにすると、作業中、エキスパートモードのプロジェクトで待機中のアドバイザーを保温します。2 時間あなたのメッセージがなければ自動でオフになります。
- bot が起動した補助の agent は、サイドバーでその bot の下に表示されます。全体を見回るスーパーバイザー bot も任意で置けます。

**アカウントとクォータ**
- 1 本のバーに、全アカウントのサブスクリプション残量とリセット時刻、Anthropic、OpenAI、Gemini の API 残高（推定値の場合あり）を表示します。
- Identities ページで、独立したアカウントの追加とログインができます。
- Antigravity の Claude／GPT クォータは独立したバーです。週次クォータのリセットは自動で確認され、新しいウィンドウが開きます（ID ごとに無効化可能）。Codex のリセットが予告されると、カウントダウンを表示します。

**チャット**
- ターンの実行中でも、メッセージを 3 件まで待たせておけます。Claude Code、Codex、Grok の bot を fork すると、文脈を引き継いだ新しい bot で続けられます。Antigravity bot の巻き戻しは、AG Man が起動したものに限られます。
- 音声入力は言語を選べます（OpenAI または Gemini API、相互に予備として利用可能）。返信を繁体字中国語に翻訳することもできます（Claude、OpenAI、Gemini API）。
- Codex が「f2 to view」の奥に隠している警告も、チャットに表示します。

**音声**
- **通話**：Claude Code 自身の `/voice call` を使って Claude bot と話します（[必要な条件](#call-requirements)）。
- **会議**：bot が音声会議に参加できます。現時点で対応する Web 会議サービスは 1 つだけで、Google Meet、Zoom、Microsoft Teams は使えません（[必要な条件](#meeting-requirements)）。

**ファイルとプレビュー**
- 各 bot には、あなた向けに作ったファイルを置く **Outbox** があります。Web ページはプレビューでき、画像はチャットに表示されます。**File shelf** はファイルをブラウザに 30 分間保管し、どの bot へのメッセージにも添付できます。
- bot のローカル開発サーバーをチャットの横に表示します。デスクトップでは AG Man 自体をスマートフォンや iPad のサイズで確認でき、画面キーボードも再現できます。
- スマートフォンでは、ダブルタップでスクリーンショットを撮り、切り抜きや枠の書き込みをして File shelf に置けます。
- **共有リンク**：制限付きまたは信頼済みの bot を、専用の入口からチームメンバーに使ってもらえます。

**マシンと保守**
- SSH 経由でほかの Linux や Mac でも bot を動かせます。各マシンのメモリと CPU の使用率はサイドバーに表示されます。
- 作業を単発、一定間隔、毎日（1 日に複数回も可）、毎週でスケジュールでき、実行履歴も残ります。毎日・毎週のものは台湾の祝日を除外できます。
- 使っていない bot はスリープし、文脈を保ったまま再開します。主力の Claude、Codex、Antigravity bot は保温され、文脈が大きくなると自動で圧縮されます。30 万トークンで案内が出ます。
- herdr と各 agent CLI をワンクリックで更新できます。AG Man が新しい版に切り替わると、再読み込みの前に変更点を表示します。ソース版の自動更新は、スマートフォンの使用中や通話中は待機します。
- スケジュールの結果とクォータ切れもプッシュ通知で届きます。画面を見ている間は鳴りません。
- 他の agent を巻き込む広範囲な `pkill`／`killall` は、内蔵ガードが止めます。

デスクトップ、iPad（縦・横、Apple Pencil ホバープレビュー対応）、スマートフォンに対応し、UI は英語と中国語です（Settings → Display）。詳細な仕様と制限は [`docs/SPEC.md`](docs/SPEC.md) をご覧ください。

## ほかのツールとの比較

2027-01 時点の、各プロジェクトの公開ドキュメントに基づく比較です。実際のインストールやテストはしていません。「記載なし」はドキュメントで見つからなかったという意味で、できないという意味ではありません。どの製品も変化が速いため、各サイトで確認してください。

|  | **AG Man** | [Orca](https://github.com/stablyai/orca) | [CLI Agent Orchestrator](https://github.com/awslabs/cli-agent-orchestrator) | [Sozoro](https://github.com/K9i-0/sozoro)（旧 CC Pocket） | [Claude Code Remote Control](https://code.claude.com/docs/en/remote-control) | [Happy](https://github.com/slopus/happy) |
|---|---|---|---|---|---|---|
| **スマートフォン** | Web ページ（ネイティブアプリなし） | iOS・Android アプリ（ベータ）、Web | スマートフォン用レイアウトのある Web ページ | iOS・Android アプリ | iOS・Android アプリ、Web | iOS・Android アプリ、Web |
| **普段の端末操作** | 不要 | 不要 | サーバーの起動に必要 | セットアップ後は不要 | 起動に必要（デスクトップアプリでも可） | 不要 |
| **使える agent** | Claude Code、Codex、Grok、Antigravity†、Muse Code†、Anthropic と OpenAI の API | 任意の CLI agent | Claude Code、Codex を含む 14 種 | Codex、Claude、Antigravity、Copilot（実験的） | Claude Code のみ | Claude、Codex、Grok。ほかはベータ |
| **同じ会社の複数アカウントを同時に使う** | 可。bot ごとに 1 つ† | 一部：Codex の端末 | 記載なし | 記載なし | 一部：アカウントごとのフォルダーを手動で設定 | 可。アカウントプールもあり |
| **agent ごとのモデルと effort** | 可。各 CLI の対応範囲 | 可。主要な agent | 可。effort は一部の CLI | 可 | 可。Claude モデル | 可 |
| **agent 同士で作業を渡し、結果を受け取る** | 可。会社もアカウントもまたげる† | 可。会社をまたげる。作業者ごとのアカウント指定は記載なし | 可。会社をまたげる。アカウントは記載なし | 可。会社をまたげる。アカウントは記載なし | 一部：Claude のセッション間 | 可。会社をまたげる。アカウントも選べる |
| **役割** | マネージャー、実行者、アドバイザー、スペシャリスト† | 一部：コーディネーターとワーカー、目的を持つ bot | スーパーバイザーとワーカー。ツールの制限も可 | 一部：役割を持つ bot とワーカー | 一部：サブエージェント。チームは実験的 | 一部：担当を持つ bot |
| **クォータ表示** | 全アカウントを 1 本のバーに† | あり。多くの提供元に対応 | 記載なし | あり | 一部：ログイン中のアカウント | 個人向けアプリは記載なし |
| **クォータによる選択** | 一部：自動選択†は使い切ったアカウントを避ける。実行中の bot のアカウントは変わらない | 一部：上限で切り替える設定あり | 記載なし | 一部：自分で書くポリシーで | 記載なし | 一部：使い切るとプールの次のアカウントへ |
| **ほかのマシン** | SSH（Linux、macOS）† | SSH、Orca サーバー、クラウド VM | リモートサーバー、複数台 | マシンごとにブリッジ | 実行中の任意のマシン | リモートサーバー、runner |
| **音声** | 音声入力、Claude bot との通話†、Web 会議サービス 1 つ† | 一部：音声入力 | 記載なし | 一部：音声入力、Codex bot との通話（実験的） | 一部：端末での音声入力。デスクトップアプリとクラウドのセッションでは通話も可 | スマートフォンアプリの音声エージェント（無料の分数に上限あり） |
| **スマートフォンへの通知** | あり（Web Push） | あり | 一部：プラグイン経由 | あり | あり | あり |
| **接続** | 自分のネットワークか Tailscale。中継なし | 自分のマシン。中継は任意 | セルフホスト | セルフホスト。中継なし | Anthropic 経由 | 暗号化された中継または直接接続 |
| **ライセンス** | MIT | MIT | Apache-2.0 | MIT | プロプライエタリ | MIT |

† ネイティブの Windows では制限があるか、使えません。[Windows](#windows) を参照してください。

**ほかのツールのほうが充実している点。** AG Man にはネイティブのスマートフォンアプリも内蔵の中継もないため、外出先では Tailscale などが必要です。コードエディタ、diff ビューア、worktree 管理もありません（Orca と Sozoro には diff レビューと worktree があります）。対応 agent の数は Orca と CLI Agent Orchestrator のほうが多くなります。実行中の bot は、クォータを使い切っても別のアカウントには移りません。ほかのデバイスからの接続を許可すると、AG Man に到達できるデバイスはパスワードなしで全権限を得ます。

### AG Man と herdr

AG Man は [herdr](https://herdr.dev) の上で動き、herdr が必須です。herdr は agent を端末の中で動かし続け、プログラムから操作できるようにします。AG Man はそれをチャットアプリにし、アカウント、クォータ、役割、そして依頼元に返ってくる結果を加えます。

| herdr が提供するもの | 自分で補うもの | AG Man が加えるもの |
|---|---|---|
| 切断しても動き続ける端末 | 端末で読み、入力する | agent ごとのチャット。答えはタップで選ぶ |
| SSH アプリ経由でのスマートフォン利用 | スマートフォンアプリや Web ページはない | スマートフォン、タブレット、デスクトップ共通の Web ページとプッシュ通知 |
| どの agent が作業中、停止中、完了かの表示とデスクトップ通知 | 誰が何を頼んだかの記録はない | メッセージの順番待ち、履歴、送達の確認 |
| agent の起動、指示、待機、読み取りのコマンド | 受け渡しの流れは自分か agent が組む | 結果が依頼元に返る依頼。会社もアカウントもまたげる |
| agent に名前を付ける | 役割の記載なし | エキスパートモードとクラスタ |
| 任意の CLI オプションで agent を起動 | アカウント、モデル、クォータの画面は記載なし | bot ごとのアカウント、モデル、effort と、全アカウントのクォータバー |
| 再起動後に対応 agent のセッションを復元 | スケジュールの記載なし | 実行履歴付きのスケジュール。待機中の bot はスリープし、後で再開 |
| 1 つの端末ウィンドウから複数の SSH マシンへ | マシンをまたぐ Web 画面はない | ほかのマシンのプロジェクトも同じページに |
| プラグインとソケット API | 音声の記載なし | 音声入力、Claude bot との通話、共有リンク、ファイルの受け渡し |

出典：[Orca docs](https://github.com/stablyai/orca/tree/main/docs/site/content/docs), [CLI Agent Orchestrator docs](https://github.com/awslabs/cli-agent-orchestrator/tree/main/docs), [Sozoro docs](https://github.com/K9i-0/sozoro/tree/main/docs), [Claude Code docs](https://code.claude.com/docs/en/remote-control), [Happy docs](https://github.com/slopus/slopus.github.io/tree/main/content/desktop), [herdr docs](https://herdr.dev/docs/how-to-work/)。

## 使用例

**外出中も作業を止めない。** bot がデータベースを変更してよいか確認するために止まると、スマートフォンに通知が届きます。タップして質問を読み、答えを選べば、bot は作業を続けます。

**別の会社のモデルに確認してもらう。** プロジェクトに Claude bot と、`reviewer` という名前の実行中の Codex bot があるとします。Claude bot にこう伝えます。

> ログインページを仕上げたら、`reviewer` に確認を頼んで、見つかった問題を直して。

Claude bot は次のコマンドで依頼を送ります。返事は Claude bot のチャットに届き、そこから作業を続けます。

```bash
herdr agent prompt reviewer --expect-result "このブランチのログインページの変更を確認して"
```

**1 つのプロジェクトで 2 つのサブスクリプションを使う。** Claude bot を 2 つ追加し、それぞれに別のアカウントを選びます。クォータバーに両方のアカウントが表示されるので、次の作業を残りの多いほうに渡せます。

## 仕組み

AG Man は軽量なローカル Go daemon（`agents-managerd-go`、ソースは `godaemon/`）で、Web UI を内蔵しています。CLI bot は自分のマシン上で動き、その端末は [herdr](https://herdr.dev) が管理します。API bot（Anthropic、OpenAI）は API キーを使って daemon 内で直接動作します。AG Man のデータは自分のマシンに保存されますが、あなたや bot がクラウドの AI プロバイダーに送った内容はプロバイダーに渡ります。

AG Man は IDE ではありません。コードエディタ、diff レビュー、git worktree 管理は提供せず、各リポジトリの慣習に従って agent が扱います。

## 対応エージェント

**すでに契約しているサブスクリプションをそのまま使えます。** Claude Code、Codex、Grok、Antigravity、Muse Code の bot は公式 CLI を動かし、自分の Claude、ChatGPT、Grok、Antigravity、Muse のプランでログインします。API キーは不要です。使った分だけ支払いたい場合は、API キーを使う `muse-claude`、`claude-api`、`openai-api` も選べます。

| kind | 概要 | 利用するもの |
|---|---|---|
| `claude` | Anthropic Claude Code CLI | 自分の Claude プラン |
| `codex` | OpenAI Codex CLI | 自分の ChatGPT プラン |
| `grok` | xAI Grok CLI | 自分の Grok プラン |
| `agy` | Google Antigravity CLI | 自分の Antigravity プラン |
| `muse` | Meta Muse Code CLI | 自分の Muse プラン |
| `muse-claude` | Claude Code CLI 経由で Meta API を実行 | Meta API キー |
| `claude-api` | Anthropic API に直結して Claude モデルを利用（CLI 不要） | Anthropic API キー |
| `openai-api` | OpenAI API に直結して OpenAI モデルを利用（CLI 不要） | OpenAI API キー |

**API bot**（`claude-api`、`openai-api`）も同じ Web ページで会話でき、料金は使った分だけプロバイダーから請求されます。プロジェクト内でのコマンド実行やファイル編集もできます。AG Man のマシン上のプロジェクトでは Linux と `bwrap`（bubblewrap）が必要で、サンドボックス内で実行します。接続済みのリモートホストではサンドボックスはなく、あなたの SSH アカウントの全権限で実行します。使い方：

- `openai-api`：「環境設定 → OpenAI API」に表示されるキーファイルにキーを保存し、API を有効にします。ターンごとのコスト上限は任意です。
- `claude-api`：「環境設定 → Claude API」でキーを貼り付けて有効にし、`config.toml` の `[claude_api.api_bot]` に `enabled = true` とターンごとのコスト上限（`max_turn_cost_microusd`、必須）を設定します。
- その後、プロジェクトにその種類の bot を追加します。

利用可能なモデルや effort レベルは各 CLI／プロバイダーのもので、対応している場合は Web UI から切り替えられます。各 CLI で複数アカウントに対応します。

## 対応プラットフォームと要件

- **macOS（arm64）**、**Linux（x86_64、arm64）**、**Windows 11 x64** に対応します（ネイティブ動作。一部機能は未対応で、すべての機能が必要な場合は WSL2 を使用）。
- **[herdr](https://herdr.dev)** — Homebrew では自動インストールされます。事前ビルドバイナリやソースビルドの場合は、先に [herdr.dev](https://herdr.dev) から `herdr` を導入してください。
- **上表の agent を 1 つ以上**：サブスクリプションでログインした CLI、または API キー。
- ソースビルド時は Go ツールチェーン（`go`）、[Bun](https://bun.sh)、Python 3 も必要です。

設定ページが各ホストを診断し、任意の補助ツール（`rtk`、`zsh`、`jq`、`gh`）が不足していれば案内します。

## クイックスタート

> **daemon や herdr を入れずに UI を先に試す：**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**アップグレード**するときは、同じデータディレクトリで v0.6.1 を起動してください。v0.6.0 からの場合、データベースは変わりません。v0.5.0、v0.4.0、v0.3.3、v0.3.2 からの場合は、最初にデータベースをバックアップし、スキーマ 129（v0.5.0）、126（v0.4.0）、122（v0.3.3）、118（v0.3.2）から 133 に更新します。古い版は更新後のデータベースを開けないため、戻すにはそのバックアップが必要です。[v0.6.1 のアップグレード手順](https://github.com/Eden-Sun/agents-manager/blob/v0.6.1/docs/releases/v0.6.1.md)を参照してください。

**方法 1：Homebrew**（macOS / Linux・`herdr` も同時インストール）

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # 停止：brew services stop agents-manager
```

ログイン時に自動起動します。サービスから見える PATH は Homebrew の `bin` と `~/.local/bin` のみのため、agent CLI が別パスにある場合はシェルから `agents-managerd serve` を実行してください。

**方法 2：事前ビルドバイナリ**（Web UI 内蔵。リリースアーカイブには `agents-managerd`、README、`LICENSE`、`THIRD_PARTY_NOTICES.md` が含まれます。`herdr` は同梱されないため、先に [herdr.dev](https://herdr.dev) から `herdr` を導入し `PATH` に通してください）。Linux 用バイナリには glibc 2.34 以降が必要です。[Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) から最新版を取得：

```bash
VERSION=v0.6.1          # Releases ページの最新タグに置き換えてください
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

**Go 版 daemon は Windows 11 x64 上でネイティブに動作し、Web UI を提供します。** Claude Code（2.1.139 以降、2.1.295 以降を推奨）、Codex、または Antigravity と組み合わせて使ってください。Grok の bot も起動できますが、広範囲のプロセス終了コマンドを止める保護はありません。Muse Code の bot は Windows ではネイティブに起動できないため、WSL2 で動かしてください。

1. [Windows 版 herdr](https://herdr.dev/docs/windows-beta/) 0.9.5 以降をインストールします：`winget install --id Herdr.Herdr -e`。
2. Claude Code、Codex、Antigravity のいずれかをインストールします。その後、**新しい** PowerShell ウィンドウを開いて一度起動し、ログインします。
3. [Releases](https://github.com/Eden-Sun/agents-manager/releases) から `agents-managerd-v0.6.1-windows-x64.zip` をダウンロードし、「ダウンロード」以外の、今後も残しておくフォルダーに展開します。
4. `agents-managerd.exe` をダブルクリックします。実行ファイルは未署名です。SmartScreen にブロックされたら「詳細情報 → 実行」を選びます。ブラウザで **http://127.0.0.1:7788** が開きます。

コンソールウィンドウを閉じると daemon も停止します。起動時に、見つからない herdr／CLI とインストールコマンドを表示します。不足していても起動は続きます。データは `%APPDATA%\agents-manager` に保存し、あなたの Windows アカウントだけが読み取れます。

インストーラー、Windows と同時の自動起動、ワンクリック更新はありません。更新するときは、ウィンドウを閉じて `agents-managerd.exe` を置き換えます。その後、動作中の Antigravity bot を再起動してください。

このほか Windows でまだ使えないのは、プレビュー、SSH リモートホスト、共有リンク、bot への通話、音声会議、Claude と Antigravity のアカウントのクォータ表示です。Windows 上の bot には `herdr` と `agm` のコマンドがないため、子 agent の起動や bot 同士の作業の依頼はできません。Claude Code、Codex、Grok の追加アカウントには Web ページからログインできますが、別の Antigravity アカウントには対応していません。すべての機能が必要な場合は、WSL2 内で Linux のクイックスタートに従ってください。

テストの範囲：どのリリースも、パッケージ化の前に CI の Windows 環境で、herdr なしで起動を確認しています。これとは別のワークフローで、Claude Code と Codex へのメッセージ送信をテストし、Antigravity の bot を起動します。どちらも実際のアカウントは使っていません。v0.6.1 は実機の Windows PC ではテストしていません。制限の一覧と問題の報告方法は [Windows ガイド](docs/README-windows.md) を参照してください。

<a id="call-requirements"></a>

## 通話に必要な条件

- 電話ボタンをタップして話すだけです。AG Man が bot の実行中のチャットで Claude Code 自身の `/voice call` を開始し、お使いのマイクとスピーカーをつなぎます。文脈、権限モード、進行中の作業はそのままです。
- 対象は、AG Man を動かしている Linux マシン上の Claude bot と、接続済みの Mac ホスト（Apple シリコン、macOS 14.2 以降）上の Claude bot です。リモートの Linux ホスト、Mac 上の AG Man から同じ Mac の bot への通話、子 agent、共有中の bot、API キーや独自の API アドレスを使う bot には対応していません。
- Linux での通話には、glibc 2.17 以降と、システムの ALSA ライブラリおよび設定ファイル（`/usr/share/alsa`）が必要です。Mac ホストには BlackHole 2ch（`brew install --cask blackhole-2ch` の後に `sudo killall coreaudiod` を実行）と、マイクおよびシステム音声録音の許可が必要です。通話中は、その Mac の既定の入力が BlackHole に切り替わります。
- マイクを使うには HTTPS（または `localhost`）で開く必要があります。通話には bot 自身の Claude ログインを使い、そのアカウントで通話できるかは Claude Code が判断します。通話はホストごとに同時に 1 件、最長 30 分です。権限の確認には画面上で答える必要があります。
- あなたと Claude の発言は、チャットと通話バーに文字で表示されます。bot の作業中は、表示が数分遅れることがあります。
- ページがバックグラウンドの間、通話は最長 10 分保留されます。接続すると、AG Man が中国語の短い挨拶を再生します（音声は接続済みの Mac が作成し、ない場合は通知音が鳴ります）。

<a id="meeting-requirements"></a>

## 音声会議に必要な条件

- 現時点で対応しているのは、AG Man が合わせ込んだ 1 つの Web 会議サービスだけです。Google Meet、Zoom、Microsoft Teams は使えません。参加時に bot が会議ページの録音と文字起こしの条項に同意するため、事前にほかの参加者に確認してください。
- まず **Settings → Voice & Translation** で、会議に参加できるプロジェクトを 1 つ選びます。選ぶまでこの機能は表示されません。会議は、自分のカレンダースクリプトが送る一覧から選びます。既定では参加して聞き、名前を呼ばれたら話します。ミュートで参加することもできます。再生されなかった回答には印が付き、最新のものはもう一度言ってもらえます。
- ほかに、通話できる bot、AG Man のマシン上の Chrome for Testing（`agent-browser install`）、ゲスト参加を許可した会議、名前と再発言の依頼の音声を作る接続済みの Mac が必要です。会議は同時に 1 件です。会議の参加者全員の発言が bot に聞こえます。

<a id="security"></a>

## データとセキュリティ

- Web ページで作成した bot は、事前に許可を求めずにコマンドを実行します。それで問題のないプロジェクトとマシンで使ってください。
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
