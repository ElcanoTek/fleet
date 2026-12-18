# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | [Deutsch](./README.de.md) | [Français](./README.fr.md) | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | [Türkçe](./README.tr.md) | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | **日本語** | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**自社インフラで運用できる汎用エージェントフリート——任意のモデルを、サンドボックス内で、予算上限付きで、自社データと連携させて実行します。**

fleet は、部門全体が安心して AI エージェントを導入するための基盤です。ローカル実行はサンドボックスで隔離され、すべてのターンは予算に対して計測され、すべての認証情報はサーバー側で保持されます。そして機能した設定はすべてバージョン管理されるため、明日もそのまま再現できます——別のメンバーのためにも、定期スケジュールでも。MIT ライセンスで自社インフラ上に構築：自社の計算資源、自社のデータ、自社のノウハウ。生産手段を自分たちの手に取り戻します。

## 実際の画面

1 つの基盤、4 つのインターフェース：**Chat で相談しながら進め、スケジュールで定期確認する Patrols を組み、ヘッドレスの Background tasks を動かし、同じ fleet をターミナルからも操作できます。** 以下の自動生成スクリーンショットは、製品版の Web アプリとターミナルクライアントを決定的なフィクスチャに対してレンダリングしたものです（[生成方法](../generating-demo-gif.md)）。

**Chat — 対話しながら作業を計画** _（自動スクリーンショット）_

![Fleet チャット UI — 担当者と売上計算を含む 6 週間の顧客キックオフ計画](../screenshots/web/chat.png)

**Patrols — スケジュールに従って定期確認するチャット** _（自動スクリーンショット）_

![Fleet Patrols — 平日スケジュールで案件の進捗と支出を確認するチャット内定期パトロール](../screenshots/web/patrols.png)

**Background tasks — チャット不要のヘッドレス実行** _（自動スクリーンショット）_

![Fleet バックグラウンドタスク — エージェントスロット、タスク数、待機中タイマー、スケジュール実行](../screenshots/web/orchestrator.png)

**ターミナルチャット（`fleet chat`）— 同じ fleet をシェルから操作** _（自動スクリーンショット）_

![Fleet ターミナルチャット — TUI 上で表示されるスケジュールタスク失敗のトリアージ](../screenshots/tui/chat.png)

その他：[自動スクリーンショット一覧](../screenshots/)。

## 目次

- [実際の画面](#実際の画面) · [なぜ fleet なのか](#なぜ-fleet-なのか) · [すぐに使える充実の機能](#すぐに使える充実の機能) · [信頼のための設計](#信頼のための設計統制され監査可能な委任) · [アーキテクチャ概要](#アーキテクチャ概要) · [標準規格](#標準規格)
- [クライアント設定バンドル](#クライアント設定バンドルポータブルなエージェント資産) · [開発](#開発) · [デプロイ](#デプロイ) · [fleet の運用](#fleet-の運用) · [ドキュメント](#ドキュメント)
- [Elcano による開発](#elcano-による開発商用サポート) · [コントリビューション](#コントリビューション) · [謝辞](#謝辞) · [ライセンス](#ライセンス)

## なぜ fleet なのか

チームが毎回同じエージェントのレシピ——同じプロンプト、同じ接続ツール、同じガードレール——を繰り返し使っているなら、fleet はそれらを標準化するための場所です。

- **任意のモデル。** fleet は独自のネイティブエージェントループを実行し、単一ベンダーに固定せず**タスクごとに最適なモデル**を選べます。誰にデータを見せるかを**モデル層**でタスク単位に決定でき、明日いつでも切り替えられます。

- **デフォルトでサンドボックス隔離。** モデルが生成するローカル実行——bash、Python、ファイル I/O——はすべてサンドボックス内で動作します（デフォルトはルートレス Podman、または一時的な Kubernetes Pod）。**これを迂回する近道はありません。** MCP 呼び出しは文書化されたホスト側ブローカーの例外として専用のブローカーサブプロセスで実行されるため、認証情報がサンドボックスやモデルコンテキストに入ることは決してありません（[ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)）。

- **1 行の設定で 2 段階の隔離レベル。** `sandbox.runtime: kata`（または `libkrun`）を設定すると、すべてのサンドボックスコンテナが**専用の KVM マイクロ VM**（ターンごと / スケジュール実行ごと / 永続 REPL 会話ごと）になります。突破にはコンテナ脱出ではなくハイパーバイザーの CVE が必要になり、起動時にフェイルクローズドの事前検証が行われます。[`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md)。

- **コストを制御可能。** ターンごとのコストおよびトークンの**上限**、反復回数上限、タイムアウトは、単なる目安ではなく強制適用されます。暴走ループが起きても上限付きの 1 ターン分で止まり、青天井の請求にはなりません。

- **自社データと接続。** fleet は [MCP](#標準規格) に対応しています。デプロイ単位のコネクタカタログ、ホスト側で仲介されるマルチアカウント認証情報、タスクごとのツール選択、ユーザーごとのホスト型 MCP 接続を備えています。

- **設定をパッケージ化。** ペルソナ、プレイブック、スキル、コネクタ、ブランディング、デフォルトモデルはバージョン管理された**クライアント設定バンドル**（後述）に収められます——一度標準化すれば、どこでも再利用できます。

- **MIT ライセンスかつ高い可観測性。** すべてのターンについて構造化されたオブザーバーイベント（ツール呼び出し、結果、トークン数、コスト）を記録するため、エージェントが何をしていくらかかったかを常に把握できます。

## すぐに使える充実の機能

fleet は導入初日から実戦投入できます。本来なら自前で組み合わせる必要があるプラットフォーム機能が一通り組み込まれ、テストされ、同じコアで統制されています。

- **2 つの信頼クラスを備えた MCP コネクタライブラリ。** バンドル独自のコネクタは（モデルが生成するサンドボックスコードではなく）固定のホスト側ブローカー操作として動作します。さらに、**数百もの検証済みベンダー提供ホスト型 MCP サーバー**（GitHub、Google、Notion、Slack、Stripe、X、OpenRouter、Hugging Face、AWS など）の厳選ディレクトリからワンクリックの OAuth で接続可能。それぞれに *Bundled* か *Third-party* のバッジが明示されるため、利用者は何に同意するのかを明確に把握できます（[`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)）。「この REST エンドポイントを呼ぶだけ」という用途には、MCP サブプロセス不要のインライン `http_tools` が対応します。
- **単なる cron ラッパーではない本格的なスケジューラ。** 飢餓防止機能付き優先度キュー、一時的エラーのみを対象としたバックオフ付きリトライ、SLA トラッキング、デッドレター＋リプレイ、タスクごとのサンドボックス制限、構造化 JSON 出力（`output_schema`）、ライブ SSE 実行ストリーム、バッチ/インポート/エクスポート、実行予定（Upcoming-runs）ビューを備えています。全設定項目とデフォルト値：[`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md)。
- **自社エコシステム向けの自動化サーフェス。** 型付き API キーと OpenAPI 仕様の HTTP API により、CI、cron、ボット、他のタスクから統制されたエージェントジョブを投入・取得できます（[`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)）。インバウンド HMAC Webhook やメールトリガーで処理を起動し、完了時には署名付き Webhook・メール・ブラウザプッシュで通知します。
- **信頼できるメモリ。** 型と出所（プロベナンス）を持つユーザーメモリ。承認ゲート付きの書き込み、ピン留め／リタイアのライフサイクル、人間の確認を伴う上書き更新に対応します（[`docs/MEMORY.md`](../MEMORY.md)）。
- **チーム向け機能。** 共有指示・厳選コネクタ・共有メモリを備えたプロジェクト／スペース、チーム RBAC、読み取り専用共有リンク、会話の分岐、会話ラベル。
- **エージェントの品質ゲート。** スケジュール実行の結果を成功とみなす前にタスク要件と照合して再チェックするオプションの終了時ベリファイア（フォールバックまたはベリファイアモデルが設定されている場合に有効、[`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)）、実行ごとのエラー分析、オプションの PII マスキング。
- **3 つのワークフローとターミナルクライアント。** **Chat**（*対話で進める*）、**Patrols**（ガイド付き Patrol Launchpad または `chat_patrol` による*スケジュール定期確認チャット*）、**Background tasks**（*チャットなしの自動実行*）、そしてフル機能のターミナルクライアント（`fleet chat`）——すべてが同じ統制 API 上の薄いビューとして動作します。
- **18 の組み込み UI 言語と完全な RTL 対応。** Web UI は英語、スペイン語、ポルトガル語、ドイツ語、フランス語、イタリア語、オランダ語、ポーランド語、トルコ語、ロシア語、ウクライナ語、ヒンディー語、ベンガル語、簡体字中国語、日本語、韓国語、アラビア語、ヘブライ語の 18 言語に標準対応し、アラビア語とヘブライ語では右から左（RTL）レイアウトを標準サポートします。

## 信頼のための設計：統制され監査可能な委任

エージェント導入の難しさはもはや技術ではなく、人間の側にあります。*本当に仕事ができるのか、信頼できるのか、コントロールを委ねても大丈夫なのか？* fleet は口約束ではなくエンジニアリング——サンドボックス、予算、承認、証跡——でそのすべてに答えます。

**再現性をもって仕事をこなせるか？** プロンプト、ペルソナ、プレイブック、スキル、コネクタ、デフォルトモデルといったエージェント設定全体が**バージョン管理されたバンドル**（通常の git リポジトリ）であるため、一度うまくいった構成を次回も、別の担当者でも、定期実行でもそのまま再現できます。すべてのターンは構造化された**オブザーバーイベント**（各ツール呼び出し、結果、トークン、コスト）をストリーミングするため、最終回答だけでなく実行トレースから成果を評価できます。

**このタスクを任せて信頼できるか？** コスト上限、トークン上限、反復上限、タイムアウトといった実際に作動する制限と、永続化されたターン単位の監査証跡を備えています。fleet は実行をエンドツーエンドで掌握しており、観測しかできない自律実行エージェントは存在しないため、ログには実際に実行された内容が正確に記録されます。

**コントロールを委ねても安心か？** エージェントに直接的な権限はありません。モデルが生成したローカルツール呼び出しはすべてホストポリシー下のサンドボックス（オプションで KVM マイクロ VM）を経由し、認証情報はホスト側に留まります。機密操作では**デフォルト拒否の許可／拒否カード**が表示され、スコープ付きセッションルール（ツール別または引数パターン別）、リスト引数の絞り込み付きグループ承認、人間が明示的に切り替える会話単位の **Auto-approve**（`⚡`）スイッチを利用できます（ワークスペース全体への適用やモデルによる自己昇格は不可。外部宛てメール送信、ハンドラー専用承認、`critical_tool_no_session_approval` ツールは引き続き明示的な承認カードが必要です）。**Patrols**（`chat_patrol` — Patrol Launchpad またはチャット内 Patrol バーから定期スケジュールやワンショットタイマーで動作するチャット）は、チャットの履歴・ワークスペースファイル・Python 状態・コネクタを保持し、会話オーナーのみを宛先とするダイジェストメールを事前承認し、未承認の機密操作は 24 時間有効な承認カードで保留して承認後ただちにパトロールターンを再開します（[`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md)、[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)）。ヘッドレスのバックグラウンドタスクはフェイルクローズドのまま——デフォルトでネットワーク遮断され、終了時ベリファイアが備わります（[`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)）。プロセス外 MCP アドレス空間境界は、バンドル MCP サーバー、インライン HTTP ツール、実行単位のホスト型 MCP クライアントに対して有効です。明示的なリモート MCP OAuth／コネクタ HTTP エンドポイントは親プロセス側のコントロールプレーンコードに留まります（[ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)）。なお、バンドル自身のホスト側 MCP サーバーは設計上ブローカー経由で認証情報を受け取るため、バンドルへの書き込み権限は本番環境へのアクセス権限と同等に扱ってください（[`SECURITY.md`](../../SECURITY.md)）。

## アーキテクチャ概要

単一の `fleet` プロセスが、**インタラクティブなリアルタイムチャット**（SSE でストリーミング）と定期的なバックグラウンドエージェントタスクのための**スケジューリングエンジン**の両方を実行します。どちらも**1 つの**統合エージェントランタイム（`internal/agentcore`）で駆動され、ツール呼び出しは**同じ**サンドボックス（デフォルトはホスト上のルートレス Podman、`FLEET_SANDBOX_BACKEND=kubernetes` 指定時は一時 Pod）で実行されます（[ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)）。

## 標準規格

fleet はオープンプロトコルの上に構築されています。

- **[MCP](https://modelcontextprotocol.io)** — コネクタカタログ（stdio + HTTP）およびホスト型 MCP サーバー向けのユーザー別 OAuth（[ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)）。
- **[Agent Skills](https://github.com/anthropics/skills)** および **[Agent Plugins](https://agent-plugins.org)** — バンドルの `skills/` と `plugins/` から読み込まれるパッケージ化機能（[`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)）。
- **[A2A](https://a2a-protocol.org)** — fleet をエージェントとして呼び出す、またはリモートの A2A エージェントに委任する機能。デフォルトは無効（`FLEET_A2A_ENABLED`）（[`docs/A2A.md`](../A2A.md)）。
- **[ACP](https://agentclientprotocol.com)** — `fleet acp` により、ACP クライアント（Zed、JetBrains、Neovim、Emacs）から統制された fleet ターンを駆動できます。Buzz とは fleet 本体とは別のアダプタである [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge) を介して連携します（[`docs/ACP.md`](../ACP.md)）。
- **OpenAPI 3.1** — オーケストレーター HTTP API（[`docs/openapi.yaml`](../openapi.yaml)）はルーターとルートカタログから生成され、Web アプリの型もそこから生成されます。ドリフトが発生すると CI が失敗します（[`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)）。チャット系ルートは [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md) に記載されています。

## クライアント設定バンドル：ポータブルなエージェント資産

fleet 本体には顧客固有のコンテンツが**一切含まれていません**。エージェントの振る舞いを定義するすべての要素は、fleet のデータベースやバイナリの中ではなく、自社で所有する**クライアント設定バンドル**——通常の git リポジトリまたはディレクトリ（`FLEET_CLIENT_CONFIG_DIR`）——に格納されます。

- **`manifest.yaml`** — ブランディング、デフォルトモデル、MCP カタログ、ツールポリシー、サンドボックス設定
- **`system_prompts/`**、**`personas/`**、**`protocols/`** — ベースプロンプト、エージェントプロファイル、プレイブック
- **`skills/`** および **`plugins/`** — [Agent Skills および Agent Plugins](#標準規格)
- **`mcp/`** — 独自の MCP コネクタ（+ `requirements.txt`）
- **`sandbox/Containerfile`** — ツール呼び出しが実行される厳密なコンテナイメージ定義

これらのファイルには自社業務の実際の進め方が表現されているため、完全な所有権を持つことが重要です。バージョン管理されオープンプロトコルに基づいているため、チームごとにフォークしたり、組織間で共有したり、別の MCP 対応プラットフォームへ移行したりと自由に持ち運べます。仕様：[`config/default/README.md`](../../config/default/README.md)。

始め方は 3 通りあります。**そのまま起動**（リポジトリ内蔵の汎用バンドル——まず試すのに最適）、**公開テンプレートをフォーク**（単一ホスト向け [`example-config`](https://github.com/ElcanoTek/example-config)、クラスタ向け [`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)——両者は親子ではなく並列のテンプレート）、または**自社のプライベートリポジトリを指定**（クローン用に読み取り専用の fine-grained PAT がホストに必要）。`bootstrap --client-config <git-url[#sha-or-tag]|path>` でセットアップできます。**本番環境では必ず ref（SHA またはタグ）を固定してください**——バンドルはホスト側でサービス権限により実行されるため（[`SECURITY.md`](../../SECURITY.md)）、バンドルの変更は暗黙の pull ではなく運用者の意図的な操作であるべきです。

## 開発

```
make build      # ./... のコンパイルチェックと ./fleet の生成
make test       # タグ付き Go テストスイート
make lint       # golangci-lint、ruff、マイグレーション＋ワークフロー／シェル lint
make ci-local   # 高速 PR ゲート（Go + Web）のローカル実行
```

完全なビルド／テスト手順（Postgres を用いる Go テストスイート、Web アプリ、Playwright E2E テスト）およびディレクトリ構成については [`AGENTS.md`](../../AGENTS.md) を、クローンから最初のターン実行までの手順は [`ONBOARDING.md`](../../ONBOARDING.md) を参照してください。

### 単一タスクのローカル実行（`fleet task run`）

`fleet task run` は、サーバーもデータベースも不要で、**単一のタスク YAML** をローカルで最後まで実行します。本番スケジューラと**まったく同じ統制ランタイム**（サンドボックスおよび認証情報ブローカリングを含む）を通るデバッグ用エントリポイントであり、別系統の実行パスではありません。

```
fleet task run --log out.json path/to/task.yaml               # 統制ランタイムで単一タスクを実行
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # または：サンドボックスイメージをビルドし、分離ワークスペースでログを追跡
```

タスクスキーマについては [`docs/examples/local-task.yaml`](../examples/local-task.yaml)（スケジュールタスク作成形式の薄いミラー）を参照してください。

## デプロイ

fleet は**単一の垂直スケールホスト**上で**1 つの** `fleet` プロセスとして動作します。同じプロセスがバイナリに組み込まれた React SPA である Web UI とその `/api/*` ルートを提供し、チャットおよびオーケストレーターのバックエンドをプロセス内で直接呼び出します（[ADR-0091](../adr/0091-go-serves-the-browser-tier.md)）。前面の Caddy が TLS を終端し、公開 `/v1` API（および `/api-info`、A2A エージェントカード、`/triggers/*`、`/webhooks/*`）をそれらのバックエンドへ直接ルーティングします。単一ホスト設計は意図的なものです——クラッシュリカバリは単一オーナーの DB リースを使用し、ワーカー上限はプロセス内セマフォで制御されるため、レプリカを増やすのではなくより大きなホストへスケールアップします。

新規の Fedora ホストでは 1 行で導入できます。`main` を `/opt/fleet/src` にクローンし、対話式ブートストラップ（サービス、Web UI + TLS ドメイン、OpenRouter キー、SSO キー、管理者設定）を実行します。

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

無人インストールではブートストラップフラグをそのまま渡します。

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

自動化では、ダウンロード失敗時にステップ自体を失敗させるため（空のダウンロードを `bash` にパイプすると終了コード 0 になるため）先にファイルへ保存し、TTY を割り当てるランナーがプロンプト待ちで停止しないよう `/dev/null` を標準入力に渡してください。

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

以降は `fleet status`、`sudo fleet doctor`、`sudo fleet update` で運用できます（チェックアウトとインストール済みバイナリは root 所有です）。設計ノート：[`docs/INSTALLER.md`](../INSTALLER.md)。

**→ 完全なデプロイガイド** — ホストサイジング、ワンコマンドの Web + Caddy/TLS スタック、環境変数ファイル、全オプション：**[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**。

**Kubernetes 環境をお使いですか？** fleet はファーストクラスのクラスタ運用パスも提供しています（[ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)）。単一レプリカのコントロールプレーン向け Helm チャート（`deploy/helm/fleet`）と、`FLEET_SANDBOX_BACKEND=kubernetes` によりエージェントサンドボックスを**一時 Pod** として実行する仕組みです——同じループ、同じセキュリティモデル、バックエンドを 1 つ切り替えるだけ。詳細は **[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)** をご覧ください。

## fleet の運用

運用ライフサイクルは単一ホスト上の **bootstrap → update → status** です。サーバーは `fleet serve` で起動し、その他のサブコマンドはすべて冪等な運用 CLI（`scripts/` 配下のシェルスクリプトを `fleet` サブコマンドでラップしたもの）です。各サービスは起動時に自動でマイグレーションを実行します。

| サブコマンド | 機能 |
|---|---|
| `fleet bootstrap` | ホストのプロビジョニング（Postgres、署名済みリリースバイナリ、systemd、任意の Web + TLS）——Go や Node は不要 |
| `fleet update` | 最新の署名済みリリースをインストール：検証、アトミック置換、再起動、ヘルスゲート、失敗時の自動ロールバック |
| `fleet release rollback` | 以前のバイナリ（`fleet.prev`）に戻して再起動・ヘルスゲートを実行 |
| `fleet status` / `fleet diagnose` | 簡易ヘルスレポート / 機密情報をマスクしたサポートバンドル |
| `fleet doctor` | ホストレベルのドリフトを診断**および修復**（パッケージ、podman 前提条件、ユニットのドリフト。設定 → 管理者 → システムチェックにも読み取り専用で表示） |
| `fleet restart` · `stop` · `logs` | サービスのライフサイクル管理 |
| `fleet chat [--email you@org]` | エージェント用ターミナル TUI（ホスト上ではトークンを自動読み込み） |
| `fleet backup` / `fleet restore` | 災害復旧（[`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)） |
| `fleet timers install` | 既存ホストに日次バックアップ／メンテナンス用の systemd タイマーをインストールして有効化（[`docs/TIMERS.md`](../TIMERS.md)） |
| `fleet version` | ビルド識別子——日付ベースのリリース＋リビジョン、例：`2026.09.04.2 (a1b2c3d4e5f6)`（[`docs/VERSIONING.md`](../VERSIONING.md)） |

**→ 完全な運用ランブック** — 環境変数ファイル、クライアント設定のチェックアウト、各サブコマンドの詳細、プロセスログ、バックアップ／リストア：**[`docs/OPERATORS.md`](../OPERATORS.md)**。

## ドキュメント

この README をマニュアルではなく全体像の案内に保つため、詳細なリファレンスは [`docs/`](../) に配置しています。

| ドキュメント | 内容 |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | 完全なデプロイガイド——ホストサイジング、ワンコマンドの Web + Caddy/TLS スタック、各種オプション |
| [`docs/VERSIONING.md`](../VERSIONING.md) | リリース運用：日付ベース（`vYYYY.MM.DD.N`）、`main` へのグリーンなプッシュごとに自動タグ付け、手動バージョン入力不要 |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | ファーストクラスの Kubernetes パス——Helm チャート、`kubernetes` サンドボックスバックエンド（一時 Pod によるエージェントサンドボックス）、kind ウォークスルー＋本番チェックリスト |
| [`docs/OPERATORS.md`](../OPERATORS.md) | 運用ランブック——環境変数ファイル、クライアント設定チェックアウト、全ライフサイクルサブコマンド |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | 全環境変数——型、デフォルト値、シークレット有無——設定レジストリから自動生成。`fleet config explain` でホストの適用値を表示 |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | エージェントランタイムの仕組み——ターン単位サンドボックス、上限、コンパクション、ベリファイア、アーティファクト |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | サンドボックス OCI ランタイム——`runc` / Kata / libkrun の隔離レベル |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | 災害復旧——両ストアのバックアップとリストア |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Webhook HMAC 署名 · テストスイートとフェイク LLM シーム |
| [`docs/SCANNING.md`](../SCANNING.md) | セキュリティスキャン構成——各スキャナの役割と実際にマージをブロックする条件 |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | 自動化基盤としての HTTP API——キー管理、ジョブ起動、構造化出力の消費 |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | コネクタカタログ——Bundled と Third-party の信頼クラス |
| [`docs/README.md`](../README.md) | 完全なドキュメント索引——設計ノート、ランブック、ADR を疑問別に整理 |
| [`docs/adr/`](../adr/) | アーキテクチャ決定記録（ADR）——譲れない不変条件の背後にある*理由* |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | 脆弱性報告 · コントリビューション手順と CI ゲート |

## Elcano による開発（商用サポート）

fleet は **ElcanoTek** によって開発されています。このリポジトリにあるものが完全な MIT ライセンスのプラットフォームそのものであり、機能制限されたオープンソース版や非公開のエンタープライズ版はありません。**Elcano エンゲージメント**が提供するのは、これを開発したチーム自身がお客様のスタックの中に入って伴走する価値です。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="このリポジトリの内容が完全なオープンソース版 fleet プラットフォームです。Elcano エンゲージメントでは、カスタム MCP コネクタ、データ連携、アドオン機能、フォワードデプロイ・エンジニアリング、本番品質ワークフロー、サポートを提供します" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **フォワードデプロイ・エンジニアリング。** Elcano のエンジニアがお客様のチームに組み込まれ、現場のメンバーがすでにチャットで回しているワークフローを本番品質へと引き上げます——スケジュール化、監視、予算管理、検証まで一貫対応。
- **カスタム MCP コネクタとデータ連携。** お客様の業務が実際に動いているシステム向けの専用コネクタを構築し、認証情報ブローカリングを組み込み、デプロイ環境に合わせて継続保守します。
- **アドオン機能。** このリポジトリ外で Elcano が開発・運用するエージェントやサービス——メールネイティブエージェント、監視・分析ツール、その他のドメイン特化コンポーネント——をお客様のクライアント設定バンドルにパッケージ化します。
- **デプロイ・サポート・運用。** お客様のインフラ上に fleet を立ち上げ、健全に維持します——アップグレード、サンドボックスイメージ、モデル変更はすべてリリース前に評価（eval）でゲート管理されます。

商用エンゲージメントによってオープンソースリポジトリが縮小することはありません。顧客固有の成果物は各顧客の設定バンドルに収められ、プラットフォームの改善はこのリポジトリにオープンに還元されます。

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## コントリビューション

コントリビューションを歓迎します。ビルド／テスト手順、ブランチ／PR 規約、CI ゲートについては [`CONTRIBUTING.md`](../../CONTRIBUTING.md) をご覧ください。あわせて [`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md) もご一読ください。セキュリティ問題の非公開報告については [`SECURITY.md`](../../SECURITY.md) を参照してください。

## 謝辞

fleet は優れたオープンソースプロジェクトとオープン標準の土台の上に成り立っています。それらを支えるチームとコミュニティに感謝します。

- **[Podman](https://github.com/containers/podman)** — ルートレスかつデーモンレスのコンテナ。モデルが生成するすべての `bash`、`run_python`、ファイル I/O 呼び出しを実行するデフォルトのサンドボックスバックエンドです。
- **[Kata Containers](https://katacontainers.io)** および **[libkrun](https://github.com/containers/libkrun)** — fleet のオプションであるハイパーバイザー隔離層を支える OCI ランタイム。`sandbox.runtime` を設定するだけで、同じ Podman 呼び出しのまま、すべてのサンドボックスコンテナが独自ゲストカーネルを持つ専用 KVM マイクロ VM になります。
- **[Fedora](https://fedoraproject.org)** — デフォルトサンドボックスのベースイメージである `fedora-minimal` は、この用途において最も安全なベースだと考えています。意図的に最小化されたイメージ（攻撃面の縮小）、あらゆるディストリビューションの中でも屈指の CVE 対応スピード、そして実行時の `pip` ではなく**署名済み Fedora RPM** として導入される Python データスタック全体——何千もの PyPI tarball ではなく監査された単一のサプライチェーンです。fleet はローリングタグを追従するためホスト上の再ビルドごとに最新パッチが取り込まれ、Grype スキャンがその信頼性を裏付けます。
- **[Model Context Protocol](https://modelcontextprotocol.io)**、**[Agent Skills](https://github.com/anthropics/skills)**、**[Agent Plugins](https://agent-plugins.org)** — ツール、パッケージ化機能、それらを運ぶポータブルバンドルのためのオープン標準。fleet は認証情報ブローカー付きカタログを通じて MCP（stdio + HTTP）に対応し、スキルとプラグインをクライアント設定バンドルから直接読み込みます。
- **[A2A](https://a2a-protocol.org)** および **[ACP](https://agentclientprotocol.com)** — 他のエージェントやユーザーが普段使うクライアントと連携するために fleet が採用している、オープンなエージェント間通信およびエージェント・クライアント間通信仕様。
- **[Charmbracelet](https://github.com/charmbracelet)** — fleet はエンドツーエンドで Charm スタックに支えられています。マルチプロバイダーのエージェント実行ループの基盤となる Go フレームワークに **[Fantasy](https://github.com/charmbracelet/fantasy)** を採用し、`fleet chat` ターミナルクライアントは **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**、**[Bubbles](https://github.com/charmbracelet/bubbles)**、**[Lip Gloss](https://github.com/charmbracelet/lipgloss)**、**[Glamour](https://github.com/charmbracelet/glamour)** で構築されています。さらに README の TUI デモ録画には **[vhs](https://github.com/charmbracelet/vhs)**、静的スクリーンショットのレンダリングには **[freeze](https://github.com/charmbracelet/freeze)** を使用しています。
- **[OpenRouter](https://openrouter.ai)** — fleet の「任意のモデルを、タスクごとに最適な選択で」という設計を支える、統合的かつプロバイダー非依存のモデルルーティング。

## ライセンス

fleet は [MIT ライセンス](../../LICENSE) の下で公開されています。

Web UI には **Flag デザインシステム** のファイルが組み込まれています——Copyright (c) 2026 ElcanoTek, Inc.——MIT ライセンスであり、ファイル一覧とハッシュは [`flag.lock`](../../flag.lock) に記載され、ライセンス本文は [`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE) として同梱されています。フォントはそれぞれのライセンス（Nebula Sans：SIL OFL 1.1、Hack：MIT + Bitstream Vera）を保持し、`web/src/app/fonts/` 配下にフォントファイルとともに格納されています。

アイコン：Flag の `core-icons.svg` に含まれる一部のグリフは Lucide（https://lucide.dev、ISC ライセンス）をもとに作成されています——完全な著作権表示は組み込みスプライト（`web/public/icons/core-icons.svg`）の先頭に保持されています。
