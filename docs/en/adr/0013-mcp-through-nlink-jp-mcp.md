# ADR-0013: The MCP protocol layer becomes nlink-jp/mcp — both eras

| Field | Value |
|-------|-------|
| Status | **Accepted** (2026-11-28) |
| Date | 2026-11-28 |
| Binds | data-toolbox-mcp |
| Decision makers | nlink-jp maintainers |
| Triggered by | Organization ADR-030 (every MCP implementation speaks both eras and takes its protocol layer only from nlink-jp/mcp); issue nlink-jp/data-toolbox-mcp#1 |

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
   the one `internal/logging` builds.
5. **Behaviour that changes (policy §4)**:
   - An unknown tool is -32602 instead of -32601; `ping` gets `{}` instead of -32601.
   - `tools/*` before initialize is -32602, and so are `arguments` that is not an object.
   - A request with `"id":null` gets -32600 (it was silent, as a notification).
   - The line cap goes from 1 MiB to 16 MiB; a line over it gets -32600 and reading goes on (it stopped). A blank line
     is no longer answered (it got -32700).
   - A failed write to stdout stops the server (it was logged and reading went on).
   - The version moves from a fixed 2024-11-05 to legacy negotiation and the modern era.
   - SIGINT and SIGTERM (`signal.NotifyContext`) return at once, even mid-read; `Serve` returns nil, so the caller's
     `context.Canceled` check goes.
6. **Cancellation (policy §5)**: `notifications/cancelled` cancels the call's ctx and stops `podman exec`. That is the
   path today's time limit (`timeout_seconds`) already takes (the ctx kills `exec.CommandContext`), so a cancellation
   behaves as a time limit running out. Neither jobs nor workspace cleanup depend on the call's ctx.
7. **Dependency**: `github.com/nlink-jp/mcp` is added.
8. **Version**: minor (v0.9.0).

## Defects found (fixed in their own fix commit)

- The nine tools read their arguments with plain `json.Unmarshal`, so an undeclared argument (a misspelt `work_dir`,
  say) was dropped silently. Organization ADR-021 §4 asks for both `additionalProperties: false` and
  `DisallowUnknownFields`; the schemas were closed but the server-side refusal was missing. A shared `decodeArgs` now
  refuses, by name, an undeclared argument and a declared one spelt in another case (with a test over every tool).

## Consequences

- Modern-only clients reach it too; legacy clients are answered as before.
- Tests run through the module's `client` (`internal/mcpserver`, `cmd`). The protocol-detail test (parse errors)
  went; a test against the three probe clients was added. The e2e stays a stand-in for the client (ADR-030 §6's
  exemption is requested in issue nlink-jp/.github#2).

## Alternatives considered

| Alternative | Why not |
|---|---|
| Drop `mcpserver` and register the tools on the module directly | Every tool's and test's registration would change; the thin layer leaves the tools unchanged |
| Drop `transport` and have the caller pass in and out | The caller would change; keeping it also keeps passing a dup'ed stdout |

## References

- Organization ADR-030, ADR-025, ADR-021 §4
- nlink-jp/mcp v0.3.0: `docs/en/server-migration.md`
- asn-lookup ADR-0001 (the re-measured peers)
- Issue nlink-jp/data-toolbox-mcp#1
