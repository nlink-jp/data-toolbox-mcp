# ADR-0013: The MCP protocol layer becomes nlink-jp/mcp — both eras

| Field | Value |
|-------|-------|
| Status | **Accepted** (2026-11-28) |
| Date | 2026-11-28 |
| Binds | data-toolbox-mcp |
| Decision makers | nlink-jp maintainers |
| Triggered by | Organization ADR-030 (every MCP implementation speaks both eras and takes its protocol layer only from nlink-jp/mcp); issue nlink-jp/data-toolbox-mcp#1 |

> Note (2026-11-29): `decodeArgs`, `internal/mcpserver`, `internal/transport`, `toolerr.Error` named here were replaced by nlink-jp/mcptool in ADR-0014 (organization ADR-031): tool registration, argument decoding, errors and serving are mcptool's. This record's decision itself stands.

## Context

`internal/mcpserver`, `internal/transport` and `internal/jsonrpc` were a hand-written stdio MCP server, fixed at
2024-11-05 and speaking the legacy era only (the `initialize` handshake), so a modern-only client of the 2026-07-28
revision could not reach it. data-toolbox-mcp is the reference implementation of family C (mcpserver; nlink-jp/mcp's
server-migration §1). The re-measurement of the real peers (2026-11-27, ADR-030 §7) is recorded in asn-lookup's
ADR-0001: Claude Code 2.1.311, gem-agent and lagent are all dual-era.

## Decision

Follow the common policy (nlink-jp/mcp's `docs/en/server-migration.md`, v0.3.0), with these items for this
repository:

1. **The shape seen from outside stays (policy §2).** `mcpserver.New(name, version, transport, logger)`,
   `RegisterTool`, `Tools`, `SetInstructions`, `RequestMeta`, `WithRequestMeta`, `RawResult` and `ContentBlock` stay.
   `Serve(ctx)` calls `AddTool` in registration order, then `ToolServer.Serve`. Each handler's `(any, error)` becomes
   the same result as today (a `RawResult` verbatim, any other value one JSON text block, a `*toolerr.Error` its JSON
   as an isError, any other error its text as an isError). `req.Meta` goes into the ctx, readable through
   `RequestMeta`.
2. **Transport (policy §2)**: `transport.NewStdioTransport(in, out)` stays as the holder of the two streams (`In`,
   `Out`); its 1 MiB `bufio.Scanner` and read/write code go. `internal/jsonrpc`, used only by the protocol layer, goes.
3. **A name for tests (policy §6)**: `Call(ctx, name, args)` is added, for tests that drive every tool directly.
4. **Options (policy §2)**: `Workers` 1 (the workspace manager assumes serial calls), `QueueDepth` 256; the logger is
   the one `internal/logging` builds (without one, `New` logs Warn and above to stderr).
5. **Behaviour that changes (policy §4)**:
   - An unknown tool is -32602 instead of -32601; `ping` gets `{}` instead of -32601.
   - `tools/*` before initialize is -32602, and so are `arguments` that is not an object.
   - A request with `"id":null` gets -32600 (it was silent, as a notification).
   - The line cap goes from 1 MiB to 16 MiB; a line over it gets -32600 and reading goes on (it stopped). A blank line
     is no longer answered (it got -32700).
   - A failed write to stdout stops the server (it was logged and reading went on).
   - A panic in a tool is answered -32603 and the server goes on.
   - The version moves from a fixed 2024-11-05 to legacy negotiation and the modern era.
   - SIGINT and SIGTERM (`signal.NotifyContext`) cancel the server's ctx, even mid-read: the running call is
     cancelled and `Serve` returns within the module's shutdown grace (5 s); it returns nil, so the caller's
     `context.Canceled` check goes.
6. **Cancellation (policy §5)**: `notifications/cancelled` cancels the call's ctx, and a cancellation behaves as the
   time limit (`timeout_seconds`) running out: the ctx kills the `podman exec` client, and the command is then killed
   inside the container as well (killing the client alone leaves it running — measured, see the defects below).
   Creating, stopping and removing a container run apart from the call's cancellation, bounded by a timeout, and what
   was created is recorded, so `Cleanup` stops it.
7. **Dependency**: `github.com/nlink-jp/mcp` is added.
8. **Version**: minor (v0.9.0).

## Defects found (fixed in their own fix commit)

- The nine tools read their arguments with plain `json.Unmarshal`, so an undeclared argument (a misspelt `work_dir`,
  say) was dropped silently. Organization ADR-021 §4 asks for both `additionalProperties: false` and
  `DisallowUnknownFields`; six of the nine schemas were closed (the other three below) and the server-side refusal was missing everywhere. A shared `decodeArgs` now
  refuses, by name, an undeclared argument and a declared one spelt in another case (with a test over every tool).
- Three of the nine schemas (`load_data`, `query_data`, `execute_code`) lacked `additionalProperties: false`
  (ADR-021 §10). They are closed, and a test reads every registered schema.
- Once the module cancelled calls, a cancellation reached `podman run` and `podman rm` and killed them half-way: a
  container could be created and never recorded (so `Cleanup` never stopped it), and a failed removal left the cached
  handle behind. They now finish apart from the cancellation; `Delete` forgets the handle first.
- SIGKILL to the `podman exec` client — what a time limit or a cancellation does — left the command running inside
  the container (measured with podman 5 on macOS): a timed-out `execute_code` kept its Python going. The command is
  now killed inside the container too, matched by its command line, whose script name is random per call; a process
  the code itself starts under another command line is not followed. An integration test fails without the kill.

## Consequences

- Modern-only clients reach it too; legacy clients are answered as before.
- Tests run through the module's `client` (`internal/mcpserver`, `cmd`). The protocol-detail test (parse errors)
  went; a test against the three probe clients was added. The e2e stays a stand-in for the client (ADR-030 §6's
  exemption is requested in issue nlink-jp/.github#2).

## Alternatives considered

| Alternative | Why not |
|---|---|
| Drop `mcpserver` and register the tools on the module directly | Every tool's and test's registration would change; the thin layer leaves the tools unchanged |
| Drop `transport` and have the caller pass in and out | The caller would change, for no gain |

## References

- Organization ADR-030, ADR-025, ADR-021 §4
- nlink-jp/mcp v0.3.0: `docs/en/server-migration.md`
- asn-lookup ADR-0001 (the re-measured peers)
- Issue nlink-jp/data-toolbox-mcp#1
