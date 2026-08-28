<!-- markdownlint-disable -->
<div align="center">

[🇨🇳 中文](README.md) · [🇬🇧 English](README.en.md) · [🇯🇵 日本語](README.ja.md)

---

```
╔══════════════════════════════════════════════════════════════╗
║    ____         ____             ____             _     _    ║
║   / ___| ___   |  _ \  ___   __| | __ )  __ _  __| | __| |   ║
║  | |  _ / _ \  | | | |/ _ \ / _` |  _ \ / _` |/ _` |/ _` |   ║
║  | |_| | (_) | | |_| | (_) | (_| | |_) | (_| | (_| | (_| |   ║
║   \____|\___/  |____/ \___/ \__,_|____/ \__,_|\__,_|\__,_|   ║
║                                                              ║
║   Chrome DevTools · MCP for LLM Agent · Page Automation     ║
╚══════════════════════════════════════════════════════════════╝
```

## 🛰️ GoWebDebugTool · Chrome DevTools MCP · LLM Agent のために

</div>
<!-- markdownlint-restore -->

<div align="center">

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![PRs Welcome](https://img.shields.io/badge/PRs-welcome-brightgreen.svg)](CONTRIBUTING.md)
[![AI Agent Coded](https://img.shields.io/badge/AI--Agent-100%25-ff6b6b)](CLAUDE.md)
[![Chinese](https://img.shields.io/badge/lang-中文-red)](README.md) [![English](https://img.shields.io/badge/lang-English-blue)](README.en.md) [![日本語](https://img.shields.io/badge/lang-日本語-green)](README.ja.md)

</div>

---

> **🤖 100% AI Agent 自動プログラミング** —— 人間がコードを 1 行も書いていません。昔ながらの
> 手書きコーディングはゼロ。プロジェクト全体(Go サービス、CDP クライアント、5 つの RESTful
> エンドポイント、Action / Inspect デュアルチャネル、SPA 検知回避、デーモン管理、知識ベース)は
> AI Agent(Claude Code / Kilo / OpenCode など)が自律的に書き、テストし、リファクタし、リリースしました。
>
> **⏱️ Loop Agent × Graphic Agent デュアルアーキテクチャ · 24/7 無停止プログラミング処理** ——
> 本リポジトリのコードは「1 回限りのセッション成果物」ではなく、**Loop Agent(ラウンド /
> Issue / レポート単位で継続駆動するスケジューリング Agent)** と **Graphic Agent(画像 /
> 素材 Agent)** が協調し、**ほぼ 24 時間無停止のプログラミング処理**を実現します:
> 昼はバッチ生成・ドキュメント整備、夜は Loop Agent が Issue 推進・回帰テスト・lesson 記入・
> 次ラウンドへの引き継ぎを行います。本リポジトリは「Agent プログラミング」能力の完全な実証です。

---

## 📖 プロジェクト概要

**GoWebDebugTool** は Go 実装のローカル HTTP サービスで、Chrome DevTools Protocol(CDP)経由で
本物の Chrome ブラウザをリモート操作し、LLM Agent(Claude / Kilo / その他の MCP クライアント)に
**5 つの RESTful エンドポイント**を公開します。ページ閲覧、デバッグ、自動収集を行います。

- **統一封筒 5 エンドポイント**:`{code, message, data}` 形式。Agent はそのまま消費可能。
- **新規 Tab の自動追跡**:`spawned_page_id` を即時返却。ポーリング不要。
- **リングバッファ収集**:Console / Network ログを 60 秒ごとにヘルスフラグで監視し、証拠チェーンの
  暗黙的な断裂を防止。
- **Action × Inspect デュアルチャネル**:Action は「ページに何かをさせる」、Inspect は「ページの中を見る」。
- **デーモン + PID ロック**:`-d` でバックグラウンド常駐、`-u` で graceful シャットダウン、
  起動時に残留 Chrome 子プロセスを自動掃除。
- **マルチインスタンス隔離**:N 個の GoWebDebugTool を並列起動可能。ポート / 設定ディレクトリ /
  PID / Chrome プロセスグループが完全に分離されます。

---

## 🛰️ 5 エンドポイント一覧

| エンドポイント | 用途 | ドキュメント |
|----------------|------|--------------|
| `POST /NewChromePage` | Chrome ページを新規作成 | [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) |
| `POST /ControlChromePage` | ページ上でアクション実行 | [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) |
| `POST /LookChromePageInfo` | ページ状態を照会 | [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) |
| `POST /CloseChromePage` | ページを閉じる | [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) |
| `POST /ListChromePages` | 管理対象ページを列挙 | [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) |

`page_id` は `p_xxxxxxxx` の形式で、サーバ側で発行されます。Agent 側では不透明文字列として扱ってください。
`auth_token` を設定している場合、すべてのリクエストに `Authorization: Bearer <token>` または
`X-Auth-Token: <token>` を付ける必要があります。

---

## ⚙️ 技術スタック

| レイヤ | 採用技術 |
|--------|----------|
| 🚪 バックエンド言語 | Go 1.22+ |
| 📡 CDP クライアント | [`chromedp/chromedp`](https://github.com/chromedp/chromedp) v0.10+ + [`chromedp/cdproto`](https://github.com/chromedp/cdproto) |
| 🌐 HTTP / JSON / ログ / シグナル | Go 標準ライブラリ — 余分な Web フレームワークなし |
| 🧠 ブラウザ | システム PATH 上の本物の Chrome / Chromium |
| 🧰 任意の外部ツール | `lighthouse` CLI(`info=lighthouse` でのみ使用) |

---

## 🚀 クイックスタート

### 前提条件

- Go 1.22+
- Chrome / Chromium がインストール済み(`google-chrome --version` が通ること)
- Linux / macOS / WSL2(Windows ネイティブの場合は Chrome のパスを手動設定)

### インストール & ビルド

```bash
# 1. クローン
git clone https://github.com/liusm191/GoWebDebugTool.git
cd GoWebDebugTool

# 2. ビルド
go build -o GoWebDebugTool .

# 3. フォアグラウンド実行(開発)
./GoWebDebugTool

# 4. デーモンモード(バックグラウンド常駐)
./GoWebDebugTool -d

# 5. グレースフル停止
./GoWebDebugTool -u

# 6. 一括再ビルド + 再起動
./rebuild_restart_app.sh
```

> 初回起動時に作業ディレクトリへ `GoWebDebugTool.conf`(JSON)が自動生成されます。
> バインドアドレス、ポート、`auth_token`、`allow_origins`、`log_*` などはすべてこのファイルで設定します。
> 全フィールドのスキーマは [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) §10 を参照してください。
>
> ⚠️ 設定ファイルは `.gitignore` に登録されており、**コミットされません**。`auth_token` は厳重に管理してください。

### 動作確認

```bash
# もっともシンプルなページを開く
curl -X POST http://localhost:28999/NewChromePage \
  -H "Content-Type: application/json" \
  -d '{"url":"https://example.com"}'

# 戻り値例:
# {"code":0,"message":"ok","data":{"page_id":"p_xxxxxxxx", ...}}
```

### マルチインスタンス隔離

同一ホスト上で N 個の GoWebDebugTool を並列起動できます。各インスタンスはポート / 設定ディレクトリ /
PID ファイル / Chrome プロセスグループが完全に分離されます([`docs/MULTI_INSTANCE.md`](./docs/MULTI_INSTANCE.md) 参照):

```bash
./GoWebDebugTool -c ./conf/inst1.json -d   # インスタンス 1
./GoWebDebugTool -c ./conf/inst2.json -d   # インスタンス 2
```

---

## 🛠️ Action / Inspect 一覧

### Action(`/ControlChromePage`)

人間のようにページを操作します。全リファレンス: [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md)。

- `click` / `human_click` — DOM 要素をクリック。`human_click` はベジエ曲線に沿ってマウスを動かし、ゆらぎ遅延を付与します。
- `input_text` / `clear_input` — 入力欄への書き込み / クリア。Shadow DOM + 同一オリジン iframe を自動透過。
- `select_option` — 単一 / 複数 `<select>` を `value` / `text` / `index` で選択。
- `key_press` — キー押下。`Enter` / `Tab` / `ArrowDown` 等を文字として誤入力しません。
- `eval_js` / `eval_js_b64` — ページコンテキストで JS を実行。base64 ペイロード・`await_promise` 対応。
- `upload_file` / `navigate` / `wait` / `heartbeat` / `screenshot` / `new_tab` …

### Inspect(`/LookChromePageInfo`)

ページ内部を観察します。全リファレンス: [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md)。

- `console` / `network` — リングバッファ + `collection_healthy` ヘルスフラグ。
- `dom` / `elements` / `attributes` — サブツリー / セレクタ一致ノード / 属性辞書。
- `cookies` / `local_storage` / `session_storage` — ブラウザ側ストレージのスナップショット。
- `performance` / `metrics` / `lighthouse` — パフォーマンス計測と監査。
- `screenshot` — PNG / JPEG。`full_page` / `clip` で領域指定。

---

## 📚 ドキュメント一覧

| エントリ | 用途 |
|----------|------|
| [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) | Agent オンボーディング: 概要、CLI、認証、エラーコード、典型フロー |
| [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) | `/NewChromePage` のパラメータ / 戻り値 / 例 |
| [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) | `/ControlChromePage` 全アクションの詳細 |
| [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) | `/LookChromePageInfo` 全 info の詳細 |
| [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) | `/CloseChromePage` リソース解放規約 |
| [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) | `/ListChromePages` マルチページ状態照会 |
| [`CLAUDE.md`](./CLAUDE.md) | 開発者 SOP: ディレクトリ構成、命名規則、API 変更の必須フロー |
| [`AGENTS.md`](./AGENTS.md) | SubAgent 分担戦略(Orchestrator 必読) |
| [`docs/INDEX.md`](./docs/INDEX.md) | 知識ベース INDEX(アーキ / ライフサイクル / 検知回避 / 再接続 / マルチインスタンス) |

---

## 🧪 テスト

```bash
# ユニットテストは本物の Chrome を必要としません — page_manager はモック CDP context で検証
go test ./...
```

本物の CDP エンドツーエンドをやる場合は、Chrome 導入済みのホストで `/NewChromePage` +
`/ControlChromePage action=eval_js` を組み合わせてセルフチェックしてください。

---

## 📁 ディレクトリ構成

```
.
├── main.go                       エントリ: CLI 解析、設定読込、HTTP サーバ起動
├── config.go                     設定読込 / 検証 / デフォルト / 書き戻し
├── logger.go                     レベル別ログ、log_level でフィルタ
├── pid_manager.go                PID ファイル読み書き、デーモン間ロック
├── http_server.go                ルーティング、CORS、auth ミドルウェア、統一封筒
├── page_manager.go               map[string]*PageEntry + RWMutex + リングバッファ
├── handler_new_page.go           POST /NewChromePage
├── handler_control_page.go       POST /ControlChromePage ディスパッチャ
├── handler_look_page.go          POST /LookChromePageInfo ディスパッチャ
├── handler_close_page.go         POST /CloseChromePage
├── handler_list_pages.go         POST /ListChromePages
├── chrome_actions.go             全アクション実装(click/input/eval_js/...)
├── chrome_inspect.go             全 info 実装(console/network/dom/...)
├── reconnect.go                  CDP 再接続 + target.Created 購読
├── errors.go                     エラーコード定数とコンストラクタ
├── docs/                         知識ベース: アーキ / ライフサイクル / Action / Inspect / 検知回避 / 再接続 / マルチインスタンス
└── rebuild_restart_app.sh        一括再ビルド + 再起動スクリプト
```

---

## ⚠️ セキュリティ注意

- **`auth_token`** はローカル開発のため既定では空です。本番 / 共有環境では必ず非空値を設定してください。
- **`allow_origins`** は既定 `["*"]`(ローカル限定)。公開前に必ずホワイトリスト(例 `["http://localhost:5173"]`)に変更してください。
- **`eval_js`** はデバッグ対象ページ内で任意の JS を実行できるのと同義です。`auth_token` の設定が必須です。
- **`upload_file`** は絶対パスのみ受け付けますが、機密パスの指定は避けてください。
- **`remote_debug_url`** — 既存 Chrome インスタンスへ接続する場合、そのデバッグポートを公開しないでください。

---

## 🤝 フォロー & サポート

このプロジェクトが面白いと感じたら、各プラットフォームでフォローして、デモ動画をご覧ください:

| プラットフォーム | アカウント |
|------------------|------------|
| Kuaishou | **封刀灌海** |
| Douyin | **封刀灌海** |
| Bilibili | **封刀灌海** |
| Xiaohongshu | **封刀灌海** |
| WeChat Channels | **封刀灌海** |

---

## ☕ ご支援

サーバ、API 呼び出しなど継続的にコストが発生します。応援いただける方はご支援いただけると嬉しいです:

| WeChat | Alipay |
|:------:|:------:|
| ![WeChat QR](ProjectPic/wechat_qr.jpg) | ![Alipay QR](ProjectPic/alipay_qr.jpg) |

> QR コードはリポジトリの `ProjectPic/` フォルダにあります。初回 push 後に GitHub / Gitee で直接閲覧できます。

**連絡先**:

- 📱 電話: `13520647302`
- 💬 WeChat: `liushimeng109117198`

---

## 📜 ライセンス

本プロジェクトは **MIT License** で公開しています。詳細は [`LICENSE`](./LICENSE) を参照してください。

---

## 🌟 Star / Watch / Fork

このプロジェクトが役に立ったら、ぜひ:

- ⭐ **Star** — Agent プログラミングの力をより多くの人に知ってもらうために
- 👁️ **Watch** — 今後の更新をフォロー
- 🍴 **Fork** — あなた自身の Chrome MCP デバッグプラットフォームを構築

---

**バージョン**: v1.0.0  |  **最終更新**: 2026-08-28  |  **ビルド**: Agent 自動ビルド
