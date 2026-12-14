# ADR-0015: Containers end with their server

| Field | Value |
|-------|-------|
| Status | **Accepted** (2026-12-14) |
| Date | 2026-12-14 |
| Binds | data-toolbox-mcp |
| Decision makers | nlink-jp maintainers |
| Triggered by | Bug report "workspace containers keep running after the server exits" (2026-12-14). Amends ADR-0014's "Signals at the end" |

The Japanese version (`docs/ja/adr/0015-containers-end-with-their-server.ja.md`) is the source.

## Context

With `stop_on_exit = true`, `data-toolbox-mcp-*` containers were still left Running or Exited. They were left behind by two paths.

**1. When a client exits.** Measured on v0.10.0: three workspaces were made, stdin was closed, and SIGTERM was sent 1.5 seconds later. The process ended at the SIGTERM (exit -15); of the three containers, two stayed Running and one Exited (137). Three things together caused it:

- **Every stop took 10 seconds.** The container's PID 1 is `sleep infinity`, which ignores SIGTERM, so `podman stop` waits `StopTimeout` (10 s) before SIGKILL. Measured: `podman stop` 10.12 s, `podman rm -f -t 0` 0.19 s.
- **The cleanup was serial.** `Manager.Cleanup` called `Release` (stop → rm) for one workspace after another: 10 s × the number of containers.
- **A signal during the cleanup ended the process.** A client closes stdin and sends SIGTERM a few seconds later. On EOF `serve.Run` returns and lets go of the signals, so the first SIGTERM ended the process in the middle of the deferred cleanup. ADR-0014 said "after the first Ctrl+C, a second one can cut the cleanup short" and missed the path where the first signal comes after EOF. The first `podman stop` keeps running after its parent dies, so one container ends Exited and the rest stay Running.

**2. Under `make test`.** The unit-test server in `internal/tools` (`newTestServer`) used a client that calls the real `podman`, and `TestMetaAndArgumentGiveTheSameAnswer` calls `describe_workspace`. Every test run created a `nope` container under a `t.TempDir()` that nothing removed. When the bug was reported, ten `nope` containers created on the day of the v0.10.0 work (2026-11-29) were still Running — the "running for up to two weeks" in the report.

Two more gaps were found:

- **Attaching to an Exited container.** `Ensure` used the ID of a container found by name without looking at its state. `podman exec` into an Exited container fails with 125 (`container state improper`), so a workspace whose cleanup was cut short, or that lived across a Podman machine restart, could not run `execute_code` until `delete_workspace`.
- **Nothing found leftovers later.** architecture §6.4 says orphans are found by label at start and stop, but it was never wired (`ListByLabel` had no caller). architecture §5.3's "when the container is gone, drop the handle and recreate it on the next call" was not implemented either.

One server process runs per client session, so several processes share one Podman. Removing every container labelled `app=data-toolbox-mcp` would break containers other sessions are using.

## Decision

1. **A container is removed with one `podman rm -f -t 0`.** `podman stop` is not used. `Release`, `Delete`, `Cleanup` and the start-up sweep all go through this one call (`PodmanClient.Remove`). The container holds no state of its own — the data is in `/work` on the host — so the wait protects nothing, and with `sleep` ignoring SIGTERM it is only a 10-second wait. `podman run --init` is not taken: `rm -t 0` alone is enough, and it works on existing containers, while `--init` works only once a container is recreated.
2. **`Cleanup` removes the containers side by side, bounded by 30 seconds as a whole (`cleanupTimeout`).** A container left by the bound is picked up by decision 4's sweep.
3. **The signals are held until the cleanup is done.** `runServe` calls `serve.Run` and the cleanup inside `holdSignals` (the shape voice-studio-mcp uses; the organization's mcptool practice "a server with child resources holds the signals until it has cleaned them up"). SIGINT and SIGTERM during the cleanup are absorbed. ADR-0014's "a second Ctrl+C can cut the cleanup short" is amended: the way out of a cleanup that hangs is decision 2's 30-second bound, and SIGKILL.
4. **The owner is recorded, and containers whose owner is gone are swept at start.**
   - A container created by a process with `stop_on_exit = true` carries the labels `owner_pid` (that process's PID) and `owner_started` (its start time). The labels mean "this container ends with its owner".
   - The start time is read so that every server spells one process the same way; a second spelling makes a live owner look gone, and its containers are removed while in use. On macOS it is `ps -o lstart=` in the C locale and UTC (`LC_ALL=C`, `TZ=UTC0`): ps writes the time in the caller's time zone, so servers started from different shells disagreed (found by the independent verification). On Linux it is field 22 of `/proc/<pid>/stat` (clock ticks since boot) paired with the boot id (`/proc/sys/kernel/random/boot_id`): procps' `lstart` is derived from the current wall clock, so it moves when the clock is stepped and can differ by a second between two calls.
   - At every start, in the background (initialize does not wait), the server lists the containers labelled `app=data-toolbox-mcp` and removes by ID those whose owner labels name a process that is gone: no process has that PID, or the one that has it started at another time (the PID was reused).
   - When it cannot tell (`ps` does not run, a label cannot be read), it removes nothing.
   - A container without owner labels is never removed: one created with `stop_on_exit = false` (meant to stay) and one created by v0.10.0 or before, which an older server still running may be using.
   - The owner check assumes the containers were created by processes on the same machine (the same PID space) as the server.
5. **`Ensure` sorts a container it finds by name by state and owner.**
   - Not running (Exited and the like): removed and recreated.
   - Running, with owner labels, owner gone: removed and recreated — attached to, another process's sweep would remove it while in use.
   - Running, with a live owner or no owner labels: attached to, as before.
6. **After podman's own failure (exit 125), `Exec` drops the handle when the container is not running, and answers an error (`container_failed`).** The next call's `Ensure` makes a new container (architecture §5.3). The code is not run again on its own: whether it ran part-way cannot be told. A script that itself exits 125 (the container running) is returned as a result, as before.
7. **Unit tests do not touch `podman`.** `internal/tools`' `newTestServer` and the `cmd` tests use a `PodmanClient` pointing at a binary that does not exist (`NewPodmanClientAt`). Only the opt-in `integration_test.go` files may call the real `NewPodmanClient` (`TestUnitTestsNeverReachPodman` holds it on the syntax tree).
8. **The cleanup and the sweep log their start and end at info.**

## Consequences

- The cleanup at a client's exit goes from 10 s × the number of containers to under a second, and a SIGTERM after stdin closes no longer cuts it short.
- A container whose cleanup never ran (SIGKILL and the like) is removed when any server next starts.
- Ctrl+C during the cleanup does not stop it (30 s at most); SIGKILL does, and what it leaves is removed at the next start.
- Containers already left without owner labels (from v0.10.0 and before) are not removed automatically. The README gives a one-liner to remove them while no other session is using data-toolbox. An Exited one is recreated the next time its workspace is used.
- What the sweep removes depends on the labels' meaning ("ends with its owner"). Only a process with `stop_on_exit = true` writes `owner_pid` and `owner_started`.
