# Architecture: data-toolbox-mcp

> Status: Draft (Phase 0)
> Date: 2026-06-05

本書は `data-toolbox-mcp` の全体設計を、Phase 0 で確定した ADR-0001〜0005 + v0.2.0 で追加した ADR-0006 / ADR-0007 + v0.3.0 で追加した ADR-0008 / ADR-0009 + v0.4.0 で追加した ADR-0010 を前提に記述する。実装後の細部（ライブラリ選定・関数名・JSON Schema の確定形）は対象外。

## 0. Binary layout — 単一バイナリ + サブコマンド

`data-toolbox-mcp` は 1 つの Go バイナリで、サブコマンドにより機能を切り替える（メモリ `feedback_single_binary_subcommand` パターン）:

| サブコマンド | 役割 |
|------------|------|
| `serve`（または引数なし） | MCP stdio サーバー起動（本書の以下の章はすべて serve モードを対象とする） |
| `build-runtime` | `go:embed` 同梱の Dockerfile を展開し、`podman build` でランタイムコンテナイメージを build（ADR-0005） |
| `doctor` | 環境診断: Podman 存在・`podman machine` 起動状態・ランタイム image 有無・config 妥当性 |
| `version` | バージョン表示 |

これにより MCP 本体・ビルドツール・診断ツールが 1 バイナリで揃い、配布・整合性管理が単純化される。

## 1. Overview

```
┌──────────────────────┐
│ MCP Client           │  Claude Desktop / Cursor / Cline / ...
│ (LLM + UI)           │
└──────────┬───────────┘
           │ stdio (JSON-RPC over stdio)
           ▼
┌──────────────────────────────────────────────┐
│ data-toolbox-mcp server (Go)                 │
│                                              │
│  ┌─────────────┐  ┌────────────────────────┐ │
│  │ Transport   │  │ Tool Dispatcher        │ │
│  │ stdio       │─▶│  load_data             │ │
│  │ JSON-RPC    │  │  query_data            │ │
│  └─────────────┘  │  execute_code          │ │
│                   └────────┬───────────────┘ │
│                            │                 │
│  ┌─────────────────────────▼──────────────┐  │
│  │ Workspace Manager                      │  │
│  │  - in-memory map: workspace_id → ref   │  │
│  │  - disk state: <work_dir>/<ws>/   │  │
│  └────────┬─────────────────────┬─────────┘  │
└───────────┼─────────────────────┼────────────┘
            │ podman exec/run     │ host fs (blacklist floor)
            ▼                     ▼
┌──────────────────────┐  ┌─────────────────────┐
│ Podman Container     │  │ Host filesystem     │
│ python:3.13-slim     │  │  any readable path/...  │
│ + duckdb,pandas,...  │  │  work_dir/...  │
│                      │  │                     │
│ /work ──────────────────▶ workspace/<ws>/work/│
│ analysis.duckdb ────────▶ workspace/<ws>/analy│
└──────────────────────┘  └─────────────────────┘
```

主要なデータの流れ:

- **load_data**: MCP server がホストファイル（資格情報ブラックリスト以外）を読み、コンテナ内 Python に DuckDB ロードを依頼
- **query_data**: コンテナ内 Python に SQL を実行させ、結果を JSON 配列で取得
- **execute_code**: コンテナ内 Python で任意コードを実行、stdout/stderr/exit_code を取得

## 2. Process boundaries（信頼境界）

| エンティティ | 信頼レベル | 根拠 |
|------------|----------|------|
| MCP クライアント (LLM) | 半信頼 | ユーザーが選んだソフトだが、LLM 生成コードは予測不能 |
| MCP サーバープロセス | 信頼 | 本プロジェクトが署名・配布する |
| Podman コンテナ | 半信頼 | 中で LLM 生成コードが走る |
| ホストファイルシステム（通常のパス） | 信頼 | 呼び出し側が自分でも読める範囲 |
| ホストファイルシステム（資格情報の位置） | 信頼するがアクセス禁止 | サーバーが境界で拒否（床であって sandbox ではない） |
| `work_dir/<ws>/` | 信頼 | サーバーが管理する所有領域 |

ガード:

- LLM → MCP server: stdio 経由のみ、JSON-RPC の手前で粗いスキーマ検証
- MCP server → ホスト fs: 資格情報ブラックリスト検査（渡された綴りと symlink 解決後の両方）
- MCP server → コンテナ: `podman exec` 経由のみ、入力サイズ上限あり
- コンテナ → ホスト: `/work` マウントと DuckDB ファイルマウントのみ許可、`network=none` で外部通信遮断

## 3. Data flow（正常系シーケンス）

### 3.1 load_data(workspace_id, file_path, table_name)

```
1. MCP server: workspace_id を検証 ([a-zA-Z0-9_-]{1,64})
2. MCP server: file_path を ブラックリストと照合 (シンボリックリンク解決後)
3. MCP server: Workspace Manager に「workspace_id を ensure」依頼
   - in-memory map にない → Podman に container ls し、無ければ run、ある場合は紐付けのみ
4. MCP server: ホストの file_path を <work_dir>/<ws>/work/_upload/<fname> にコピー
5. MCP server: podman exec で Python に "duckdb から table_name = read_csv_auto('/work/_upload/<fname>')" を実行
6. Python: DuckDB ファイルに INSERT、行数とスキーマを stdout に JSON で返す
7. MCP server: JSON をパースして {rows_loaded, schema} を MCP クライアントに返却
```

### 3.2 query_data(workspace_id, sql)

```
1. MCP server: workspace_id 検証 + ensure (load_data と同じ手順)
2. MCP server: SQL に LIMIT が無ければ自動で LIMIT 20000 を末尾に付加（外側に LIMIT 句 wrap）。default 値は `[query] default_row_limit` で変更可能
3. MCP server: podman exec で Python に SQL 実行を依頼
4. Python: DuckDB に対して SQL 実行、結果を JSON 配列で stdout
5. MCP server: 行数が LIMIT に達していたら、追加で `SELECT COUNT(*) FROM (user_sql) sub` を実行して総行数を取得 (v0.4.0 / ADR-0010)
6. 戻り値に {rows, row_count, limit_applied, limit_reached, truncated, total} を返却。truncate されていなければ total = row_count、truncate されている場合は内部 COUNT() の結果。COUNT() が timeout したときは total: null + total_unavailable_reason
7. テーブル不在エラー (`CatalogException: Table ... does not exist`) を検出したら、SHOW TABLES + Manager.List() で hint を作って構造化エラーの details に missing_table / available_tables_in_this_workspace / other_workspaces を添える (v0.4.0)
```

### 3.3 execute_code(workspace_id, language, code)

```
1. MCP server: language == "python" を検証（それ以外は unsupported_language エラー）
2. MCP server: workspace_id 検証 + ensure
3. MCP server: code を一時ファイル <work_dir>/<ws>/work/_code/<uuid>.py に書く
4. MCP server: podman exec で `python /work/_code/<uuid>.py` を起動
5. Python: コードを実行、stdout/stderr/exit_code が返る
6. MCP server: timeout 内に終了したら結果を返却、超過したらコンテナに kill シグナル
7. MCP server: 一時 code ファイルは保持（デバッグ用、Phase 2 で TTL 削除）
8. 戻り値に host_work_dir = <work_dir>/<ws>/work/ を含める (v0.2.1、LLM が生成 artifact のホスト側位置を把握できるように)
```

### 3.4 list_workspaces() — v0.2.0 (ADR-0006)

```
1. MCP server: work_dir を os.ReadDir で走査
2. 各エントリを workspace.ValidateID にかけて workspace 候補のみ抽出
3. 各候補について:
   - last_used: <work_dir>/<id>/work/analysis.duckdb の mtime
                (なければディレクトリ自体の mtime)
   - container_state: podman ps -a --filter 'name=^data-toolbox-mcp-<id>-<work_dir のダイジェスト>$' --format {{.State}}
     （アンカー必須: podman は `name=` をアンカー無しの正規表現として読むため、素の名前はより長い id や別 work_dir の同じ id にも一致する）
                      → "running" / "stopped" / "absent" に正規化
4. {workspaces: [{id, last_used, container_state, host_work_dir}]} を返却
   - host_work_dir = filepath.Join(work_dir, id, "work")
```

`Ensure` 不要 (ディスクと podman を直接見るだけ)。コンテナは触らないので副作用なし。

v0.2.1 で `host_work_dir` を各 item に追加 (ADR-0006 amendment)。LLM がコンテナ内 `/work/foo.png` のホスト側絶対パスを把握できるように。

### 3.5 delete_workspace(workspace_id, dry_run?) — v0.2.0 + v0.4.0 (ADR-0006 + ADR-0010)

```
1. MCP server: workspace.ValidateID で workspace_id 検証
2. 計算した <work_dir>/<id> が <work_dir> の直接の子であることを
   filepath.Clean で再検証 (path traversal 二重防御)
3. dry_run = true (v0.4.0) のとき:
   - podman.FindByName + ContainerState を取得
   - host_paths と disk_usage_bytes (ディレクトリツリーの walk 合計) を計算
   - 何も削除せず {would_delete, container_id, container_state, host_paths, disk_usage_bytes} を返却
4. dry_run = false (既定、既存挙動):
   - podman.FindByName でコンテナを検索
   - コンテナが存在すれば podman rm -f で除去
   - in-memory Manager.workspaces map から削除
   - os.RemoveAll(<work_dir>/<id>/) でディスク状態を完全削除
   - {deleted: true, workspace_id} を返却
```

dry_run = false は不可逆。MCP クライアント側のユーザー承認に加え、dry_run = true で「これを消すよ」を LLM がユーザーに見せられる二重防御。

### 3.6 describe_runtime() — v0.2.0 (ADR-0006)

```
1. MCP server: internal/runtime/manifest.go の静的定数を読む
   (python_version / packages / fonts / mount_points / notes)
2. config.Container.Limits.Network を実行時に取得して合成
3. {python_version, container_image, packages, fonts, network, mount_points, notes} を返却
```

`Ensure` 不要、Podman 呼び出しも不要 (純粋な静的データ + config 1 個参照)。LLM がセッション冒頭で 1 回呼ぶ用途を想定。

**manifest の真実性**: Dockerfile を変更するときは同コミットで `internal/runtime/manifest.go` も更新する規律 (ADR-0005 の go:embed 同期と同じ責務範囲)。drift 検証は e2e テスト（`TestE2E_v020_ManifestDrift`。`make e2e` が走らせる）で実イメージ内の `pip list` と突き合わせる。宣言したパッケージがすべて宣言どおりの版で入っていること、Python が宣言どおりであることを確かめる。

### 3.7 attach_files(workspace_id, paths) — v0.3.0 (ADR-0008)

```
1. MCP server: workspace_id 検証 (Ensure はせず disk のみ確認)
2. 各 path について:
   - "/work/<sub>" or "<sub>" を <host_work_dir>/<sub> に解決
   - filepath.Clean + <host_work_dir> prefix check で path traversal 二重防御
   - os.Stat で存在 + サイズ取得
3. 拡張子から種別判定:
   - .png/.jpg/.svg/... → image content block (base64 + mimeType)
   - .csv/.json/.md/... → text content block (size 上限超過時は head + tail 省略)
   - その他 → metadata-only text block (host path + size + sha256)
4. 単体 max_single_size_bytes / 合計 max_total_size_bytes (config) を超えるものは metadata-only に降格
5. MCP content のブロックを組み立て (attachBlocks)、mcptool.Blocks として返す (ADR-0014)
6. mcptool はブロックをそのまま送る (通常ツールは JSON.Marshal して single text)
```

Ensure 不要 (Podman exec しない、ホストファイル読み出しのみ)。LLM が `execute_code` で生成した plot 等を「Claude Desktop のフォルダ接続なしでもインライン表示」する用途。

### 3.8 load_from_work(workspace_id, file_path, table_name) — v0.3.0 (ADR-0009)

```
1. MCP server: workspace_id 検証
2. file_path が "/work/" で始まることを検証 (それ以外は invalid_arguments)
3. /work プレフィックスを剥がして <host_work_dir>/<sub> に解決
4. filepath.Clean + <host_work_dir> prefix check で path traversal 二重防御
5. workspace を Ensure
6. 拡張子から reader 選択 (load_data と同じテーブル: csv/json/parquet)
7. Python script を execScript で実行:
   CREATE OR REPLACE TABLE "<table>" AS SELECT * FROM read_xxx_auto('<container_path>')
   SELECT COUNT(*) + DESCRIBE で行数とスキーマを取得
8. {rows_loaded, schema} を返却 (load_data と同形式)
```

`load_data` との対比: `load_data` はホストファイル → サンドボックス取り込み（ブラックリスト検査あり）、`load_from_work` はサンドボックス内ファイル → table 化（`/work` 配下のみ、ホストパスは無関係）。

実装では reader 選択 + script 組立を `load_data` と共通ヘルパに切り出して DRY 化する。

### 3.9 describe_workspace(workspace_id) — v0.4.0 (ADR-0010)

```
1. MCP server: workspace_id 検証 + Ensure
2. podman exec で Python に SHOW TABLES + 各テーブル DESCRIBE を依頼
3. Python: tables = con.execute("SHOW TABLES").fetchall()
            schemas = {t: con.execute(f'DESCRIBE "{t}"').fetchall() for t in tables}
   を JSON 化して stdout
4. {workspace_id, host_work_dir, container_state, tables: [{name, columns: [{name, type}]}]} を返却
```

`list_workspaces` (workspace 一覧) と `describe_workspace` (1 workspace の中身) の対称形。row_count は含めない (v0.4.0 では、SELECT COUNT 全テーブル分は重い、需要が出たら別 ADR)。

## 4. State model

### 4.1 in-memory（サーバープロセス内）

```go
type WorkspaceManager struct {
    mu         sync.Mutex
    workspaces map[string]*Workspace  // key: workspace_id
}

type Workspace struct {
    ID          string
    ContainerID string  // Podman container ID
    LastUsed    time.Time
    InUse       bool    // 同一 workspace への並行アクセス防御
}
```

### 4.2 ディスク（永続）

```
<work_dir>/
└── <workspace_id>/
    ├── analysis.duckdb       # DuckDB データファイル（コンテナ /work/analysis.duckdb にマウント）
    └── work/                 # コンテナ /work にマウント
        ├── _upload/          # load_data でコピーしたホストファイル
        ├── _code/            # execute_code で書いた一時 .py
        └── (user artifacts)  # plot.png 等
```

### 4.3 in-memory ⇄ disk sync ポイント

メモリ `feedback_in_memory_disk_sync` に従い、状態の sync は **必ず WorkspaceManager 経由** で行う:

- `ensure(workspace_id)` を呼ぶと:
  1. in-memory map を参照
  2. なければ disk の `<work_dir>/<workspace_id>/` を確認
  3. ディレクトリがあれば DuckDB ファイルを reattach、ContainerID を Podman に問い合わせ
  4. ディレクトリが無ければ作成、`podman run` で新規コンテナ起動
- サーバー起動時に既存ディスク状態を eager に読み込まない（lazy: ensure 時に初めて触れる）
- サーバー停止時にコンテナを停止するか「動かしっぱなしで次回 ensure 時に再利用」するかは、設定 `[container] stop_on_exit = true|false` で切替（default true、安全寄り）
- ensure 時に名前で見つけたコンテナは、running で、持ち主（§6.4）が生きているか記録されていないときだけ付け直す。それ以外は消して新しく起動する（ADR-0015）

## 5. Error & lifecycle

### 5.1 MCP プロトコル原則

メモリ `feedback_mcp_proxy_always_responds` に従い、**MCP リクエストは未応答で放置しない**。コンテナ実行失敗・タイムアウト・Podman エラーすべて JSON-RPC error 応答で返す。

### 5.2 タイムアウト

- 設定 `[container.limits] timeout_seconds` でツール単位のタイムアウト
- 超過時: `podman kill <container>` でコンテナごと強制終了 → 同 workspace の次回 ensure で再起動
- メモリ `feedback_mcp_no_protocol_cancel` / `feedback_child_process_exit_status` に従い、子プロセス kill が唯一の中断手段で、終了ステータスを surface する

### 5.3 コンテナクラッシュ

- `podman exec` が podman 自身の終了コード 125 で失敗し、コンテナが running でない（止まった・消えた・同じ名前で作り直された）ときは、in-memory map から削除し、`container_failed` を返す。コードは再実行しない（ADR-0015）
- 次回同 workspace_id 呼び出しで ensure が走り、自動復旧

### 5.4 MCP 切断

- stdio が EOF を受けたら graceful shutdown
- 設定に従いコンテナを消す（または継続）。`podman rm -f -t 0` を全部同時に、全体で 30 秒まで
- その片づけが終わるまで SIGINT・SIGTERM は受け流す。クライアントは stdin を閉じた数秒後に SIGTERM を送る（ADR-0015）
- 進行中のリクエストは完了を待たずに中断（タイムアウトで cleanup）

## 6. Security model

メモリ `feedback_security_first` に従い、Phase 1 から day-1 で組み込む。

### 6.1 ホストファイルアクセス

- 資格情報ブラックリスト（床であって sandbox ではない）
- パス解決アルゴリズム:
  1. 入力 `file_path` を `filepath.Abs` で絶対化
  2. `filepath.EvalSymlinks` でシンボリックリンクを解決
  3. 両方の綴りのいずれかがブラックリストに当たれば拒否
  4. 一致しなければ `path_not_allowed` エラー
- これにより、`/Users/me/symlink-to-secret` のような迂回攻撃を防ぐ

### 6.2 workspace_id 検証

- 正規表現 `^[a-zA-Z0-9_-]{1,64}$` でディレクトリトラバーサル防御
- コンテナ名にも同じ workspace_id を埋め込むため、Podman 命名規則とも整合

### 6.3 コンテナ実行時制限

| 項目 | 既定値 | 設定キー |
|------|------|---------|
| CPU | 1.0 | `[container.limits] cpu` |
| メモリ | 2GB | `[container.limits] memory` |
| Timeout | 60s | `[container.limits] timeout_seconds` |
| Network | none | `[container.limits] network` |
| Read-only fs | false | `[container.limits] read_only` (Phase 2 検討) |
| Query 行数 | 20000 | `[query] default_row_limit` |

**Network 設定と pip install の関係 (Phase 0 Q5-4 解決)**: `network=none`（既定）ではコンテナ内から外部接続が遮断されるため、`execute_code` 内で `pip install` を呼んでも失敗する（自然な動作）。`network` を別値に切替えれば LLM 生成コードから自由に `pip install` 可能だが、その判断は config を変更するユーザーの責任となる。Phase 1 では「pip だけ通す」のような細粒度 ACL は実装しない。

### 6.4 コンテナリーク防止

- すべてのコンテナにラベル `app=data-toolbox-mcp` を付与
- `stop_on_exit = true` のサーバーは、持ち主のラベル `owner_pid` と `owner_started`（プロセスの起動時刻。使い回された PID を見分ける）も付ける
- サーバー起動時に裏で `podman ps --filter label=app=data-toolbox-mcp` でコンテナを並べ、持ち主がもういないものを ID で消す。持ち主のラベルが無いもの・持ち主を判定できないものは残す。複数のサーバーが Podman を共有するため（ADR-0015）
- ensure 時に、止まっているコンテナと、running でも持ち主がいないコンテナは消して新規起動

## 7. Testability

ADR-0004 の方針と「ダミー MCP クライアントによる自動 E2E テストハーネス」（RFP §4 Phase 1）に従い、テストを 2 層構造で構築する。

### 7.1 Unit tests

- 各パッケージ（transport / workspace / tools / config）の単体テスト
- DuckDB アクセスは可能な限り pure function に切り出して mockable に
- Podman 関連は interface 化せず `exec.Command` を直接使うため、テストでは PATH を差し替えて mock binary を使う

### 7.2 Integration tests

- Podman 実機の統合テストは、対象コードの隣に置く（`internal/workspace/integration_test.go`、`internal/tools/integration_test.go`）
- 環境変数 `DATA_TOOLBOX_TEST_PODMAN=1` のときだけ走る

### 7.3 自動 E2E テストハーネス（ダミー MCP クライアント）

- `e2e/`（ビルドタグ `e2e`）が `dist/data-toolbox-mcp serve` を起動し、stdio の JSON-RPC で話しかけて答えを確かめる。どの呼び出し元もそうするように（ADR-0011）、各テストは自分の `work_dir`（一時ディレクトリ）を渡す。
- シナリオ: ライフサイクル全体、workspace 管理、日本語 matplotlib、`attach_files` と `load_from_work` の往復、クエリの切り詰めと存在しないテーブルのヒント、削除の dry run、workspace の分離、エラーパス（`unsupported_language`・`path_not_allowed`・`work_dir_required`・存在しないツール）、タイムアウト、manifest のずれ。
- **走らせるのは `make e2e`（続けて §7.2 の統合テストも走らせる）で、リリース手順の一つ。** podman と runtime イメージが要るので `make test` は走らせない。`make test` はどちらも無しで走れるままにする（`make test-linux` は podman の無いコンテナの中で走らせる）。manifest とイメージの突き合わせはここにしかない。
- **頼まれたら、飛ばさずに失敗する。** `DATA_TOOLBOX_TEST_PODMAN=1` があるのにバイナリかイメージが無ければテストは失敗する。飛ばすのは変数が無いときだけ。
- **podman 無しで `make test` が捕まえるもの**: パッケージのタグ無しテストが、このスイートの設定をサーバ自身のローダで読み（`TestE2EConfigLoads`）、ずれの判定そのものを確かめる（`TestManifestDrift`）。タグ付きテストの型検査は `make vet-tags` が行う。
- 理由: v0.6.0 から v0.8.4 まで、このスイートは起動できなかった。設定に ADR-0011 が削ったキーが残り、呼び出しが `work_dir` を渡していなかった。頼まれない限り飛ばす作りで、頼むリリース手順も無かったので、誰も気づかなかった。

## 8. Out of scope (Phase 1)

RFP §3 / Design Decisions「明示的にスコープ外」と整合:

- HTTP / SSE transport（ADR-0004）
- LLM 連携機能一切（思想として LLM 非依存を維持）
- shell-agent-v2 の 4-facility memory / System Rules / Global Memory
- 認証・認可（個人マシン stdio 前提。必要なら mcp-guardian を前段に）
- GUI / Web UI
- 非 Python ランタイム（R / Node / Bash; ADR-0003）
- workspace TTL ベース garbage collection（Phase 2）
- パッケージ追加インストールへの細粒度 ACL（`network` 設定が `none` でなければ LLM 生成コードから `pip install` 可能、それ以上の制御は Phase 1 では行わない — §6.3 参照）
- URL fetch (`https://`, `s3://` 等を `load_data` で受ける)（Phase 2 検討）

## See also

- ADR-0001: workspace_id によるスコープとライフサイクル
- ADR-0002: Podman 採用（抽象化なし）
- ADR-0003: Python のみのランタイム
- ADR-0004: stdio トランスポートのみ
- ADR-0005: ランタイムコンテナイメージはローカルビルド配布
- `_wip/data-toolbox-mcp/docs/ja/data-toolbox-mcp-rfp.ja.md` (RFP 全体)
- `_wip/data-toolbox-mcp/docs/ja/reference/phase1-plan.ja.md` (Phase 1 開発計画)
