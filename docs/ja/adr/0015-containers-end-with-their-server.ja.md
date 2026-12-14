# ADR-0015: コンテナはサーバとともに終わる

| 項目 | 値 |
|-------|-----|
| Status | **Accepted**（2026-12-14） |
| Date | 2026-12-14 |
| Binds | data-toolbox-mcp |
| Decision makers | nlink-jp maintainers |
| Triggered by | 不具合報告「サーバ終了後もワークスペースのコンテナが止まらずに残る」（2026-12-14）。ADR-0014 の「終わるときの信号」を改める |

## Context

`stop_on_exit = true` でも、`data-toolbox-mcp-*` のコンテナが Running や Exited のまま残っていた。調べると、残る道が 2 つあった。

**1. クライアントが終わるとき。** v0.10.0 で実測した。3 つのワークスペースを作り、stdin を閉じ、1.5 秒後に SIGTERM を送った。プロセスは SIGTERM ですぐに終わり（終了コード -15）、3 個のうち 2 個が Running、1 個が Exited（137）で残った。原因は次の 3 つが重なったこと。

- **止めるのに毎回 10 秒かかる。** コンテナの PID 1 は `sleep infinity` で、SIGTERM を無視する。`podman stop` は `StopTimeout` の 10 秒を待ってから SIGKILL を送る。実測では、`podman stop` が 10.12 秒、`podman rm -f -t 0` が 0.19 秒だった。
- **片づけが直列。** `Manager.Cleanup` は `Release`（stop → rm）をワークスペースごとに順に呼ぶ。合計で「10 秒 × 個数」かかる。
- **片づけの途中で届いた信号で終わる。** クライアントは stdin を閉じ、その数秒後に SIGTERM を送る。stdin が閉じると `serve.Run` は戻り、信号の受け取りをやめる。そのため 1 回目の SIGTERM で、`defer` の片づけの途中でプロセスが終わる。ADR-0014 は「1 回目の Ctrl+C の後、2 回目で片づけを切れる」と書いたが、EOF の後に 1 回目の信号が来る道を見落としていた。最初の `podman stop` は親が死んでも走り続けるので、1 個は Exited で残り、残りは Running で残る。

**2. `make test` のとき。** `internal/tools` のユニット試験のサーバ（`newTestServer`）は本物の `podman` を呼ぶクライアントを使っていた。`TestMetaAndArgumentGiveTheSameAnswer` は `describe_workspace` を呼ぶ。そのため、試験を流すたびに `t.TempDir()` の下に `nope` のコンテナが作られ、誰も消さなかった。報告の時点で、v0.10.0 の作業日（2026-11-29）に作られた `nope` が 10 個 Running で残っていた。報告の「最長 2 週間動き続けていた」のはこれらだった。

ほかにも 2 つの欠けが見つかった。

- **Exited のコンテナに付け直す。** `Ensure` は名前でコンテナを見つけると、状態を見ずにその ID を使った。Exited のコンテナへの `podman exec` は 125（`container state improper`）で失敗する。そのため、片づけが途中で切れて Exited で残ったワークスペースや、Podman machine の再起動を挟んだワークスペースは、`delete_workspace` するまで `execute_code` が通らなかった。
- **残りものを後から見つける処理が無い。** architecture §6.4 は「起動時と終了時にラベルで孤児を見つける」と書くが、配線されていなかった（`ListByLabel` は呼び出し元がない）。architecture §5.3 の「コンテナが消えたら手持ちを捨て、次の呼び出しで作り直す」も、実装されていなかった。

サーバのプロセスは、クライアントのセッションごとに 1 本ずつ立つ。複数のプロセスが同じ Podman を並んで使う。ラベル `app=data-toolbox-mcp` の付いたコンテナを全部消すと、ほかのセッションが使っているコンテナも壊す。

## Decision

1. **コンテナを消すときは `podman rm -f -t 0` を 1 回だけ呼ぶ。** `podman stop` は使わない。`Release`・`Delete`・`Cleanup`・起動時の掃除のどれもこの 1 つ（`PodmanClient.Remove`）を通る。コンテナは状態を持たず、データはホスト側の `/work` にあるので、待っても守れるものはない。`sleep` が SIGTERM を無視する以上、猶予は 10 秒待つだけになる。`podman run --init` は採らない。`rm -t 0` だけで足りるうえ、`--init` はコンテナを作り直すまで効かないが、`rm -t 0` は既にあるコンテナにも効く。
2. **`Cleanup` は並列に消し、全体を 30 秒（`cleanupTimeout`）で打ち切る。** 打ち切られて残ったコンテナは、次の決定 4 の掃除が拾う。
3. **片づけが終わるまで信号を持つ。** `runServe` は、`serve.Run` と片づけを `holdSignals` の中で呼ぶ（voice-studio-mcp と同じ形。組織の mcptool の作法「子の資源を持つサーバは片づけ終わるまで信号を持つ」）。片づけの途中に届いた SIGINT・SIGTERM は受け流す。ADR-0014 の「2 回目の Ctrl+C で片づけを切れる」は改める。止まらない片づけから抜ける道は、決定 2 の 30 秒の上限と SIGKILL が受け持つ。
4. **持ち主を記録し、起動時に持ち主のいないコンテナを掃除する。**
   - `stop_on_exit = true` のプロセスが作るコンテナには、ラベル `owner_pid`（そのプロセスの PID）と `owner_started`（`ps -o lstart=` で読む、そのプロセスの起動時刻）を付ける。このラベルは「持ち主とともに終わる」という意味である。
   - サーバは起動のたびに、裏で（`initialize` を待たせずに）ラベル `app=data-toolbox-mcp` のコンテナを並べる。持ち主のラベルがあり、その持ち主がもういないコンテナを ID で消す。持ち主がいないとは、その PID のプロセスが無いか、あってもその起動時刻が違う（PID が使い回された）ことをいう。
   - 確かめられないとき（`ps` が動かない、ラベルが読めない）は消さない。
   - 持ち主のラベルが無いコンテナは消さない。`stop_on_exit = false` のプロセスが作ったもの（残すのが意図）と、v0.10.0 以前に作られたものがこれにあたる。後者は、まだ動いている古い版のプロセスが使っているかもしれない。
   - 持ち主の判定は、サーバと同じ機械（同じ PID の空間）のプロセスが作ったコンテナであることを前提にする。
5. **`Ensure` は、名前で見つけたコンテナを状態と持ち主で振り分ける。**
   - running でない（Exited など）とき：消して作り直す。
   - running で、持ち主のラベルがあり、持ち主がいないとき：消して作り直す。付け直すと、別のプロセスの掃除が使用中に消してしまうから。
   - running で、持ち主が生きているか、持ち主のラベルが無いとき：これまでどおり付け直す。
6. **`Exec` は、podman 自身の失敗（終了コード 125）のあと、コンテナが running でなければ手持ちを捨て、エラー（`container_failed`）を返す。** 次の呼び出しの `Ensure` が新しいコンテナを作る（architecture §5.3）。コードは自動では再実行しない。途中まで走ったかを確かめられないからである。スクリプト自身が 125 で終わったとき（コンテナは running）は、これまでどおり結果として返す。
7. **ユニット試験は `podman` に触れない。** `internal/tools` の `newTestServer` と `cmd` の試験は、存在しない実行ファイルを指す `PodmanClient`（`NewPodmanClientAt`）を使う。本物の `NewPodmanClient` を呼んでよいのは、オプトインの `integration_test.go` だけ（`TestUnitTestsNeverReachPodman` が構文木で押さえる）。
8. **片づけと掃除の始まりと終わりを info で記録する。**

## Consequences

- クライアントが終わるときの片づけは、10 秒 × 個数から 1 秒未満になる。stdin を閉じた後に SIGTERM が来ても、片づけは切れない。
- SIGKILL などで片づけが一度も動かなかったコンテナは、次にどれかのサーバが起動したときに消える。
- 片づけの途中の Ctrl+C では止まらない（最長 30 秒）。急ぐときは SIGKILL で止められる。止めたときに残ったコンテナは、次の起動時に消える。
- 既に残っている、持ち主のラベルの無いコンテナ（v0.10.0 以前のもの）は自動では消えない。README に、ほかのセッションが使っていないときに消すための 1 行を載せる。Exited のものは、同じワークスペースが次に使われたときに作り直される。
- ラベルの意味（持ち主とともに終わる）が変わると、掃除の対象が変わる。`owner_pid` と `owner_started` は、`stop_on_exit = true` のプロセスだけが付ける。
