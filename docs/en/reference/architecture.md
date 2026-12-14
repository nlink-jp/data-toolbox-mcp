# Architecture: data-toolbox-mcp

> Status: Draft (Phase 0)
> Date: 2026-06-05

This document describes the overall architecture of `data-toolbox-mcp`, building on ADR-0001 through ADR-0005 (Phase 0) plus ADR-0006 / ADR-0007 (added in v0.2.0), ADR-0008 / ADR-0009 (added in v0.3.0), and ADR-0010 (added in v0.4.0). Details settled during implementation (library picks, function names, the final JSON Schema for tools) are out of scope here.

## 0. Binary layout — single binary + subcommands

`data-toolbox-mcp` is one Go binary that switches function via subcommands (per the `feedback_single_binary_subcommand` memory pattern):

| Subcommand | Purpose |
|------------|---------|
| `serve` (or no argument) | Start the MCP stdio server (the remainder of this document targets serve mode) |
| `build-runtime` | Unpack the `go:embed`-bundled Dockerfile and run `podman build` to produce the runtime image (ADR-0005) |
| `doctor` | Environment diagnostics: Podman presence, `podman machine` state, runtime image presence, config validity |
| `version` | Show version |

This packages the MCP server, build tool, and diagnostic into a single binary, simplifying distribution and consistency management.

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

Primary data flows:

- **load_data**: MCP server reads a host file (anything not in the credential blacklist) and asks Python inside the container to load it into DuckDB
- **query_data**: Python inside the container runs SQL and returns a JSON array
- **execute_code**: Python inside the container runs arbitrary code and returns stdout/stderr/exit_code

## 2. Process boundaries (trust)

| Entity | Trust level | Rationale |
|--------|-------------|-----------|
| MCP client (LLM) | Semi-trusted | User-chosen software, but LLM-generated code is unpredictable |
| MCP server process | Trusted | Built and signed by this project |
| Podman container | Semi-trusted | Runs LLM-generated code inside |
| Host filesystem, ordinary paths | Trusted | The caller could read them itself |
| Host filesystem, credential locations | Trusted but blocked | Server denies at the boundary (a floor, not a sandbox) |
| `<work_dir>/<ws>/` | Trusted | The caller's directory, materialized by the server |

Guards:

- LLM → MCP server: stdio only; coarse schema check before JSON-RPC dispatch
- MCP server → host fs: credential blacklist, checked on the path as given and after symlink resolution
- MCP server → container: `podman exec` only, with input-size limits
- Container → host: only `/work` and the DuckDB file are mounted; `network=none` blocks external traffic

## 3. Data flow (happy path)

### 3.1 load_data(workspace_id, file_path, table_name)

```
1. MCP server validates workspace_id ([a-zA-Z0-9_-]{1,64})
2. MCP server checks file_path against the credential blacklist (both spellings)
3. MCP server asks Workspace Manager to ensure(workspace_id)
   - not in in-memory map → `podman container ls`; if missing, `podman run`; if present, attach
4. MCP server copies the host file_path to <work_dir>/<ws>/work/_upload/<fname>
5. MCP server runs `podman exec` to instruct Python to "duckdb: CREATE TABLE table_name AS SELECT * FROM read_csv_auto('/work/_upload/<fname>')"
6. Python inserts into the DuckDB file and returns {rows, schema} on stdout as JSON
7. MCP server parses the JSON and returns {rows_loaded, schema} to the MCP client
```

### 3.2 query_data(workspace_id, sql)

```
1. MCP server validates and ensures workspace_id (same as load_data)
2. MCP server auto-appends LIMIT 20000 if no LIMIT is present (outer LIMIT wrap). The default is configurable via `[query] default_row_limit`
3. MCP server `podman exec`s Python to run the SQL
4. Python executes the SQL against DuckDB and returns a JSON array on stdout
5. If the row count hit the LIMIT, MCP server issues an additional `SELECT COUNT(*) FROM (user_sql) sub` to fetch the true total (v0.4.0 / ADR-0010).
6. Returns {rows, row_count, limit_applied, limit_reached, truncated, total}. If not truncated, total = row_count; if truncated, total comes from the internal COUNT(). If the COUNT() itself times out, total is null and total_unavailable_reason is set.
7. If the error mentions "Table ... does not exist" (CatalogException), MCP server augments the structured `script_failed` error's `details` with missing_table / available_tables_in_this_workspace / other_workspaces hints from SHOW TABLES + Manager.List() (v0.4.0).
```

### 3.3 execute_code(workspace_id, language, code)

```
1. MCP server checks language == "python" (else unsupported_language error)
2. MCP server validates and ensures workspace_id
3. MCP server writes the code to <work_dir>/<ws>/work/_code/<uuid>.py
4. MCP server starts `python /work/_code/<uuid>.py` via `podman exec`
5. Python runs the code, returns stdout/stderr/exit_code
6. If finished within the timeout, return; else kill the container
7. Temp code files are retained (for debugging, with TTL cleanup planned in Phase 2)
8. Result includes host_work_dir = <work_dir>/<ws>/work/ (added in v0.2.1) so the LLM can surface where its generated artifacts live on the host.
```

### 3.4 list_workspaces() — v0.2.0 (ADR-0006)

```
1. MCP server walks the caller's work_dir via os.ReadDir
2. Each entry is passed through workspace.ValidateID; non-workspace entries are skipped
3. For each candidate:
   - last_used: mtime of <work_dir>/<id>/work/analysis.duckdb
                (falls back to the directory mtime if the DB file is absent)
   - container_state: `podman ps -a --filter 'name=^data-toolbox-mcp-<id>-<digest of work_dir>$' --format {{.State}}`
     (anchored: podman reads `name=` as an unanchored regex, so a bare name also matches longer ids and the same id under another work directory)
                      normalized to "running" / "stopped" / "absent"
4. Returns {workspaces: [{id, last_used, container_state, host_work_dir}]}
   - host_work_dir = filepath.Join(work_dir, id, "work")
```

No `Ensure` needed (disk + podman only). No side effects on containers.

In v0.2.1 the per-item `host_work_dir` field was added (ADR-0006 amendment) so the LLM knows where `/work/foo.png` lands on the host without having to ask separately.

### 3.5 delete_workspace(workspace_id, dry_run?) — v0.2.0 + v0.4.0 (ADR-0006 + ADR-0010)

```
1. MCP server validates workspace_id via workspace.ValidateID
2. Defense-in-depth: re-verify via filepath.Clean that the computed
   <work_dir>/<id> is a direct child of <work_dir>
3. dry_run = true (v0.4.0):
   - podman.FindByName + ContainerState
   - Compute host_paths and disk_usage_bytes (walked from the directory tree)
   - Return {would_delete, container_id, container_state, host_paths, disk_usage_bytes} without deleting anything
4. dry_run = false (default, existing behavior):
   - podman.FindByName looks up the container
   - If present, podman rm -f
   - Remove from in-memory Manager.workspaces map
   - os.RemoveAll(<work_dir>/<id>/) wipes the disk state
   - Return {deleted: true, workspace_id}
```

dry_run = false is irreversible. Layered with the MCP client's user-approval gate, dry_run = true lets the LLM show "this is what would be deleted" first.

### 3.6 describe_runtime() — v0.2.0 (ADR-0006)

```
1. MCP server reads static constants from internal/runtime/manifest.go
   (python_version / packages / fonts / mount_points / notes)
2. Reads config.Container.Limits.Network at request time and composes
3. Returns {python_version, container_image, packages, fonts, network, mount_points, notes}
```

No `Ensure`, no Podman call — pure static data + one config read. Intended to be called once by the LLM at session start.

**Manifest truth**: when the Dockerfile changes, `internal/runtime/manifest.go` is updated in the same commit (same discipline as ADR-0005's `go:embed` sync responsibility). Drift is caught by an e2e test (`TestE2E_v020_ManifestDrift`, run by `make e2e`) that compares the manifest against `pip list` inside the actual image: every declared package installed at exactly its declared version, and the declared Python.

### 3.7 attach_files(workspace_id, paths) — v0.3.0 (ADR-0008)

```
1. MCP server validates workspace_id (no Ensure; disk-only check)
2. For each path:
   - Resolve "/work/<sub>" or "<sub>" to <host_work_dir>/<sub>
   - filepath.Clean + <host_work_dir> prefix check (path-traversal defense)
   - os.Stat for existence + size
3. Dispatch by extension:
   - .png / .jpg / .svg / ... → image content block (base64 + mimeType)
   - .csv / .json / .md / ... → text content block (head + tail ellipsis on overflow)
   - Otherwise → metadata-only text block (host path + size + sha256)
4. Files larger than max_single_size_bytes (per-file) or beyond max_total_size_bytes (cumulative)
   are downgraded to metadata-only.
5. Build the MCP content blocks (attachBlocks) and return them as
   mcptool.Blocks (ADR-0014).
6. mcptool sends the blocks as given (regular tools are JSON-marshaled
   into a single text block).
```

No Ensure (no Podman exec; host-side reads only). The use case is letting the LLM hand back plots generated by `execute_code` without needing the user to set up "connected folders" in Claude Desktop.

### 3.8 load_from_work(workspace_id, file_path, table_name) — v0.3.0 (ADR-0009)

```
1. MCP server validates workspace_id
2. file_path must start with "/work/" (otherwise invalid_arguments)
3. Strip the /work prefix and resolve to <host_work_dir>/<sub>
4. filepath.Clean + <host_work_dir> prefix check (path-traversal defense)
5. Ensure the workspace
6. Pick a reader by extension (same table as load_data: csv / json / parquet)
7. Run a Python script via execScript:
   CREATE OR REPLACE TABLE "<table>" AS SELECT * FROM read_xxx_auto('<container_path>')
   SELECT COUNT(*) + DESCRIBE to fetch row count and schema
8. Return {rows_loaded, schema} (same shape as load_data)
```

Contrast with `load_data`: `load_data` is host → sandbox ingest (blacklist-checked); `load_from_work` is sandbox → table (only under `/work`, no host path involved).

Implementation factors the reader-pick and script assembly into a shared helper with `load_data` for DRY.

### 3.9 describe_workspace(workspace_id) — v0.4.0 (ADR-0010)

```
1. MCP server validates workspace_id and Ensures the workspace
2. podman exec runs Python: SHOW TABLES + DESCRIBE per table
3. Python emits {tables: [...]} as JSON
4. Returns {workspace_id, host_work_dir, container_state, tables: [{name, columns: [{name, type}]}]}
```

Symmetric counterpart to `list_workspaces`: the latter lists the workspaces, this one lists the contents of one workspace. Row counts (`row_count`) are excluded in v0.4.0 — SELECT COUNT across all tables is heavy; revisit via a separate ADR if demand surfaces.

## 4. State model

### 4.1 In-memory (within the server process)

```go
type WorkspaceManager struct {
    mu         sync.Mutex
    workspaces map[string]*Workspace  // key: workspace_id
}

type Workspace struct {
    ID          string
    ContainerID string  // Podman container ID
    LastUsed    time.Time
    InUse       bool    // concurrency guard per workspace
}
```

### 4.2 Disk (persistent)

```
<work_dir>/
└── <workspace_id>/
    ├── analysis.duckdb       # DuckDB data file (mounted at /work/analysis.duckdb inside the container)
    └── work/                 # mounted at /work inside the container
        ├── _upload/          # host files copied in by load_data
        ├── _code/            # transient .py files written by execute_code
        └── (user artifacts)  # plot.png, etc.
```

### 4.3 In-memory ⇄ disk sync points

Per the `feedback_in_memory_disk_sync` memory, all state syncing **goes through the WorkspaceManager**:

- `ensure(workspace_id)` will:
  1. Look up the in-memory map
  2. If absent, check `<work_dir>/<workspace_id>/` on disk
  3. If the directory exists, reattach the DuckDB file and ask Podman for the ContainerID
  4. If the directory is absent, create it and `podman run` a new container
- The server does not eagerly load existing disk state at startup (lazy: only touched at ensure time)
- Whether to stop containers when the server stops or "leave them running and reattach on next ensure" is toggled by `[container] stop_on_exit = true|false` (default true, conservative)
- A container found by name at ensure time is attached to only when it is running and its owner (§6.4) lives or is not recorded; otherwise it is removed and a new one started (ADR-0015)

## 5. Error & lifecycle

### 5.1 MCP protocol principle

Per the `feedback_mcp_proxy_always_responds` memory, **MCP requests are never left unanswered**. Container failures, timeouts, Podman errors — everything returns as a JSON-RPC error response.

### 5.2 Timeouts

- `[container.limits] timeout_seconds` sets a per-tool timeout
- On timeout: `podman kill <container>` terminates the container → next ensure for that workspace restarts it
- Per the `feedback_mcp_no_protocol_cancel` / `feedback_child_process_exit_status` memories, child-process kill is the only interruption mechanism and the exit status must surface

### 5.3 Container crash

- If `podman exec` fails with podman's own exit code 125 and the container is not running (stopped, removed, or replaced under the same name), remove the handle from the in-memory map and return a `container_failed` error; the code is not re-run (ADR-0015)
- The next call for the same workspace_id triggers ensure, auto-recovering

### 5.4 MCP disconnect

- When stdio EOFs, perform a graceful shutdown
- Remove containers per config (or leave them running): `podman rm -f -t 0`, all at once, bounded by 30 seconds
- SIGINT and SIGTERM stay caught until that cleanup is done: a client sends SIGTERM a few seconds after closing stdin (ADR-0015)
- In-flight requests are interrupted without waiting for completion (cleaned up by timeout)

## 6. Security model

Per the `feedback_security_first` memory, this is integrated from Day-1 in Phase 1.

### 6.1 Host file access

- the credential blacklist (a floor, not a sandbox)
- Path resolution:
  1. Make the input `file_path` absolute via `filepath.Abs`
  2. Resolve symlinks with `filepath.EvalSymlinks`
  3. Refuse the path if either spelling lands in a blacklisted location
  4. If not, return `path_not_allowed`
- This blocks evasion via `/Users/me/symlink-to-secret`-style trickery

### 6.2 workspace_id validation

- Regex `^[a-zA-Z0-9_-]{1,64}$` defends against directory traversal
- Same workspace_id is embedded in the container name, so it must match Podman naming rules

### 6.3 Container runtime limits

| Item | Default | Config key |
|------|---------|-----------|
| CPU | 1.0 | `[container.limits] cpu` |
| Memory | 2GB | `[container.limits] memory` |
| Timeout | 60s | `[container.limits] timeout_seconds` |
| Network | none | `[container.limits] network` |
| Read-only fs | false | `[container.limits] read_only` (Phase 2 consideration) |
| Query row limit | 20000 | `[query] default_row_limit` |

**Relationship between network and pip install (Phase 0 Q5-4 resolution)**: With `network=none` (default), the container blocks outbound connections, so `pip install` called inside `execute_code` simply fails (the natural behavior). Switching `network` to another value lets LLM-generated code run `pip install` freely, but that choice is the responsibility of the user editing the config. Phase 1 does not implement fine-grained ACL like "allow only pip."

### 6.4 Container leak prevention

- Every container is labeled `app=data-toolbox-mcp`
- A server with `stop_on_exit = true` also labels its containers with its owner: `owner_pid` and `owner_started` (the process's start time, which tells a reused PID apart)
- On server start, in the background, `podman ps --filter label=app=data-toolbox-mcp` lists the containers, and those whose owner is gone are removed by ID. One without owner labels, or whose owner cannot be judged, is kept: several servers share Podman (ADR-0015)
- At ensure time, a stopped container, or a running one whose owner is gone, is removed and a new one started

## 7. Testability

Per the ADR-0004 strategy and the "dummy MCP client automated E2E harness" (RFP §4 Phase 1), tests are organized in two layers.

### 7.1 Unit tests

- One per package (transport / workspace / tools / config)
- Lift DuckDB access into pure functions wherever possible, keeping them mockable
- Podman-related code uses `exec.Command` directly without interface abstraction; tests swap PATH to a mock binary

### 7.2 Integration tests

- Real-Podman integration tests sit next to the code they test (`internal/workspace/integration_test.go`, `internal/tools/integration_test.go`)
- Run only when `DATA_TOOLBOX_TEST_PODMAN=1` is set

### 7.3 Automated E2E test harness (dummy MCP client)

- `e2e/` (build tag `e2e`) spawns `dist/data-toolbox-mcp serve`, speaks JSON-RPC over stdio and checks the answers. Each test names its own `work_dir` (a temporary directory), as every caller must (ADR-0011).
- Scenarios: the full lifecycle, workspace management, Japanese matplotlib, the `attach_files` and `load_from_work` round trips, query truncation and the missing-table hint, the delete dry run, workspace isolation, error paths (`unsupported_language`, `path_not_allowed`, `work_dir_required`, an unknown tool), the timeout, and manifest drift.
- **`make e2e` runs it, and the integration tests of §7.2 after it, and is a release step.** They need podman and the runtime image, so `make test` does not run them: `make test` stays runnable without either (`make test-linux` runs it in a container that has no podman). The manifest-against-image check exists only here.
- **Asked for, it fails rather than skips.** With `DATA_TOOLBOX_TEST_PODMAN=1` set, a missing binary or image fails the test; only an unset variable skips.
- **What `make test` catches without podman**: the package's untagged tests load the suite's config through the server's own loader (`TestE2EConfigLoads`) and test the drift comparison itself (`TestManifestDrift`), and `make vet-tags` type-checks the tagged tests.
- Why: from v0.6.0 to v0.8.4 the suite could not start — its config carried the keys ADR-0011 removed, and its calls named no `work_dir` — and nothing said so, because it skipped unless asked for and no release step asked.

## 8. Out of scope (Phase 1)

Aligned with RFP §3 / Design Decisions "explicitly out of scope":

- HTTP / SSE transport (ADR-0004)
- All LLM integration features (the project stays LLM-agnostic)
- shell-agent-v2's 4-facility memory / System Rules / Global Memory
- Auth / authz (assumes personal machine + stdio; route through mcp-guardian when needed)
- GUI / Web UI
- Non-Python runtimes (R / Node / Bash; ADR-0003)
- TTL-based workspace garbage collection (Phase 2)
- Fine-grained ACL for package installs (when `network` is not `none`, LLM-generated code can run `pip install`; we don't add anything beyond that in Phase 1 — see §6.3)
- URL fetch (accepting `https://`, `s3://`, etc. in `load_data`) — Phase 2 consideration

## See also

- ADR-0001: workspace_id scoping and lifecycle
- ADR-0002: Podman as the container engine without abstraction
- ADR-0003: Python-only runtime
- ADR-0004: stdio-only transport
- ADR-0005: Local-build distribution of the runtime container image
- `_wip/data-toolbox-mcp/docs/en/data-toolbox-mcp-rfp.md` (full RFP)
- `_wip/data-toolbox-mcp/docs/en/reference/phase1-plan.md` (Phase 1 development plan)
