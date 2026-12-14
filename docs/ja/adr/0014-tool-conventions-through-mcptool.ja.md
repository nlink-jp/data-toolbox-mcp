# ADR-0014: ツールの作法を nlink-jp/mcptool にする

| 項目 | 値 |
|-------|-----|
| Status | **Accepted**（2026-11-28） |
| Date | 2026-11-28 |
| Binds | data-toolbox-mcp |
| Decision makers | nlink-jp maintainers |
| Triggered by | 組織 ADR-031（MCP のツールの作法を 1 つのモジュールに置き、サーバは写すのをやめる）。issue nlink-jp/data-toolbox-mcp#2 |

## Context

ADR-0013 で、プロトコル層を nlink-jp/mcp に移した。その上の作法は、このリポに写したままだった。
- `internal/mcpserver`（登録の API、`_meta` を ctx に載せる `RequestMeta`、結果の `RawResult`、エラーの書き出し）と `internal/transport`
- `internal/tools/args.go` の `decodeArgs`・`argNames`
- `internal/toolerr` のエラーの型（`Error`・`New`・`Newf`・`WithDetails`・`Is`）
- `internal/workdir`（pathguard の判定を `_meta` とエラーの型に取り次ぐ層）
- 起動の差し替え口（`cmd` の `notifyContext`・`serveStdin`・`serveStdout`）
- 管の上のクライアントと、手で書いた試験の助け

data-toolbox-mcp は家系 C の参照実装である（mcptool の移行の方針 §7）。

## Decision

mcptool の移行の方針（`docs/ja/migration.ja.md`、v0.1.5 まで）に従う。このリポに当てはまる項目は次のとおり。

1. **消すもの（方針 §1）**: `internal/mcpserver`・`internal/transport`・`internal/workdir`・`decodeArgs`。`internal/toolerr` はコードの定数だけの包みにする。エラーは `mcptool.NewError`・`Errorf`・`WithDetails` で作る。
2. **ツールの登録（方針 §2.1）**:
   - 引数を取る 8 本は、引数の構造体を `mcptool.Add` で登録する。各ツールの関数（`LoadData` など）は、生の引数ではなく、その構造体を受け取る。
   - `describe_runtime` は `AddNoArgs` で登録する。いまのスキーマは空の `properties: {}` を持つので、そのまま残す。
   - スキーマと構造体の名前の集合は、どのツールでも一致していた（登録が確かめる）。
3. **ハンドラとエラー（方針 §2.2）**:
   - 必須の引数が無い・`null` のときは、mcptool が `missing_argument` で断る（`details.argument`）。
   - 空の文字列（`workspace_id`・`file_path`・`table_name`・`code`、空白だけの `sql`）と空の `paths` は、ハンドラの中で `invalid_arguments` にして、`details.argument` に名前を入れる。いまは、まとめて `missing_argument`（「workspace_id and sql are required」など）で返していた。
   - ほかのコード（`invalid_workspace_id`・`invalid_table_name`・`path_not_allowed`・`work_dir_*`・`workspace_failed`・`container_failed`・`script_*`・`unsupported_language`）は、いまのまま。
4. **結果（方針 §2.2）**: `attach_files` は、ブロックを並べて `mcptool.Blocks` で返す（いまの `RawResult`）。ほかのツールは値を返し、mcptool が 1 行の JSON にする。
5. **work_dir（方針 §2.4）**: `mcptool/workdir` を使う。`Resolve`・`CheckBeneath`・`Where`・`Sensitive` は、いまの `internal/workdir` と同じ pathguard の判定・コード・文言・details を返す。このサーバの設定の場所を守ることと、`work_dir_required` の一文（`requiredHint`）は、`pgwd.Options` で渡す。
6. **起動（方針 §2.3）**: `newServer` は `mcptool.New` でサーバを作り、`tools.Register` で登録する。`runServe` は `serve.Run` で動かす（標準入出力とロガーは `serve.Options`）。`instructions` は作るときに `mcptool.Info` に入れる（いまの `SetInstructions`）。`stop_on_exit` の片づけは、いまと同じく `Serve` の後に行う。
7. **試験（方針 §5）**:
   - ツールの試験は `tooltest` の上に書き直す。ツールの関数を直に呼ぶ試験は、引数の構造体を渡す。
   - `tooltest.ProbeMatrix` を 1 本と、`tooltest.SchemaContract` を 1 本置く。パスを返すツールを名指しする（どれも `work_dir` を必須にしている）。
   - 引数の誤りのコードは丸ごと比べ、ハンドラの中の検査は 1 つずつ `details.argument` まで押さえる。
   - 移行の前後は `mcpsnap` で突き合わせる。前の記録は v0.9.0（いま入っている版）で取る。
8. **依存**: `github.com/nlink-jp/mcptool` v0.1.5 を足す。`work_dir` を取るサーバの下限は v0.1.5 である（ADR-031 §3）。v0.1.3 までは、必須の `work_dir` を `_meta` だけで渡す呼び出し（組織 ADR-021 §2。gem-agent・lagent の道）を `missing_argument` で断っていた。v0.1.4 は、どちらも無い呼び出しを、§4 の `work_dir_required` ではなく `missing_argument` で断っていた（この移行の e2e で見つけた）。どちらもこの移行で見つけ、mcptool で直した。どのツールも作業ディレクトリを `resolveWorkDir`（`Resolve`）で得ており、引数の欄を直に使わない。
9. **版**: minor を上げる（v0.10.0）。

## 外から見える変化（mcptool の詳細設計 §5.1 から）

- `<`・`>`・`&` が逃がされずに届く。たとえば `query_data` の行の値の `&` が `\u0026` ではなく `&` で届く。値は同じ。
- 未知の名前・型の誤りの文言が、`invalid arguments: json: unknown field "…"` から `unknown argument "…"`・`argument "…" must be …` になり、`details.argument` に名前が入る。コードは、いまと同じ `invalid_arguments`。
- 必須の引数が無いときの `missing_argument` に `details.argument` が入る。空の文字列と空の `paths` は `invalid_arguments` になる（上の 3）。
- 誤りが重なった呼び出しで、最初に返す誤りが変わりうる（未知 → 必須 → 型の順）。
- コードの無い誤りがハンドラから返ったとき、平文ではなく `internal_error` の JSON になる。結果の書き出しの失敗も、プロトコルの誤り（-32603）ではなく `internal_error` の結果になる。
- `work_dir` が引数にも `_meta` にも無いときは、いまと同じく `work_dir_required`（このサーバの一文つき）である。
- 終わるときの信号: `serve.Run` は、`Serve` が戻るとすぐに信号の受け取りをやめる。そのため、1 回目の Ctrl+C の後の `stop_on_exit` の片づけ（コンテナを止める）を、2 回目の Ctrl+C が途中で切れるようになった。いままでは、片づけが終わるまで 2 回目を受け取らなかった。mcptool の決まり（止まらない後片づけから抜ける手段を残す）に従う。切れたときに止まらなかったコンテナは動いたまま残る。起動のときに探して片づける処理は無い。同じ `work_dir` と `workspace_id` で次に使われたときに付け直されるか、`delete_workspace`（または `podman`）で消すまで残る。**[ADR-0015](0015-containers-end-with-their-server.ja.md) で改めた（2026-12-14）**: クライアントは stdin を閉じた後に 1 回目の SIGTERM を送るので、1 回目の信号でも片づけが切れていた。これを見落としていた。いまは片づけが終わるまで信号を持つ（片づけは 1 秒もかからず、上限は 30 秒）。起動のときに、持ち主のいないコンテナを掃除する。

これらの変化は 1 つのコミットにまとめる。どれも殻を mcptool に替えたことから生じ、ほかと切り離しては得られない。

## 見つけた不具合（移行で閉じる）

- `argNames` は、json の名前を持たない欄を大文字小文字を問わず受け入れていた（潜在。いまの引数の型はどれも名前を持つ）。mcptool は名前の無い欄を登録で断る。
- コードの無い平文のエラーが返りえた（方針 §4）。

## Consequences

- `internal/tools` には、ツール・スキーマ・コードの一覧だけが残る。
- 作法の不具合は mcptool の 1 回の修正で直り、下限を上げれば届く。

## Alternatives considered

| 案 | 採らない理由 |
|---|---|
| ツールの関数に生の引数を残し、登録だけ mcptool にする（`AddRaw`） | 引数を読む写しが残る。`AddRaw` は、生の引数がほんとうに要るツールだけのもの（方針 §2.1） |
| 空の文字列を、いまのとおり `missing_argument` で返す | 方針 §2.2（利用者の判断、2026-11-28）に反する。`missing_argument` は「無い」「null」だけで、空の値は引数の誤りである |

## References

- 組織 ADR-031、ADR-030、ADR-021 §4・§9
- nlink-jp/mcptool v0.1.5: `docs/ja/migration.ja.md`、`docs/ja/design.ja.md` §2.3・§5.1
- ADR-0011（work_dir の契約）、ADR-0012（pathguard）、ADR-0013
- issue nlink-jp/data-toolbox-mcp#2
