# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.11.0] - 2026-12-14

### Fixed

- **Workspace containers no longer outlive their server** (ADR-0015). With
  `stop_on_exit = true`, a client's exit left them Running or Exited: the
  stop waited 10 seconds per container (the image's `sleep` ignores
  SIGTERM), the containers were stopped one after another, and the SIGTERM a
  client sends a few seconds after closing stdin ended the process in the
  middle of it — measured on v0.10.0, 2 of 3 containers stayed Running.
  - A container is removed with `podman rm -f -t 0` (about 0.2 s), and the
    exit cleanup removes them all at once, bounded by 30 seconds.
  - SIGINT and SIGTERM stay caught until that cleanup is done. This reverses
    v0.10.0's "a second Ctrl+C cuts the cleanup short"; SIGKILL still ends
    the process at once.
  - Containers carry their server's PID and start time (labels `owner_pid`,
    `owner_started`, written only with `stop_on_exit = true`). Every server
    start removes, in the background, the containers whose owner is gone.
    Containers without those labels — created with `stop_on_exit = false`,
    or by v0.10.0 and before — are never removed automatically; the README
    gives the command to remove them.
  - `delete_workspace` no longer waits 10 seconds for a running container.
- **A workspace whose container had stopped could not run code** until it was
  deleted: the server attached to the stopped container by name and every
  `execute_code` failed with podman's exit 125. A stopped container, or a
  running one whose owner is gone, is now replaced. When a container goes
  away under a running server, the call answers `container_failed` and the
  next call starts a new one.
- **`make test` started a real container on every run and never removed it**
  (`data-toolbox-mcp-nope-…`, from `TestMetaAndArgumentGiveTheSameAnswer`).
  Unit tests now point at a podman binary that does not exist, and
  `TestUnitTestsNeverReachPodman` keeps the real client in the opt-in
  integration tests.
- The exit cleanup and the start-up sweep log what they did at info.

## [0.10.0] - 2026-11-29

### Changed

- **The MCP tools run on the organization's tool-conventions module,
  nlink-jp/mcptool** (ADR-0014, organization ADR-031): `internal/mcpserver`,
  `internal/transport`, `internal/workdir` and `decodeArgs` are gone, and
  `internal/toolerr` keeps only its codes. What a client sees:
  - An unknown or wrong-typed argument is worded `unknown argument "…"` /
    `argument "…" must be …` (was `invalid arguments: json: unknown field
    "…"`), with the argument in `details.argument`; the code is still
    `invalid_arguments`. A required argument left out is `missing_argument`
    with `details.argument`.
  - **An empty value** (`workspace_id`, `file_path`, `table_name`, `code`, a
    blank `sql`) or an empty `paths` is `invalid_arguments` naming the
    argument, where it was `missing_argument` ("workspace_id and sql are
    required" and the like).
  - `<`, `>` and `&` in results arrive unescaped (a row value's `&` no longer
    arrives as `\u0026`). The values are the same.
  - With several problems in one call, the first one reported may change
    (unknown → missing → type).
  - An error without a code is `internal_error` JSON instead of plain text,
    and a result that cannot be encoded is an `internal_error` result instead
    of a protocol error.
  - A work directory named only in the request's `_meta`
    (`jp.nlink/work_dir`, organization ADR-021 §2) is used when the
    `work_dir` argument is left out, and with neither the answer is
    `work_dir_required`, as before (mcptool v0.1.5).
  - A second Ctrl+C now ends the process during `stop_on_exit`'s container
    cleanup after the first; it used to wait for the cleanup. A container
    the cut cleanup did not stop keeps running until the same `work_dir` and
    `workspace_id` are used again or `delete_workspace` removes it.

## [0.9.0] - 2026-11-28

### Added

- **The MCP server speaks both eras of the protocol** (ADR-0013): the
  2026-07-28 revision, whose clients probe with `server/discover`, as well as
  the earlier `initialize` handshake (2025-11-25, 2025-06-18, 2024-11-05; it was
  fixed at 2024-11-05). The protocol layer is now the organization's shared
  module nlink-jp/mcp (organization ADR-030); the tools and their results are
  unchanged.

### Changed

- Protocol details now follow the module:
  - an unknown tool is -32602 (it was -32601); `ping` is answered `{}` (it was
    -32601);
  - `tools/list`, `tools/call` and unknown methods before `initialize` are
    refused with -32602;
  - `arguments` that is not an object is refused with -32602;
  - a request with `"id":null` gets -32600 (it was silent, as a notification);
  - a line may be up to 16 MiB (it was 1 MiB); a longer one gets -32600 and
    reading goes on (it stopped the server); a blank line is skipped (it got
    -32700); a batch gets -32600;
  - a failed write to stdout stops the server (it was logged and reading went
    on);
  - a panic in a tool is answered -32603 and the server goes on;
  - up to 256 calls wait behind a running one; more are refused with -32603
    "server busy";
  - `notifications/cancelled` now cancels the call — an `execute_code` or a
    load stops as at its time limit, inside the container too (see Fixed);
    creating and removing a container finish apart from the cancellation;
  - SIGINT and SIGTERM end the server even while it waits for input: the
    running call is cancelled and the server exits within the module's
    shutdown grace (5 s).

  Requests piped in are still all answered before the server exits at end of
  input.

- `make package` runs `govulncheck ./...` first (`make vuln`) and stops on a
  finding, so a release cannot be built past one.
- `make vuln` — and so `make package` — scans every platform in `PLATFORMS`,
  with the environment `build-all` builds each with. It scanned the host's
  build alone, so an advisory in a Linux- or Windows-only package could not
  stop a release.

### Fixed

- An argument a tool does not declare — a misspelt `work_dir`, say — was
  dropped silently, and a declared one spelt in another case was taken; every
  tool now refuses both by name (organization ADR-021 §4).
- The `load_data`, `query_data` and `execute_code` input schemas lacked
  `additionalProperties: false`; all nine are closed now (ADR-021 §10).
- A timed-out `execute_code` kept running inside its container: killing the
  `podman exec` client leaves the command going (measured). The command is now
  killed inside the container as well, at a time limit or a cancellation.
- A cancellation could kill `podman run` or `podman rm` half-way and leave a
  container nothing recorded; creating and removing now finish.

- README links to shell-agent-v2 pointed into the util-series umbrella,
  which no longer holds it since its archiving; they now go to the archived
  repository.

## [0.8.6] - 2026-11-04

### Changed

- **The config file is read by nlink-jp/toml** (v0.1.1) instead of the
  third-party `BurntSushi/toml`, so the server carries no TOML code from
  outside the organization. The file reads as before: unknown keys are still
  refused, and the removed `workspace.workspace_dir` and
  `workspace.allowed_paths` are still named with what replaced them.

## [0.8.5] - 2026-11-04

### Security

- **Checking that `work_dir` is writable no longer writes anything.** The
  check comes from nlink-jp/pathguard, now v0.3.1 (nlink-jp/pathguard#1). It
  used to create and remove a probe file by name after judging the directory
  by name, so a path component swapped for a link in between could put the
  probe inside a protected place. On macOS and Linux it is now `access(2)`
  (`W_OK|X_OK`), which writes nothing. On Windows writability is no longer
  checked, so `work_dir_not_writable` is never returned there; a directory the
  server cannot write to fails later, at the first write. Both READMEs say so.

### Fixed

- **The podman-driven e2e suite runs again.** From v0.6.0 its config carried
  `workspace.workspace_dir` and `workspace.allowed_paths`, which ADR-0011
  removed, so the server refused to start and all 14 tests failed at once for
  anyone who set `DATA_TOOLBOX_TEST_PODMAN=1`; its tool calls also named no
  `work_dir`. Every call now passes its own, and the `allowed_paths` error case
  is replaced by the credential floor (a `.env` file) and a missing `work_dir`.
  `TestE2E_v020_ManifestDrift` now compares exact versions, not only names,
  and the image's Python version. No shipped behaviour changes.
- **It can no longer go quiet.** `make e2e` builds and runs it, then the
  real-podman integration tests in `internal/`, and is a release step. One of
  those, `TestIntegrationFullToolFlow`, still expected an `allowed_paths`
  refusal for an ordinary file and failed; it now checks the `.env` floor. With `DATA_TOOLBOX_TEST_PODMAN=1` set, a missing binary or
  image fails instead of skipping. `make test` loads the suite's config through
  the server's own loader and tests the drift comparison, neither of which
  needs podman.

## [0.8.4] - 2026-10-25

### Security

- **The runtime image installs only what was checked.** v0.8.3 made a rebuild
  pull the newest `python:3.12-slim` (`--pull=newer`) and resolve pyarrow and
  Pillow with no upper bound — and, through `~=`, the newest patch release of
  everything else — from PyPI without verifying any of it, so a compromised
  upload would have reached every user on their next rebuild. The base is now
  pinned by its multi-arch index digest, the pull policy is gone, and the
  Python packages are installed with
  `pip install --only-binary=:all: --require-hashes --no-deps` from
  `runtime/requirements.lock`: 18 packages, dependencies included, each at one
  version with the SHA256 of every distribution. `--only-binary` keeps pip from
  building an sdist, which would fetch its build backend unverified. A lock
  with one hash altered is refused; the amd64 wheels verify against the lock as
  the arm64 ones do. The lock records the SHA256 of the `requirements.in` it
  came from, and a test fails if the two drift.
  The installed versions are unchanged from v0.8.3. `describe_runtime` now
  advertises exact versions.
- **How updates arrive changes.** Re-running `build-runtime` takes Debian's
  security updates (apt verifies their signatures) but no longer new Python
  packages or a new base: those come with a new release, after
  `make runtime-lock` regenerates the lock from `runtime/requirements.in` and
  the version diff is reviewed. ADR-0005 and ADR-0007 are amended.

## [0.8.3] - 2026-10-25

### Fixed

- **Re-running `build-runtime` now takes security updates.** It ran a plain
  `podman build`: the embedded Dockerfile does not change between rebuilds, so
  the apt and pip layers came from the cache, and the base tag
  `python:3.12-slim` stayed at whatever copy was pulled first — Python itself
  included. The build is now `podman build --no-cache --pull=newer`, and the
  Dockerfile runs `apt-get upgrade -y` before its install. **Rebuild the image
  once** with `data-toolbox-mcp build-runtime`, then **restart the MCP server**
  (or its client): a workspace container that is already running keeps the
  image it started from. The image built by the previous version keeps its
  version tag; remove it with
  `podman rmi localhost/data-toolbox-runtime:<old version>`. ADR-0005 is
  amended.
- **pyarrow is `>=18.0` instead of `~=18.0`.** CVE-2026-111497 (an
  out-of-bounds write in the Brotli decoder) affects the Brotli 1.0.9 that
  Arrow 18 bundles, and Arrow ships fixes only in new major versions, so the old
  pin could never take one. A rebuild now installs pyarrow 26.0.0, which is not
  fixed yet either; the next rebuild after Arrow's fixed release takes it.
- **Pillow is `>=12.1.1` instead of `~=11.0`.** The 11 line ended at 11.3.0,
  which has CVE-2026-25990 (out-of-bounds write loading a crafted PSD, CVSS
  7.5), fixed only in 12.1.1. A rebuild now installs Pillow 13.0.0; Japanese
  matplotlib labels still render without warnings.
- **The image build fails on a broken package combination.** With floors, a
  rebuild can resolve versions nobody has run together, and `pip check` does
  not notice a pyarrow that pandas 2.x cannot use. The Dockerfile now runs
  `pip check` and a parquet / DataFrame / DuckDB / polars / matplotlib round
  trip after its install. A unit test holds the Dockerfile's version
  constraints to the ones `describe_runtime` advertises.
- **Not fixed by this release:** the Brotli 1.1.0 that DuckDB vendors for
  parquet (upstream fix unmerged; `duckdb~=1.1` resolves to the 1.5 line and
  takes a fix only if it ships there) and the `libbrotlidec` 1.2.0 Pillow 13
  bundles for WOFF2 fonts (not reached in practice; the floor takes a fixed
  Pillow on rebuild). pandas, polars and DuckDB stay on their current major
  versions, so a fix shipped only in their next major will not arrive by
  rebuilding; no known CVE applies to the installed versions. ADR-0007 is
  amended.
- **The Linux archives no longer carry macOS file metadata.** macOS `tar` wrote
  each bundled file's extended attributes (`com.apple.provenance`, and a Dropbox
  attribute where the tree is synced) into the `.tar.gz` twice: as AppleDouble
  `._` members, which GNU tar extracts as stray `._<name>` files beside the real
  ones, and as `LIBARCHIVE.xattr.*` / `SCHILY.xattr.*` pax headers, which it
  reports as unknown keywords. `make package` now archives with
  `COPYFILE_DISABLE=1 tar --no-xattrs`; each setting stops one of the two.
  Archives already published still carry them; the files themselves are
  unaffected.

### Internal

- `make verify-release` also judges each Linux archive: no AppleDouble or other
  macOS metadata members — listed with `--options 'tar:!mac-ext'`, because a
  plain macOS listing folds `._` members away — no extended attributes as pax
  headers, and exactly the canonical binary, `README.md` and `LICENSE`, compared
  in the C locale.
- The Linux-archive check in `make verify-release` reads each archive's pax
  headers with Python's `tarfile` instead of grepping the decompressed stream,
  which also matched file text that names the keywords (a bundled CHANGELOG,
  for one).

## [0.8.2] - 2026-09-22

### Fixed

- A path's place is nlink-jp/pathguard v0.3.0's `Where`, the end of its walk.
  It was the last of pathguard's forms, which is a middle hop when a chain of
  links comes back to a spelling it already passed.

## [0.8.1] - 2026-09-22

### Security

- **Whether a file exists no longer changes the answer.** A `load_data`
  `file_path` in a credential or agent-control location was refused when the
  file was there and answered `invalid_arguments` when it was not, so the
  answer told the caller which secrets exist. The path is now judged at the
  place it leads to before anything looks for a file, and a refused place gets
  the same answer, message and details, either way (ADR-0012, amendment).
- `attach_files` applies the same floor to each path under `/work`: a `.env`
  there, or the file a link in `~/.ssh` leads to when the workspace lies in
  that sync folder, is rejected — it was returned when present: inline for a
  text or image extension, otherwise its size, time and hash.
- A `load_data` refusal names the path only as given: `details.resolved` is
  gone. It named where the path leads, which differed when an entry on the way
  is a link, and so said which entries exist and where they lead.

## [0.8.0] - 2026-09-22

### Changed

- **Path judgement moved to [nlink-jp/pathguard](https://github.com/nlink-jp/pathguard)**
  (ADR-0012). `internal/workdir` is now an adapter onto it; the resolver is
  built with `workdir.NewResolver(serverOwnedDirs()...)`. Places are compared by
  file identity and by names folded the way the disk folds them, instead of by
  name.
- `load_data` now **refuses** the real places under your home from the list
  gem-agent and lagent use — newly `~/.kube`, `~/.config/gh`, `~/.azure`,
  `~/.terraform.d`, `~/.gemini`, `~/.config/mcp-bridge`, `~/.netrc`, `~/.npmrc`,
  `~/.pypirc`, `~/.git-credentials`, `~/.vault-token`, `~/.docker/config.json`,
  `~/.claude.json`, `~/.bash_history`, `~/.zsh_history` — every spelling of any
  refused place (another case, a link, a firmlink), and wherever a link
  directly inside one of those directories points. When `$HOME` names another
  directory than the account's home, both are protected. Linux `/etc` is
  refused as a `work_dir`.
- `load_data` now **accepts** `.env.example`, `.env.sample`, `.env.template` and
  `.env.dist` (templates, not secrets).
- When the home directory cannot be determined, `load_data` paths and every
  `work_dir` are **refused**; they used to pass unchecked.
- `work_dir_denied` carries `reason` in its `details`.

### Security

- **The workspace directory is judged, not only `work_dir`.** `work_dir=~/.config`
  with `workspace_id=gh` made the workspace `~/.config/gh`: `load_data` and
  `execute_code` mounted it into the container as `/work`, so `load_from_work`,
  `query_data` or a script could read a credential file there and return it, and
  `delete_workspace` could delete it. `<work_dir>/<workspace_id>` is now refused
  with `work_dir_denied` wherever `work_dir` itself would be, before the manager
  mounts, loads from or deletes anything. The hole was present since the
  work-directory contract (ADR-0011).
- A path holding a NUL byte is refused (pathguard v0.2.0).

## [0.7.0] - 2026-09-22

### Added

- **The server now sends MCP `instructions` at initialize.** Clients hand this
  text to their model before any tool list. It says what the server is for,
  that every tool except `describe_runtime` takes a required `work_dir` (an
  absolute path the caller can read back, no default, must already exist),
  that the workspace is `<work_dir>/<workspace_id>/` and holds everything the
  server writes, including the DuckDB file and what `execute_code` writes to
  `/work`, and to call `describe_runtime` once at session start. Tests pin
  each claim against the registered tools: the contract terms, the tools that
  take no `work_dir`, that every tool or argument name it uses exists, that no
  retired work-dir name appears, and that the served binary actually sets it.

### Fixed

- **`make verify-release` now fails closed.** Its last block chained unzip, the
  packaged binary's `--version` and `spctl` with `&&` and ended the whole chain
  in `|| true`, so a zip that did not unpack or a binary that did not run exited
  0 and the upload proceeded. Each step is now judged on its own, the packaged
  binary's `--version` must contain the tag being released, and only the
  informational `spctl` line may be ignored. Matches the org template
  (CONVENTIONS.md §Code Signing → Verifying a release).

### Tests

- The per-tool contract tests fail when no tool is registered. They loop over
  the registered tools, and with an empty list every one of them passed without
  examining anything.

### Documentation

- The README's tool list gives each tool's `work_dir` argument (every tool but
  `describe_runtime` requires it), and its feature list says nine tools, not three.

## [0.6.5] - 2026-09-21

### Security

- **`work_dir` may no longer be this server's own config directory.**
  Organization ADR-021 §4 closes the work-directory checks with "not a system
  location … and not the server's own config or state directory" →
  `work_dir_denied`, and the resolver has carried a `Denied` list for exactly
  that — but each of the eight work-directory-taking tools built its own
  `workdir.Resolver{}`, so all eight ran with the list empty. A caller could
  pass `work_dir = ~/.config/data-toolbox-mcp` and get `load_data` to
  bind-mount that directory into a container, `execute_code` to run arbitrary
  Python with it writable, and `delete_workspace` to remove a subtree of it —
  against the file that sets this server's own container limits, on a model's
  say-so. `~/.config/data-toolbox-mcp` and everything under it is now refused.
- The eight literals are gone: every tool now calls one `resolveWorkDir`, and
  `TestOnlyOnePlaceConstructsAResolver` walks the package's syntax trees and
  fails on a `workdir.Resolver` literal written anywhere else, so the next
  tool cannot reintroduce the defect by copying its neighbour. The denied path
  comes from `config.Dir()`, the same expression `serve` and `doctor` search
  through `config.SearchPaths()` — one spelling instead of the three that
  existed.

## [0.6.4] - 2026-09-21

### Fixed

- **A deleted workspace could not be used again until the server restarted.**
  `delete_workspace` removed the directory, but the manager kept the workspace's
  cached handle — it stored handles under (work_dir, id) and evicted them by bare
  id, so nothing was ever evicted. The next call with the same `workspace_id`
  was answered from the cache: no container was started, the work directory was
  not recreated, and every `execute_code` / `query_data` ran against a container
  that no longer existed. Releasing a workspace had the same flaw.
- **`delete_workspace` looked for the wrong container**, by the name used before
  the work directory became part of a workspace's identity (0.6.0). Podman reads
  `--filter name=` as an unanchored regular expression, so the old name still
  matched — along with the same `workspace_id` under any other work directory
  and any longer id that starts the same way (`gamma` matched `gamma2`). With one
  wrong match a delete force-removed another workspace's container; with several,
  the delete failed on a multi-line "ID". `dry_run` reported the same wrong
  container. The name is now derived in one place and matched exactly.
- **`attach_files` followed a symlink out of the workspace.** Its path check was
  lexical, and `/work` is writable by the code `execute_code` runs: a link left
  there was followed on the host, and the target's content — or, for an
  unrecognised extension, its size, mtime and SHA-256 — was returned. That went
  past the credential blacklist `load_data` applies to the same kind of path.
  The server's own writes had the mirror-image flaw: `load_data` (`_upload/`)
  and `execute_code` (`_code/`) created their files by path, so a linked
  directory or a link planted at the destination redirected the write to the
  host, overwriting the target. All of these now go through an `os.Root` on the
  work directory, which refuses a path that leaves it; links that stay inside
  `/work` keep working. Requires Go 1.25 to build.
- The same root is opened through a root on `work_dir` rather than by its own
  path, and `Ensure` refuses a workspace whose directory is a link before podman
  mounts it: a caller that names a `work_dir` inside another workspace's `/work`
  let sandboxed code plant the workspace directory itself.
- `attach_files` blocked forever on a FIFO named like a text file, and the
  server answers one request at a time. Anything that is not a regular file is
  rejected.
- `samples/README.md` told readers to add `[workspace] allowed_paths` to
  `config.toml` — a key the server has refused to start with since 0.6.0. The
  tool tables in both READMEs listed `work_dir` for one tool out of eight, and
  the English architecture reference still said `workspace_dir`.

### Added

- Tests that ask a podman which remembers its containers, instead of one that
  answers every lookup with the same id — the reason the above stayed green —
  plus an opt-in run of the same question against the real podman
  (`DATA_TOOLBOX_TEST_PODMAN=1`), and a source check that keeps a second
  spelling of a workspace's identity from coming back.
- Tests that plant the links sandboxed code could plant, and a source check
  that refuses a path-based file call in `internal/tools`. Both source checks
  carry a positive control.

## [0.6.3] - 2026-09-14

### Fixed

- **`describe_workspace` required `work_dir` without declaring it**, and a
  strict client refuses the whole tool list for that: Vertex AI answers
  `tools/list` with "schema at top-level requires unspecified property
  'work_dir'" and the session cannot start at all (gem-agent, 2026-09-14). The
  property is declared, from the same shared snippet every other tool uses.

### Added

- `TestEveryRequiredNameIsDeclared` — the existing contract test checked
  declared ⇒ required and was blind to the other direction; JSON Schema permits
  it, so nothing else caught it. Added to every server in the fleet.

## [0.6.2] - 2026-09-14

### Fixed

- The RFP's Input/Output section still described `load_data` as whitelisted by
  `allowed_paths` and the artifact mount as `workspace_dir/...`. Both are
  annotated with the revision that overtook them, in either language, instead
  of reading as current. (`docs/*/reference/phase1-plan` is left alone: it is
  dated and marked a Phase 0 draft.)

## [0.6.1] - 2026-09-13

### Fixed

- **`describe_runtime`'s artifact-exchange note still gave the host path as
  `<workspace_dir>/<workspace_id>/work/<name>`** — a config key 0.6.0 removed
  and now refuses to load. It names the `work_dir` the call passed, which is
  where the workspace actually is.
- Two comments still described `load_from_work` as bypassing `allowed_paths`;
  there is no allowlist to bypass.
- **README.ja was left behind by 0.6.0**: its security model still said
  `load_data` is restricted to `allowed_paths`, and `list_workspaces` was still
  documented as taking no arguments. It says what the English one says.

### Added

- `TestManifestNamesNoRetiredKey` / `TestArtifactExchangeNoteNamesWorkDir` —
  the manifest goes to the model verbatim, so a retired name in it is a defect
  a test should catch.
- A contract test walking every registered tool: no retired name in a schema or
  a description, and `work_dir` required wherever it is declared. ADR-0011
  asked for this test and the release shipped without it.
- `make test` now also type-checks the `e2e` suite, which `go test ./...` never
  builds.

## [0.6.0] - 2026-09-13

### Changed

- **Breaking: every tool takes a required `work_dir`, and workspaces live under
  it.** A workspace is `<work_dir>/<workspace_id>/`, so the `host_work_dir` a
  result reports — where `execute_code`'s files land — is **a path the caller can
  open**. Until now it was under the server's own `~/.data-toolbox`, which no
  calling agent's file tools can read; `attach_files` returning content inline is
  the reason that was survivable, not the design saying so. See
  [ADR-0011](docs/en/adr/0011-work-dir-contract.md); organization ADR-021.
- **Breaking: `workspace.workspace_dir` and `workspace.allowed_paths` are
  removed**, and a config still carrying either fails at startup with the reason
  named. The allowlist could not express what it was for: prefix matching has no
  per-repository granularity, so covering a work root meant naming the home
  directory, which admits the credential files the list existed to keep out.
- `load_data` reads any file you can read, except a fixed in-code blacklist of
  credential and agent-control locations (`~/.ssh`, `~/.aws`, `~/.gnupg`,
  `~/.config/gcloud`, `~/Library/Keychains`, `~/.claude`, `~/.codex`, any
  `.env`), checked on the path as given and on its symlink-resolved form. It is
  a floor, not a boundary.
- A runtime may supply the directory instead of the model: the server reads
  `_meta["jp.nlink/work_dir"]` when the argument is absent. The argument wins.
- Container names now carry a digest of the work directory: the same
  `workspace_id` under two work directories is two workspaces, and one
  long-lived container cannot serve both. Containers named
  `data-toolbox-mcp-<id>` from earlier versions are not reused — remove them with
  `podman rm` if they are not wanted, and workspaces under `~/.data-toolbox` are
  left on disk but no longer referenced.

### Added

- `work_dir_required`, `work_dir_invalid`, `work_dir_not_found`,
  `work_dir_not_writable`, `work_dir_denied` — the fleet's codes for the part of
  the contract that failed.

## [0.5.2] - 2026-08-31

### Fixed

- **`list_workspaces` no longer reports directories that are not workspaces.**
  The shipped config nests the log directory inside `workspace_dir`
  (`log_file = "<workspace_dir>/logs/server.log"`), and `logs` passes the id
  pattern, so it was listed as a workspace with a `host_work_dir` that does not
  exist. Since the tool tells agents to use it to "discover prior workspaces",
  an agent could pick that phantom and have `execute_code` create `work/` and
  `analysis.duckdb` inside the log directory. A workspace is now recognised by
  the `work/` directory `Ensure` always creates, not by its name alone — an
  operator may nest anything under `workspace_dir`, and the listing must not
  assume otherwise.

## [0.5.1] - 2026-07-26

### Fixed

- **`--version` now works.** The binary only implemented a `version`
  subcommand, so `data-toolbox-mcp --version` failed with "unknown flag" — and
  the shared org homebrew formula template tests exactly that invocation, so
  `brew test data-toolbox-mcp` failed. `rootCmd.Version` is now set, which
  makes cobra provide the flag. The `version` subcommand is unchanged, and both
  spellings print the identical string (bare version, no "<name> version "
  prefix).

## [0.5.0] - 2026-07-12

### Removed

- **darwin/amd64 (Intel) pre-built binary.** macOS releases now ship
  **arm64 only**, per the org-wide policy (darwin is Apple-Silicon only; no
  universal binaries). Intel Mac users can build from source.

### Changed

- **Linux release archives are now `.tar.gz`** (darwin/windows remain `.zip`),
  per `nlink-jp/.github` CONVENTIONS.md §Release Archive Standard.
- **`README.md` and `LICENSE` are now bundled** in every release archive
  (previously the archive held only the binary).
- **darwin code-signature identifier** is now the canonical `data-toolbox-mcp`.

No change to the binary's behaviour — a packaging / build-config release.

## [0.4.0] - 2026-06-06

UX polish driven by the LLM-side feedback collected after the v0.3.0 verification. Five additive items in one release (ADR-0010), no breaking changes.

### Added

- **`describe_workspace(workspace_id)`** MCP tool. Returns the full list of user tables with their column schemas. Symmetric to `list_workspaces`: the latter lists workspaces, this one drills into one. Row counts are intentionally excluded (heavy at scale; revisit on demand).
- **`delete_workspace`** gains a `dry_run` argument (default false). When `true`, returns `{would_delete, container_id, container_state, host_paths, disk_usage_bytes}` without removing anything, so the LLM can show "this is what would be deleted" to the user before acting.
- **`query_data`** result gains `truncated` and `total` (ADR-0010):
  - `truncated`: alias of `limit_reached` (kept for backward compat).
  - `total`: the true row count of the un-LIMIT-ed user query. Equal to `row_count` when not truncated; when truncated, an additional `SELECT COUNT(*) FROM (user_sql) sub` is run to fetch the real total.
  - `total_unavailable_reason`: set (e.g. `"count_timed_out"`) when the extra COUNT couldn't finish.
- **`query_data`** table-not-found errors now carry a hint. When the stderr looks like `CatalogException: Table "<X>" does not exist`, the structured `script_failed` error's `details` gains `missing_table`, `available_tables_in_this_workspace`, and `other_workspaces` so the LLM can immediately spot a typo / wrong workspace_id / unloaded table.
- Tool `description` strings expanded for `load_data` / `execute_code` / `query_data` / `delete_workspace` with a one-line hint each (when to use load_from_work / artifact convention / truncated behavior / dry_run knob), surfacing the right tool earlier.

### Changed

- Tool surface: 8 → 9 (`describe_workspace` added).
- `Manager.PreviewDelete` + `Manager.ContainerStateOf` added to `internal/workspace`.

### Tests

- 4 new e2e scenarios under `e2e/v0_4_0_test.go`:
  - `TestE2E_v040_QueryData_TruncatedTotal`: 20001-row table → truncated=true + total=20001.
  - `TestE2E_v040_QueryData_TableNotFoundHint`: missing-table query → details lists available + other workspaces.
  - `TestE2E_v040_DeleteWorkspace_DryRun`: dry_run=true returns preview, workspace still alive after.
  - `TestE2E_v040_DescribeWorkspace_RoundTrip`: two seeded tables → describe returns both with full column schemas.
- All 14 e2e scenarios (v0.1.x through v0.4.0) green in 145s.

### Compatibility

Strictly additive: existing fields retained (`limit_reached`, the bare `delete_workspace` flow). No removed fields, no argument renames, no runtime semantic changes.

## [0.3.0] - 2026-06-06

Closes the "last mile of artifact handoff" identified during the v0.2.x real-machine verification:

1. The LLM can now return generated artifacts (PNG plots, CSV/JSON snippets, etc.) **as MCP image / text content blocks** instead of via a host file reference, so MCP clients (Claude Desktop) inline-render them with no connected-folder setup.
2. The LLM can table-ize files **that already live inside the sandbox** (e.g. files written by `execute_code`), without needing them to be present in `allowed_paths`.

### Added

- **`attach_files`** MCP tool (ADR-0008). Returns any of the workspace's `/work` files as MCP content blocks dispatched by extension:
  - PNG / JPG / JPEG / GIF / WEBP / BMP / SVG → MCP image content (base64 + mimeType). Claude Desktop renders inline.
  - CSV / TSV / JSON / JSONL / NDJSON / TXT / MD / LOG / YAML / TOML → MCP text content.
  - All other types → metadata-only (host path + size + sha256 when ≤100 MiB).
  - Per-file cap `10 MiB` and cumulative cap `20 MiB` (configurable via `[attach] max_single_size_bytes` / `max_total_size_bytes`); over-cap files downgrade to metadata-only.
  - Path-traversal defense-in-depth: each path is resolved under `<host_work_dir>` with `filepath.Clean` + prefix re-check.
- **`load_from_work`** MCP tool (ADR-0009). Table-izes a sandbox file by its container-absolute `/work/...` path:
  - Reads the file directly from `<host_work_dir>` (no copy through `_upload/`).
  - Reader chosen by extension (CSV / JSON / Parquet), same table as `load_data`.
  - Requires `/work/` prefix; rejects host paths and traversal attempts.
  - Bypasses `allowed_paths` because the target is already inside the sandbox.
- `internal/mcpserver.RawResult` + `ContentBlock` types let a tool handler return multiple content blocks. Existing tools keep returning a single text block (backward compatible).
- `internal/tools/load_helpers.go` factors `chooseReader` / `validateTableName` / `buildLoadScript` / `runLoadScript` so `load_data` and `load_from_work` share the engine.
- `[attach]` section in `config.toml` with `max_single_size_bytes` and `max_total_size_bytes` (defaults 10 MiB / 20 MiB).

### Changed

- Tool surface: 6 → 8 (`load_data` / `query_data` / `execute_code` / `list_workspaces` / `delete_workspace` / `describe_runtime` / `attach_files` / `load_from_work`).
- `load_data` was refactored to use the new shared helpers; behavior unchanged.

### Tests

- 7 new unit tests under `internal/tools` covering `attach_files` (extension dispatch, per-file cap, cumulative cap, traversal rejection, bad-args) and `load_from_work` (non-`/work` rejection, missing-arg / table_name rules).
- 3 new e2e scenarios under `e2e/v0_3_0_test.go`: `AttachFiles_RoundTrip`, `LoadFromWork_RoundTrip`, `LoadFromWork_RejectsOutsideWork`.
- Full e2e suite (10 scenarios incl. all v0.1.x / v0.2.x) all green.

### Compatibility

Strictly additive: no tool arguments changed, no result fields removed, no runtime semantics changed.

## [0.2.1] - 2026-06-05

Surface the on-host path of `/work` to the LLM so generated artifacts (PNG plots, exported CSVs, etc.) are handed back via a filesystem reference instead of base64.

### Added

- `host_work_dir` field in `execute_code` result and in each `list_workspaces` item. Value is `filepath.Join(workspace_dir, workspace_id, "work")`, the absolute host path that mirrors the container's `/work` mount.
- Expanded `describe_runtime` notes with the artifact-exchange convention ("anything you write to `/work/<name>` appears on the host at `<workspace_dir>/<workspace_id>/work/<name>` ... do NOT base64-encode and embed in the response") and a userns / uid 1000 note.
- Updated `describe_runtime` `mount_points["/work"]` description to point at the artifact-exchange notes.
- ADR-0006 was revised in place with a v0.2.1 amendment section explaining the change. ADR-0006 Revisions line records the amendment.
- `architecture.md` §3.3 (execute_code) and §3.4 (list_workspaces) updated to include `host_work_dir` in the documented return shapes.

### Why

Real-machine verification on 2026-06-05 (Claude Desktop, v0.2.0) revealed the LLM was attempting to **base64-encode generated PNG plots into the response** because it did not know the on-host location of files it wrote to `/work/`. The fix is purely informational (no runtime behavior change): tell the LLM where things land on the host, statically via `describe_runtime` notes and dynamically via per-call `host_work_dir` fields.

### Backward compatibility

Strictly additive: older clients ignore the new `host_work_dir` field. No tool arguments changed.

## [0.2.0] - 2026-06-05

Workspace management, runtime introspection, and plotting support.

### Added

- **ADR-0006**: three new MCP tools (`list_workspaces`, `delete_workspace`, `describe_runtime`).
  - `list_workspaces`: lists every workspace with on-disk state and its current `container_state` (`running` / `stopped` / `absent`). LLM clients can recover state across chat sessions and pick up where they left off.
  - `delete_workspace`: stops the container (if any) and wipes a workspace's on-disk state. Irreversible. Defense-in-depth: validates the id syntax and re-verifies the computed path is a direct child of `workspace_dir`.
  - `describe_runtime`: returns the static manifest of the runtime container (python version, pip packages, fonts, mount points, notes) merged with the live `network` setting from config. Intended to be called once at session start so the LLM knows what it can `import` and whether the network is reachable.
- **ADR-0007**: runtime container expanded to support plotting.
  - Switched base image to `python:3.12-slim` (proven stable in shell-agent-v2).
  - Added `fonts-noto-cjk` and `ca-certificates` via apt.
  - Added `matplotlib~=3.10` and `Pillow~=11.0` via pip.
  - Shipped `/etc/matplotlib/matplotlibrc` with `font.sans-serif: Noto Sans CJK JP, DejaVu Sans, Arial, Liberation Sans` (CJK first — matplotlib's Agg backend doesn't do per-glyph fallback, so the CJK font must be first to render Japanese without `UserWarning`).
  - `MATPLOTLIBRC` env var pinned in the container.
- `internal/runtime/manifest.go`: the static manifest backing `describe_runtime`. Maintained in lock-step with `runtime/Dockerfile` (same-commit discipline).
- `internal/workspace.WorkspaceInfo` + `Manager.List` + `Manager.Delete` + `PodmanClient.ContainerState`.
- E2E tests: `TestE2E_v020_WorkspaceLifecycle`, `TestE2E_v020_JapaneseMatplotlib`, `TestE2E_v020_ManifestDrift` (`describe_runtime` vs `pip list` inside the actually-built container).
- `samples/README.md`: Stage 8 (list/delete) and Stage 9 (describe_runtime + Japanese plot) verification prompts.

### Changed

- Runtime container image size grew from 692MB to 882MB (under the 900MB budget set in ADR-0007).
- Tool surface: 3 → 6 (`load_data` / `query_data` / `execute_code` / `list_workspaces` / `delete_workspace` / `describe_runtime`).
- `cmd/build_runtime_test.go` now asserts presence of `python:3.12-slim`, `matplotlib`, `Pillow`, `fonts-noto-cjk`, `ca-certificates`, `Noto Sans CJK JP`, and `MATPLOTLIBRC` in the embedded Dockerfile.

### Notes

- Real-machine verification on 2026-06-05 confirmed Japanese labels render via `execute_code` under `network=none` with `-W error::UserWarning` (strictest check).
- Out of scope for v0.2.0 (deferred to later ADRs): scipy, scikit-learn, seaborn, plotly, graphviz, openpyxl, fonts-noto-cjk-extra, TTL-based workspace GC.

## [0.1.0] - 2026-06-05

Initial public release.

### Added

- Phase 0: RFP, ADR-0001 through ADR-0005, architecture document, and Phase 1 development plan (under `docs/`).
- Phase 1 Track A: repository scaffold with single-binary + subcommand structure (`serve` / `build-runtime` / `doctor` / `version`).
- Phase 1 Track B: MCP stdio framework (`internal/transport`, `internal/jsonrpc`, `internal/mcpserver`). Supports `initialize`, `notifications/initialized`, `tools/list`, `tools/call`.
- Phase 1 Track C: workspace + Podman lifecycle manager (`internal/workspace`). workspace_id validation, idempotent `Ensure`, container reattachment across server restarts, label-based orphan detection, and `keep-id` userns mapping. Config loader at `internal/config` rejects unknown TOML keys.
- Phase 1 Track D: three MCP tools (`internal/tools`):
  - `load_data` — copies a host file into the workspace's `_upload/` directory and creates/replaces a DuckDB table.
  - `query_data` — runs SQL with an auto-applied `LIMIT 20000` (configurable) and JSON-array output.
  - `execute_code` — runs Python inside the workspace container. `language="python"` only.
- Phase 1 Track E: `build-runtime` subcommand. The Dockerfile is `go:embed`-ed and unpacked at build time. `doctor` reports Podman state, runtime image presence, and config defaults.
- Phase 1 Track F: dummy MCP client end-to-end test harness under `e2e/`. Build-tagged with `//go:build e2e`; run via `go test -tags e2e -v ./e2e/...` (requires `DATA_TOOLBOX_TEST_PODMAN=1`). Four scenarios: full lifecycle, error paths, timeout enforcement, sequential workspace isolation.

### Notes

- The DuckDB file lives inside the workspace's `work/` directory and is exposed to the container through the single `/work` mount; no separate file bind-mount.
- Allowed-paths defense resolves symlinks on both the input path and the allowed-paths entries before comparing, so symlink jail-breaks are rejected.

### Phase 2

- **Structured tool errors** (`internal/toolerr`). Tool errors now travel as `{"code":"...","message":"...","details":{...}}` JSON inside the MCP content block, with `isError:true`. Codes are stable slugs for client branching: `invalid_arguments`, `missing_argument`, `invalid_workspace_id`, `invalid_table_name`, `path_not_allowed`, `unsupported_language`, `workspace_failed`, `container_failed`, `script_output_parse`, `script_failed`. Unstructured errors still fall back to plain text.
- **log_file + log_level wired through** (`internal/logging`). Setting `[server] log_file` causes the server to write to that path *and* stderr. The file rotates on startup, keeping `KeepGenerations=5` generations (`server.log` → `server.log.1` → ... → `.5` drops). Levels: `debug` / `info` / `warn` / `error`.
- **`doctor` enhancements**: on macOS the command now parses `podman machine list --format json` and reports whether a machine is running with an actionable hint when it isn't. It also looks for `config.toml` in the search locations and reports parse errors as `[FAIL]` rather than silently using defaults.
- **Client setup documentation** for Claude Desktop and Cursor (`docs/{en,ja}/reference/client-setup.md`), including troubleshooting for the common `podman machine`, runtime image, allowed_paths, and pip install scenarios.
- **Sample data** under `samples/` (sales.csv 40 rows / products.json 10 rows / logs.jsonl 41 rows) plus a graded `samples/README.md` (Stage 1–7) for end-to-end verification.
- **Real-machine verification via Claude Desktop completed (2026-06-05)**: 11 test cases covering load (CSV/JSON/JSONL), SQL aggregation, JOIN, window functions, quantiles, pandas + polars analysis via `execute_code`, plus three security-boundary negative cases (cross-workspace catalog access, path traversal, language enum). All cases produced the expected results.

### Notes from real-machine verification

- Claude Desktop pre-validates `inputSchema.enum` on the client side: `execute_code` with `language="bash"` is rejected as `invalid_enum_value` before the request reaches the server, so the server-side `unsupported_language` path is not exercised in this flow. The server-side check remains as defense-in-depth for clients that do not pre-validate.
- DuckDB-side errors (e.g. table does not exist in a fresh workspace) surface via `script_failed` with the `CatalogException` message in `details.stderr`; this matches the structured-error contract.
