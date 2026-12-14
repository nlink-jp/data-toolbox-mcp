# ADR-0014: The tool conventions come from nlink-jp/mcptool

| Field | Value |
|-------|-------|
| Status | **Accepted** (2026-11-28) |
| Date | 2026-11-28 |
| Binds | data-toolbox-mcp |
| Decision makers | nlink-jp maintainers |
| Triggered by | Organization ADR-031 (the MCP tool conventions live in one module; the servers stop copying them). Issue nlink-jp/data-toolbox-mcp#2 |

The Japanese version (`docs/ja/adr/0014-tool-conventions-through-mcptool.ja.md`) is the source.

## Context

ADR-0013 moved the protocol layer onto nlink-jp/mcp. The conventions on top of it stayed copied here:
- `internal/mcpserver` (the registration API, `RequestMeta` carrying `_meta` on the ctx, the `RawResult` result, writing errors) and `internal/transport`;
- `internal/tools/args.go`'s `decodeArgs` and `argNames`;
- `internal/toolerr`'s error type (`Error`, `New`, `Newf`, `WithDetails`, `Is`);
- `internal/workdir` (the layer carrying pathguard's judgement onto `_meta` and the error type);
- the startup seams (`cmd`'s `notifyContext`, `serveStdin`, `serveStdout`);
- the pipe clients and hand-written test helpers.

data-toolbox-mcp is family C's reference migration (mcptool's migration policy §7).

## Decision

This follows mcptool's migration policy (`docs/en/migration.md`, up to v0.1.5). What applies here:

1. **What goes (policy §1)**: `internal/mcpserver`, `internal/transport`, `internal/workdir` and `decodeArgs`. `internal/toolerr` becomes a package of code constants only; errors are made with `mcptool.NewError`, `Errorf` and `WithDetails`.
2. **Registering tools (policy §2.1)**:
   - the eight tools that take arguments are registered with their argument structs through `mcptool.Add`; each tool's function (`LoadData` and the rest) takes that struct instead of raw arguments;
   - `describe_runtime` through `AddNoArgs`; today's schema carries an empty `properties: {}`, which stays;
   - each tool's schema and struct name the same set (registration checks it).
3. **Handlers and errors (policy §2.2)**:
   - a required argument absent or `null` is refused by mcptool as `missing_argument` (`details.argument`);
   - an empty string (`workspace_id`, `file_path`, `table_name`, `code`, a blank `sql`) and an empty `paths` are `invalid_arguments` inside the handler, with the name in `details.argument`. Today they are answered together as `missing_argument` ("workspace_id and sql are required" and the like);
   - the other codes (`invalid_workspace_id`, `invalid_table_name`, `path_not_allowed`, `work_dir_*`, `workspace_failed`, `container_failed`, `script_*`, `unsupported_language`) stay.
4. **Results (policy §2.2)**: `attach_files` returns its blocks through `mcptool.Blocks` (today's `RawResult`); the other tools return values, which mcptool writes as one-line JSON.
5. **The work directory (policy §2.4)**: `mcptool/workdir`. `Resolve`, `CheckBeneath`, `Where` and `Sensitive` return the same pathguard judgement, codes, wording and details as today's `internal/workdir`. Protecting this server's config directory and the `work_dir_required` sentence (`requiredHint`) are passed through `pgwd.Options`.
6. **Serving (policy §2.3)**: `newServer` builds the server with `mcptool.New` and registers the tools with `tools.Register`; `runServe` runs it with `serve.Run` (the streams and the logger through `serve.Options`). `instructions` go into `mcptool.Info` at creation (today's `SetInstructions`). `stop_on_exit`'s cleanup runs after `Serve`, as today.
7. **Tests (policy §5)**:
   - tool tests are rewritten on `tooltest`; a test that calls a tool's function directly passes its argument struct;
   - one `tooltest.ProbeMatrix` and one `tooltest.SchemaContract`, naming the tools that return a path (each requires `work_dir`);
   - argument error codes are compared whole, and each check inside a handler is pinned down to `details.argument`;
   - before and after are compared with `mcpsnap`; the before record is v0.9.0 (the installed version).
8. **Dependency**: `github.com/nlink-jp/mcptool` v0.1.5, the floor for a server taking `work_dir` (ADR-031 §3). Up to v0.1.3 a call naming a required `work_dir` only in `_meta` (organization ADR-021 §2, the gem-agent and lagent channel) was refused as `missing_argument`; v0.1.4 refused a call with neither as `missing_argument` instead of §4's `work_dir_required` (found by this migration's e2e). This migration found both, and mcptool fixed them. Every tool gets its work directory through `resolveWorkDir` (`Resolve`), never from the argument field directly.
9. **Version**: a minor bump (v0.10.0).

## Changes clients will see (from mcptool's design §5.1)

- `<`, `>` and `&` arrive unescaped — an `&` in a `query_data` row arrives as `&`, not `\u0026`. The values are the same.
- An unknown name or a wrong type is worded `unknown argument "…"` / `argument "…" must be …` instead of `invalid arguments: json: unknown field "…"`, with the name in `details.argument`. The code stays `invalid_arguments`.
- `missing_argument` for a required argument left out carries `details.argument`. An empty string and an empty `paths` become `invalid_arguments` (3 above).
- With several problems in one call, the first one reported may change (unknown → missing → type).
- An error without a code returned by a handler becomes `internal_error` JSON instead of plain text, and a result that cannot be encoded becomes an `internal_error` result instead of a protocol error (-32603).
- A call with `work_dir` in neither the arguments nor `_meta` is `work_dir_required` (with this server's sentence), as today.
- Signals at the end: `serve.Run` stops taking signals as soon as `Serve` returns, so a second Ctrl+C can cut short `stop_on_exit`'s cleanup (stopping containers) after the first; until now the second was not taken until the cleanup finished. This follows mcptool's rule (a way out of a cleanup that hangs). A container the cut cleanup did not stop keeps running: nothing looks for it at start. It is reattached when the same `work_dir` and `workspace_id` are used again, or stays until `delete_workspace` (or `podman`) removes it. **Amended by [ADR-0015](0015-containers-end-with-their-server.md) (2026-12-14)**: this missed that a client's first SIGTERM comes after it closes stdin, so even the first signal cut the cleanup short. The signals are now held until the cleanup is done, which is bounded by 30 seconds and takes under a second, and a server's start sweeps the containers whose owner is gone.

These changes share one commit: each follows from swapping the shell for mcptool, and none can be had without the others.

## Defects found (closed by the migration)

- `argNames` accepted a field without a json name in any case (latent: every argument field today has a name). mcptool refuses an unnamed field at registration.
- A plain-text error without a code could be returned (policy §4).

## Consequences

- `internal/tools` keeps only the tools, their schemas and the list of codes.
- A defect in a convention is fixed once in mcptool and reaches this server by a floor raise.

## Alternatives considered

| Alternative | Why not |
|---|---|
| Keep raw arguments in the tool functions and register through mcptool only (`AddRaw`) | The argument-reading copy stays. `AddRaw` is for a tool that truly needs its raw arguments (policy §2.1) |
| Keep answering an empty string as `missing_argument` | Against policy §2.2 (the owner's decision, 2026-11-28): `missing_argument` is absent or `null` only; an empty value is an argument error |

## References

- Organization ADR-031, ADR-030, ADR-021 §4 and §9
- nlink-jp/mcptool v0.1.5: `docs/en/migration.md`, `docs/en/design.md` §2.3 and §5.1
- ADR-0011 (the work-dir contract), ADR-0012 (pathguard), ADR-0013
- Issue nlink-jp/data-toolbox-mcp#2
