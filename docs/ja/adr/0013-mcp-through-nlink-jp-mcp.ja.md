# ADR-0013: MCP のプロトコル層を nlink-jp/mcp にする — 新旧両方の時代を話す

| 項目 | 値 |
|-------|-----|
| Status | **Accepted**（2026-11-28） |
| Date | 2026-11-28 |
| Binds | data-toolbox-mcp |
| Decision makers | nlink-jp maintainers |
| Triggered by | 組織 ADR-030（MCP の実装は新旧両方の時代を話し、プロトコル層は nlink-jp/mcp だけから取る）。issue nlink-jp/data-toolbox-mcp#1 |

> 追記（2026-11-29）: ここに出てくる `decodeArgs`・`internal/mcpserver`・`internal/transport`・`toolerr.Error` は、ADR-0014（nlink-jp/mcptool への移行、組織 ADR-031）で mcptool に替わった。ツールの登録・引数の読み取り・誤り・起動は mcptool が受け持つ。この ADR の決定そのものは変わらない。

## Context

`internal/mcpserver`・`internal/transport`・`internal/jsonrpc` は、手書きの stdio MCP サーバだった。版は固定の
2024-11-05 で、旧方式（`initialize` の握手）だけを話す。そのため、2026-07-28 版の新方式専用のクライアントからは
つながらない。data-toolbox-mcp は、家系 C（mcpserver）の参照実装にあたる（nlink-jp/mcp の文書 server-migration
§1）。実際の相手の測り直し（2026-11-27、ADR-030 §7）は asn-lookup の ADR-0001 にある。Claude Code 2.1.311・
gem-agent・lagent は、どれも両対応だった。

## Decision

共通の方針（nlink-jp/mcp の `docs/ja/server-migration.ja.md`、v0.3.0）に従う。このリポに当てはまる項目は次のとおり。

1. **外から見える形は変えない（方針 §2）。** `mcpserver.New(name, version, transport, logger)`・`RegisterTool`・
   `Tools`・`SetInstructions`・`RequestMeta`・`WithRequestMeta`・`RawResult`・`ContentBlock` を残す。`Serve(ctx)` は、
   登録順に `AddTool` してから `ToolServer.Serve` を呼ぶ。各ハンドラの `(any, error)` は、いまと同じ形の結果に写す
   （`RawResult` はそのまま、それ以外の値は JSON の text block 1 つ、`*toolerr.Error` はその JSON の isError、ほかの
   error は文の isError）。`req.Meta` は ctx に載せ、`RequestMeta` で読める。
2. **transport（方針 §2）**: `transport.NewStdioTransport(in, out)` は、入出力の入れ物として残す（`In`・`Out`）。
   1 MiB の `bufio.Scanner` と、読み書きの処理は消す。`internal/jsonrpc` は、プロトコル層だけが使っていたので消す。
3. **試験のための名前（方針 §6）**: `Call(ctx, name, args)` を足す（全ツールを直接呼ぶ試験のため）。
4. **選択肢（方針 §2）**: `Workers` は 1（ワークスペースのマネージャが直列を前提にしているため）、`QueueDepth` は 256。
   ログは、リポの `internal/logging` が作る slog をそのまま渡す。ロガーがなければ、`New` は Warn 以上を stderr に出す。
5. **変わる振る舞い（方針 §4）**:
   - 未知のツールは -32601 から -32602 になる。`ping` には -32601 ではなく `{}` を返す。
   - initialize の前の `tools/*` は -32602 になる。オブジェクトでない `arguments` も -32602 になる。
   - `"id":null` の要求は -32600 になる（これまでは通知として黙っていた）。
   - 1 行の上限は 1 MiB から 16 MiB になる。上限を超えた行は -32600 を返して読み続ける（これまでは止まった）。空行には答えなくなる（これまでは -32700）。
   - stdout への書き込みの失敗で止まる（これまではログに出して読み続けた）。
   - ツールの panic には -32603 を返し、サーバは動き続ける。
   - 版は 2024-11-05 固定から、旧方式の交渉と新方式に変わる。
   - SIGINT・SIGTERM（`signal.NotifyContext`）で、読み取りの途中でもサーバの ctx が取り消される。動いている呼び出しは取り消され、`Serve` はモジュールのシャットダウンの猶予（5 秒）のうちに戻る。`Serve` は nil を返すので、呼び出し側の `context.Canceled` の見分けを消す。
6. **取り消し（方針 §5）**: `notifications/cancelled` で呼び出しの ctx が取り消される。取り消しは、上限時間
   （`timeout_seconds`）が切れたのと同じ振る舞いになる。ctx が `podman exec` の手元のクライアントを殺し、続けてコンテナの
   中の命令も止める（手元のクライアントを殺すだけでは、中の命令は動き続ける。実測。下の不具合を参照）。コンテナの作成・
   停止・削除は、呼び出しの取り消しから切り離し、上限時間を付けて最後まで動かす。作ったものは記録するので、`Cleanup` が止める。
7. **依存**: `github.com/nlink-jp/mcp` を足す。
8. **版**: minor を上げる（v0.9.0）。

## 見つけた不具合（別の fix コミットで直した）

- 9 本のツールが、引数をふつうの `json.Unmarshal` で読んでいた。そのため、宣言していない引数（綴り違いの `work_dir` など）は黙って捨てられていた。組織 ADR-021 §4 は、`additionalProperties: false` と `DisallowUnknownFields` の両方を求めている。スキーマは 9 本のうち 6 本が閉じていた（残る 3 本は下の項目）が、サーバ側の拒否はどれにも無かった。共通の `decodeArgs` で、宣言していない名前と、大文字小文字の違う名前を、名前を挙げて拒むようにした（全ツールの試験つき）。
- 9 本のうち 3 本のスキーマ（`load_data`・`query_data`・`execute_code`）に `additionalProperties: false` が無かった（ADR-021 §10）。閉じたうえで、登録された全スキーマを読む試験を足した。
- モジュールが呼び出しを取り消すようになると、取り消しが `podman run` と `podman rm` に届き、途中で殺していた。作られたのに記録されないコンテナが残りうる（`Cleanup` でも止まらない）。削除が途中で失敗すると、手元の記録も残った。どちらも取り消しから切り離して最後まで動かし、`Delete` は先に記録を消す。
- `podman exec` の手元のクライアントへの SIGKILL（上限時間や取り消しがすること）では、コンテナの中の命令が動き続けていた（macOS の podman 5 で実測）。上限時間を過ぎた `execute_code` の Python が動き続けた。コンテナの中でも、命令行で突き合わせて止めるようにした。スクリプトの名前は呼び出しごとに乱数なので、ほかの命令には当たらない。コードが別の命令行で起こした処理までは追わない。kill を外すと落ちる統合試験を足した。

## Consequences

- 新方式専用のクライアントからもつながる。旧方式のクライアントには、これまでどおり答える。
- 試験はモジュールの `client` で動かす（`internal/mcpserver`・`cmd`）。プロトコルの細かな振る舞いの試験（parse error）は外し、探りのクライアント 3 種の組み合わせを足した。e2e は相手の代役として残る（ADR-030 §6 の除外は issue nlink-jp/.github#2 で求めている）。

## Alternatives considered

| 案 | 採らない理由 |
|---|---|
| `mcpserver` を消し、ツールを直接モジュールに登録する | 9 本のツールと試験の登録の形がすべて変わる。薄い層を残せば、ツールは変わらない |
| `transport` を消し、呼び出し側が in と out を渡す | 呼び出し側が変わり、得るものが無い |

## References

- 組織 ADR-030、ADR-025、ADR-021 §4
- nlink-jp/mcp v0.3.0: `docs/ja/server-migration.ja.md`
- asn-lookup ADR-0001（実際の相手の測り直し）
- issue nlink-jp/data-toolbox-mcp#1
