# data-toolbox-mcp

> DuckDB データ分析 + コンテナ化 Python 実行を単一バイナリの MCP サーバーとして提供。LLM クライアントは持ち込みで。

`data-toolbox-mcp` は任意の MCP クライアント（Claude Desktop, Cursor 等）が、workspace 単位の DuckDB にデータをロードし、SQL や Python を Podman サンドボックス内で実行できるようにする MCP サーバーです。公開するツールは 9 つ:

- `load_data(work_dir, workspace_id, file_path, table_name)`
- `query_data(work_dir, workspace_id, sql)` — 自動 LIMIT 時は `truncated` + `total` を返す (v0.4.0)
- `execute_code(work_dir, workspace_id, language, code)`
- `list_workspaces(work_dir)` — セッションを跨いで過去の workspace を発見
- `delete_workspace(work_dir, workspace_id, dry_run?)` — 既定で不可逆。`dry_run: true` で削除予定情報のみ返す (v0.4.0)
- `describe_runtime()` — コンテナの同梱機能 (python / パッケージ / フォント / network) を開示
- `attach_files(work_dir, workspace_id, paths)` — `/work` 内ファイルを MCP の画像 / テキストコンテンツとして返却 (v0.3.0)
- `load_from_work(work_dir, workspace_id, file_path, table_name)` — `/work` 内ファイルを直接 DuckDB table 化 (v0.3.0)
- `describe_workspace(work_dir, workspace_id)` — workspace 内の全 table の column スキーマを 1 ツールで返却 (v0.4.0)

LLM プロバイダーには一切依存しません。stdio で素の MCP プロトコルを話すだけです。

[English README](README.md)

## なぜ存在するか

[shell-agent-v2](https://github.com/nlink-jp/shell-agent-v2)（アーカイブ済み）は Wails GUI、LLM クライアント、DuckDB + Podman ツール層を 1 プロセスに同梱していました。同じツール層を **別の** LLM クライアントから使いたい場合、その同梱物に手を入れる必要がありました。`data-toolbox-mcp` はツール層だけを抽出し、再利用可能な MCP サーバーとして出荷します。プロトコルに従う任意のクライアントから使えます。

## 機能

- **9 ツール** で load → query → analyze のループをカバー。`describe_runtime` 以外のツールは必須の `work_dir` を取り、workspace は `<work_dir>/<workspace_id>/` になる
- **workspace_id スコープ**: 各 workspace がコンテナ 1 つと DuckDB ファイル 1 つを所有。サーバー再起動を跨いで永続。([ADR-0001](docs/ja/adr/0001-workspace-id-lifecycle.ja.md))
- **Podman サンドボックス**: 既定で `network=none`、CPU / memory / timeout 上限を config で調整可能。([ADR-0002](docs/ja/adr/0002-podman-engine-choice.ja.md))
- **MCP の新旧両方の時代**: 2026-07-28 版（`server/discover` で探るクライアント）と、それより前の `initialize` の握手（2025-11-25・2025-06-18・2024-11-05）を、組織の共通モジュール [nlink-jp/mcp](https://github.com/nlink-jp/mcp) で話す。パイプで流し込んだ要求には、入力の終わりで終了する前にすべて答える。([ADR-0013](docs/ja/adr/0013-mcp-through-nlink-jp-mcp.ja.md))
- **ツールの作法は [nlink-jp/mcptool](https://github.com/nlink-jp/mcptool)**: 引数はツールが動く前に読む。宣言していない名前・大文字小文字の違う名前・型の誤りは `invalid_arguments`、必須の欠けは `missing_argument`、空の値は `invalid_arguments` で、どれも `details.argument` に引数の名前が入る。`work_dir` の引数が無くても、要求の `_meta`（`jp.nlink/work_dir`）にあれば、その作業ディレクトリを使う。([ADR-0014](docs/ja/adr/0014-tool-conventions-through-mcptool.ja.md))
- **Python ランタイム**（`duckdb`, `pandas`, `polars`, `pyarrow` 同梱）([ADR-0003](docs/ja/adr/0003-python-only-runtime.ja.md))
- **stdio トランスポートのみ** — ネットワーク非公開、認証不要。([ADR-0004](docs/ja/adr/0004-stdio-only-transport.ja.md))
- **レジストリ push なし** — ランタイム Dockerfile は `go:embed` でバイナリに同梱、初回利用時にローカル build。([ADR-0005](docs/ja/adr/0005-local-build-image-distribution.ja.md))
- **単一バイナリ・単一バージョン**: `serve` / `build-runtime` / `doctor` / `version` のサブコマンドはすべて 1 バイナリ
- **構造化ツールエラー**: すべてのツールエラーには LLM クライアントが分岐に使える安定した `code` が付く（`path_not_allowed`, `unsupported_language`, `script_failed`, ...）
- **多層パス防御**: 資格情報ブラックリストは「渡された綴り」と「リンクをすべて辿った行き先（宙に浮いたリンクはその先）」の両方で、ファイルがあるかを問う前に照合するため、リンクによる jail-break も、`~/.ssh` 自体がリンクの場合の素通りも防ぎ、こうして拒むパスには、ファイルがあってもなくても同じ答えを返す

## 必要環境

- macOS または Linux
- [Podman](https://podman.io/)（rootless）。macOS では事前に `podman machine start` を実行
- ソースから build する場合 Go 1.25+

## クイックスタート

```sh
# 1. バイナリビルド（macOS で Developer ID 証明書がキーチェーンにあれば自動署名）
make build

# 2. ランタイムコンテナイメージ build（約 2 分）。ベースは digest で固定し、Python
#    パッケージはハッシュつきのロック（runtime/requirements.lock）から入れるので、
#    ベースと Python パッケージはこのリリースで確かめたものと同じになる。初回を
#    含め、毎回のビルドで Debian の署名つきセキュリティ更新が入る。新しい Python
#    パッケージやベースは、このバイナリの
#    新しいリリースとして届く。作り直した後は MCP サーバー
#    （またはクライアント）を再起動する。動いているワークスペースのコンテナは、
#    起動したときのイメージを使い続けるため。同じ版で作った前のイメージはタグなしで
#    残る（`podman image prune` で消せる）。前の版で作ったものはタグが残る
#    （`podman rmi localhost/data-toolbox-runtime:<前の版>`）
dist/data-toolbox-mcp build-runtime

# 3. 環境診断
dist/data-toolbox-mcp doctor

# 4. MCP クライアントに登録（Claude Desktop の場合）
cat >> ~/Library/Application\ Support/Claude/claude_desktop_config.json <<'JSON'
{
  "mcpServers": {
    "data-toolbox": {
      "command": "/absolute/path/to/dist/data-toolbox-mcp",
      "args": ["serve", "--config", "/Users/you/.config/data-toolbox-mcp/config.toml"]
    }
  }
}
JSON
```

最小限の `config.toml`:

```toml
[container]
image        = "localhost/data-toolbox-runtime:latest"
stop_on_exit = true

[container.limits]
cpu             = "1.0"
memory          = "2GB"
timeout_seconds = 60
network         = "none"

[query]
default_row_limit = 20000
```

全スキーマは [`config.example.toml`](config.example.toml) を参照。Claude Desktop / Cursor の完全な設定手順 + トラブルシュートは [`docs/ja/reference/client-setup.ja.md`](docs/ja/reference/client-setup.ja.md)。

## コンテナの始末

ワークスペースごとにコンテナが 1 つ立つ（`data-toolbox-mcp-<workspace_id>-<work_dir のダイジェスト>`）。クライアントはセッションごとにサーバを 1 本起動するので、複数のサーバが同時に Podman を使うことがある。`stop_on_exit = true`（既定）のとき（[ADR-0015](docs/ja/adr/0015-containers-end-with-their-server.ja.md)）:

- サーバは終わるとき（クライアントが stdin を閉じた、または SIGINT・SIGTERM を送った）、自分のコンテナをまとめて消す。1 秒もかからない。消し終わるまで SIGINT と SIGTERM は受け流す（長くて 30 秒）。SIGKILL ならすぐ止まる。
- コンテナには、作ったサーバの PID と起動時刻をラベル（`owner_pid`・`owner_started`）で付ける。どのサーバも起動のたびに、持ち主がもういないコンテナ（片づけの前に kill されたサーバのもの）を裏で消す。動いているサーバのコンテナには触れない。
- コンテナが止まっているワークスペース（片づけが切れた、Podman machine を再起動した）は、次の呼び出しで新しいコンテナになる。

`stop_on_exit = false` のときは、コンテナに持ち主を付けない。掃除の対象にならず、動いたまま残り、次のサーバが付け直す。

v0.10.0 以前に作られたコンテナには持ち主が無く、自動では消えない。data-toolbox のコンテナを全部消すには、ほかのセッションが data-toolbox を使っていないときにだけ、次を実行する。ホスト側のワークスペースのデータには影響しない。

```bash
podman ps -aq --filter label=app=data-toolbox-mcp | xargs podman rm -f -t 0
```

## サブコマンド

| コマンド | 役割 |
|---------|------|
| `serve`（既定） | MCP stdio サーバーを起動 |
| `build-runtime` | 同梱 Dockerfile を展開して `podman build` でランタイム image を作成 |
| `doctor` | Podman / podman machine (macOS) / ランタイム image / config を診断 |
| `version` | バージョン表示（`--version` も同一の文字列を出力） |

## ツール

| ツール | 引数 | 戻り値 |
|------|------|------|
| `load_data` | `work_dir`, `workspace_id`, `file_path` (ホスト), `table_name` | `{rows_loaded, schema}` |
| `query_data` | `work_dir`, `workspace_id`, `sql` | `{rows, row_count, limit_applied, limit_reached, truncated, total, total_unavailable_reason?}` |
| `execute_code` | `work_dir`, `workspace_id`, `language: "python"`, `code` | `{stdout, stderr, exit_code, host_work_dir}` |
| `list_workspaces` | `work_dir` | `{workspaces: [{id, last_used, container_state, host_work_dir}]}` — あなたの `work_dir` 配下の実在する workspace のみ。他のディレクトリは列挙しない |
| `delete_workspace` | `work_dir`, `workspace_id`, `dry_run?` | `dry_run=false`: `{deleted, workspace_id}` / `dry_run=true`: `{would_delete, container_id, container_state, host_paths, disk_usage_bytes}` |
| `describe_runtime` | — | `{python_version, container_image, packages, fonts, network, mount_points, notes}` |
| `attach_files` | `work_dir`, `workspace_id`, `paths: [string]` (1〜16、`/work/...` または相対) | MCP content 配列: summary text + 種別別 (image / text / metadata) ブロック |
| `load_from_work` | `work_dir`, `workspace_id`, `file_path` (`/work/...`), `table_name` | `{rows_loaded, schema}` |
| `describe_workspace` | `work_dir`, `workspace_id` | `{workspace_id, host_work_dir, container_state, tables: [{name, columns: [{name, type}]}]}` |

`load_data` は拡張子で reader を選択（`.csv` → `read_csv_auto`、`.json` / `.jsonl` → `read_json_auto`、`.parquet` → `read_parquet`）。`query_data` は SQL に `LIMIT` がない場合 `LIMIT [query] default_row_limit`（既定 20000）を自動付加。`execute_code` は `language="python"` のみ受け付け（ADR-0003）、ランタイムコンテナには `duckdb` / `pandas` / `polars` / `pyarrow` / `matplotlib` / `Pillow` と `fonts-noto-cjk` (日本語ラベル描画用、ADR-0007) が同梱されています。セッション冒頭で `describe_runtime` を 1 回呼べば、利用可能なパッケージとフォントが分かります。

`attach_files` (v0.3.0 / ADR-0008) はファイルを MCP image content (PNG / JPG / SVG / GIF / WEBP / BMP) または text content (CSV / JSON / MD 等) として返却するので MCP クライアントがインライン表示します。`[attach] max_single_size_bytes` (既定 10 MiB) または `max_total_size_bytes` (既定 20 MiB) を超過するファイルは metadata-only に降格。`load_from_work` (v0.3.0 / ADR-0009) は execute_code で生成された `/work` 内ファイルを、サンドボックスの外に出ることなく直接 DuckDB table 化します。

`describe_workspace` (v0.4.0 / ADR-0010) は workspace 内の全 user table の column スキーマを 1 ツールで返却 — `list_workspaces` (workspace 一覧) と対称形でセッション跨ぎの「ここに何ある？」を即座に把握できます。`query_data` (v0.4.0) は `truncated` + `total` を返すようになり、テーブル不在エラーには「同 workspace の table 一覧 + 他 workspace 一覧」の hint が details に乗ります。`delete_workspace` の `dry_run: true` で削除予定情報のみを取得できます。

## セキュリティモデル（要点）

- 呼び出しは必ず `work_dir` — **あなたが読み戻せる**ディレクトリの絶対パス — を名指し、workspace は `<work_dir>/<workspace_id>/`。`execute_code` が `/work` に書いたファイルはそこに現れるので、結果の `host_work_dir` は開けるパスになる。`work_dir` は信用する前に検証される（絶対・実在・書込可（macOS・Linux でのみ検査する。Windows では書き込めない場所は最初の書き込みで失敗する）、システム位置やホームそのもの、資格情報ディレクトリ、およびこのサーバー自身の設定ディレクトリ `~/.config/data-toolbox-mcp` はサブディレクトリ込みで拒否）
- `load_data` はあなたが読めるファイルなら読む。例外は、ホームにある資格情報・エージェント制御の場所（`~/.ssh`、`~/.aws`、`~/.kube`、`~/.gnupg`、`~/.config/gcloud`、`~/.config/gh`、`~/.netrc`、`~/Library/Keychains`、`~/.claude`、`~/.codex` など、gem-agent と lagent が使う一覧）、それらのディレクトリの直下にあるリンクの指す先、ひな形（`.env.example`、`.env.sample`、`.env.template`、`.env.dist`）を除く任意の `.env`。大文字小文字の違い・リンク・渡されたままか解決後かを問わず、どんな綴りでも見つけ（判定は [nlink-jp/pathguard](https://github.com/nlink-jp/pathguard) が行う）、ファイルがあってもなくても同じ答えで拒否する。これは床であって境界ではない。別の Unicode 正規化の名前とハードリンクはまだ通る。限界は [ADR-0012](docs/ja/adr/0012-pathguard.ja.md) に挙げる
- `/work` は `execute_code` が走らせるコードから書き込めるので、そこにある symlink はサンドボックスからの入力として扱う。サーバーは workspace のファイルに work ディレクトリの `os.Root` 経由でしか触れず、その root 自体も `work_dir` の root を通して開く: `attach_files` はリンク経由で外へ出るパス（および通常ファイル以外と、同じ床が拒むパス — `.env` や `~/.ssh` 内のリンクの行き先 — を、あってもなくても）を拒否し、サーバー自身の書き込み（`_upload/`・`_code/`）もリンクで行き先を変えられず、ディレクトリ自体がリンクになっている workspace はマウントする前に拒否する。`/work` の内側に留まるリンクは従来どおり使える。
- コンテナは既定で `network=none`。ネットワーク（およびコンテナ内 `pip install`）を有効にするには `[container.limits] network = "bridge"` を設定。**特定プロセスのみ許可するような細粒度 ACL は意図的に提供しません**
- コンテナは非 root ユーザー（ランタイム Dockerfile の UID 1000）で動作。rootless Podman ではホストユーザーが `--userns keep-id:uid=1000,gid=1000` でその UID にマップされる
- ツールごとの timeout は `context.WithTimeout` で強制。期限切れ時は `podman exec` の子プロセスを kill した上で MCP リクエストには応答を返す（ハングしない）
- ツールエラーは MCP content block 内の構造化 JSON として返却。LLM クライアントは `code` slug で分岐可能

詳細: [`docs/ja/reference/architecture.ja.md`](docs/ja/reference/architecture.ja.md) §6

## サンプルデータ

`samples/` に 3 つの小規模データセット（`sales.csv` 40 行、`products.json` 10 行、`logs.jsonl` 41 行）と、Stage 1-7 で順に load → SQL → JOIN → 窓関数 → 分位関数 → pandas → polars → workspace 分離 → セキュリティ境界を検証する `samples/README.md` を同梱しています。

## ドキュメント

- [`docs/ja/data-toolbox-mcp-rfp.ja.md`](docs/ja/data-toolbox-mcp-rfp.ja.md) — RFP
- [`docs/ja/reference/architecture.ja.md`](docs/ja/reference/architecture.ja.md) — アーキテクチャ
- [`docs/ja/reference/phase1-plan.ja.md`](docs/ja/reference/phase1-plan.ja.md) — Phase 1 (v0.1.0) 開発計画
- [`docs/ja/reference/v0.2.0-plan.ja.md`](docs/ja/reference/v0.2.0-plan.ja.md) — v0.2.0 開発計画
- [`docs/ja/reference/client-setup.ja.md`](docs/ja/reference/client-setup.ja.md) — Claude Desktop / Cursor 接続手順
- [`docs/ja/reference/v0.3.0-plan.ja.md`](docs/ja/reference/v0.3.0-plan.ja.md) — v0.3.0 開発計画
- [`docs/ja/reference/v0.4.0-plan.ja.md`](docs/ja/reference/v0.4.0-plan.ja.md) — v0.4.0 開発計画
- [`docs/ja/adr/`](docs/ja/adr/) — ADR-0001〜0015 計 15 件: workspace_id, Podman, Python 限定, stdio, ローカル build 配布, workspace 管理+describe_runtime, コンテナパッケージ拡張, attach_files, load_from_work, v0.4.0 UX polish, work_dir の契約, pathguard, MCP プロトコルを nlink-jp/mcp に, ツールの作法を nlink-jp/mcptool に, コンテナはサーバとともに終わる

## 謝辞

ツール表面と「workspace 単位の DuckDB + コンテナ」パターンは [shell-agent-v2](https://github.com/nlink-jp/shell-agent-v2) から派生しています。`data-toolbox-mcp` はそのアイデアを抽出し、スタンドアロンの MCP サーバーとして再構成しました。

## ライセンス

[MIT](LICENSE)
