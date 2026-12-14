// Package workspace manages the per-workspace_id lifecycle: Podman container,
// host-side directory layout, and DuckDB file path. Per ADR-0001, workspace_id
// is supplied by the LLM/client and scopes the state.
package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/toolerr"
)

// Workspace is the in-memory handle for a workspace_id.
type Workspace struct {
	ID            string
	ContainerID   string
	ContainerName string // data-toolbox-mcp-<id>-<digest of work_dir>
	HostBaseDir   string // <work_dir>/<id>
	HostWorkDir   string // <work_dir>/<id>/work
	HostDBPath    string // <work_dir>/<id>/work/analysis.duckdb
	// WorkDir is the caller's directory this workspace lives in. It travels
	// on every call (organization ADR-021): the server keeps no default.
	WorkDir  string
	LastUsed time.Time
}

// Manager owns every workspace's lifecycle.
type Manager struct {
	mu         sync.Mutex
	cfg        *config.Config
	podman     *PodmanClient
	check      func(dir string) error
	workspaces map[string]*Workspace

	procs          processTable
	ownerOnce      sync.Once
	owner          *Owner
	ownerErr       error
	cleanupTimeout time.Duration
}

// NewManager wires a manager around the config, a podman client and the
// workspace check. check judges <work_dir>/<workspace_id> — the directory
// actually mounted, loaded from and deleted — before any of that: validating
// work_dir alone let work_dir=~/.config with workspace_id=gh mount
// ~/.config/gh into the container. The server passes tools.WorkspaceCheck; a
// Manager without one refuses every workspace.
func NewManager(cfg *config.Config, podman *PodmanClient, check func(dir string) error) *Manager {
	return &Manager{
		cfg:        cfg,
		podman:     podman,
		check:      check,
		workspaces: make(map[string]*Workspace),

		procs:          osProcesses{},
		cleanupTimeout: cleanupTimeout,
	}
}

// Owner returns the process the containers this manager creates end with:
// this one, when stop_on_exit is set (ADR-0015). It is nil when stop_on_exit
// is off — those containers are meant to outlive the server — and nil with an
// error when this process's start time cannot be read; its containers then
// carry no owner labels, are still removed at exit, and are never swept.
func (m *Manager) Owner(ctx context.Context) (*Owner, error) {
	if !m.cfg.Container.StopOnExit {
		return nil, nil
	}
	m.ownerOnce.Do(func() {
		// Its own ctx: the answer is kept for the life of the process, and a
		// cancelled first call must not leave every later container unlabelled.
		octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateCheckTimeout)
		defer cancel()
		pid := os.Getpid()
		started, found, err := m.procs.Started(octx, pid)
		switch {
		case err != nil:
			m.ownerErr = err
		case !found:
			m.ownerErr = fmt.Errorf("ps does not list this process (%d)", pid)
		default:
			m.owner = &Owner{PID: pid, Started: started}
		}
	})
	return m.owner, m.ownerErr
}

// judge applies the workspace check to <workDir>/<id>.
func (m *Manager) judge(workDir, id string) error {
	if m.check == nil {
		return mcptool.NewError(toolerr.CodeWorkDirDenied,
			"this server's workspace check was not set up (workspace.NewManager)")
	}
	return m.check(filepath.Join(filepath.Clean(workDir), id))
}

// Ensure returns a running workspace for id, creating the container if needed.
// Idempotent: calling Ensure twice for the same id returns the same handle.
// If a container with the expected name already exists (e.g. across server
// restart), it is reattached rather than recreated.
func (m *Manager) Ensure(ctx context.Context, workDir, id string) (*Workspace, error) {
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(workDir) {
		return nil, fmt.Errorf("work_dir %q must be an absolute path", workDir)
	}
	if err := m.judge(workDir, id); err != nil {
		return nil, err
	}

	if w, ok := m.lookup(workDir, id); ok {
		return w, nil
	}

	w := &Workspace{
		ID: id,
		// The container name carries the work directory too: the same
		// workspace_id under two different work directories is two
		// workspaces, and one long-lived container cannot serve both.
		ContainerName: containerName(workDir, id),
		HostBaseDir:   filepath.Join(workDir, id),
		HostWorkDir:   filepath.Join(workDir, id, "work"),
		// DuckDB file lives inside the work/ directory so it is exposed via
		// the single bind-mount of work/ → /work, and DuckDB can create it
		// on first connect without us pre-touching an empty (invalid) file.
		HostDBPath: filepath.Join(workDir, id, "work", "analysis.duckdb"),
		WorkDir:    workDir,
	}
	if err := makeWorkDir(workDir, id); err != nil {
		return nil, err
	}

	// Reuse the container of that name if it can serve; replace it if not.
	found, err := m.podman.Find(ctx, w.ContainerName)
	if err != nil {
		return nil, err
	}
	containerID := ""
	if found != nil {
		if m.reusable(ctx, *found) {
			containerID = found.ID
		} else {
			lctx, cancel := lifecycle(ctx)
			err := m.podman.Remove(lctx, found.ID)
			cancel()
			if err != nil {
				return nil, fmt.Errorf("replace the workspace's %s container: %w", found.State, err)
			}
		}
	}
	if containerID == "" {
		// A call already cancelled creates nothing; one cancelled while the
		// container is being created lets the creation finish and records it
		// below, so Cleanup removes it (see lifecycle). A creation that
		// outlives the server's shutdown grace is recorded after Cleanup has
		// taken its list; the container carries this process as its owner,
		// and the next server's sweep removes it (ADR-0015).
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		owner, _ := m.Owner(ctx) // without one the container is unlabelled: removed at exit, never swept
		lctx, cancel := lifecycle(ctx)
		defer cancel()
		containerID, err = m.podman.Run(lctx, RunOpts{
			Image:       m.cfg.Container.Image,
			Name:        w.ContainerName,
			WorkspaceID: id,
			CPU:         m.cfg.Container.Limits.CPU,
			Memory:      m.cfg.Container.Limits.Memory,
			Network:     m.cfg.Container.Limits.Network,
			Userns:      defaultUserns(),
			Owner:       owner,
			Mounts: []Mount{
				// /work bind-mount alone exposes the DuckDB file at
				// /work/analysis.duckdb (it lives inside HostWorkDir).
				{HostPath: w.HostWorkDir, ContainerPath: "/work"},
			},
		})
		if err != nil {
			return nil, err
		}
	}
	w.ContainerID = containerID
	m.remember(workDir, id, w)
	return w, nil
}

// reusable decides whether Ensure may attach to a container it found by name
// (ADR-0015). One that is not running cannot take an exec: it is replaced —
// attaching to it used to fail every execute_code with podman's 125 until the
// workspace was deleted. A running one whose owner is gone is replaced too:
// another server's sweep would remove it under us. A running one whose owner
// lives, or that has no owner labels, or whose owner cannot be judged, is
// attached to as before.
func (m *Manager) reusable(ctx context.Context, c Container) bool {
	if !c.Running() {
		return false
	}
	o, ok := c.Owner()
	if !ok {
		return true
	}
	alive, known := ownerAlive(ctx, m.procs, o)
	return alive || !known
}

// makeWorkDir creates <workDir>/<id>/work and refuses a workspace whose
// directory is not really there. work_dir is the one path the caller vouched
// for; <id> and <id>/work beneath it may be links, planted by sandboxed code
// whenever a caller names a work_dir inside another workspace's /work. Both
// the mkdir and, after it, the bind mount would follow such a link onto the
// host. The directory is made through an os.Root on work_dir, which refuses a
// path that leaves it, and what was made is then compared with what was asked
// for, because podman is handed the path and resolves it on its own.
func makeWorkDir(workDir, id string) error {
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return fmt.Errorf("open work_dir: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(filepath.Join(id, "work"), 0o755); err != nil {
		return fmt.Errorf("mkdir workdir: %w", err)
	}
	realBase, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		return fmt.Errorf("resolve work_dir: %w", err)
	}
	want := filepath.Join(realBase, id, "work")
	got, err := filepath.EvalSymlinks(filepath.Join(workDir, id, "work"))
	if err != nil {
		return fmt.Errorf("resolve workdir: %w", err)
	}
	if got != want {
		return fmt.Errorf("refused: workspace %q is a link to %s, not a directory under work_dir", id, got)
	}
	return nil
}

// workspaceKey addresses a workspace the way a caller does: the pair of the
// work directory it lives in and its id (organization ADR-021).
func workspaceKey(workDir, id string) string { return workDir + "\x00" + id }

// lookup, remember and forget are the only code that touches m.workspaces by
// key, and all three take the pair. Release and Delete used to evict with the
// bare id while Ensure stored under the pair, so nothing was ever evicted: a
// deleted workspace kept answering Ensure with the handle of a container that
// no longer existed, until the server restarted. TestWorkspaceIdentityIsSpelledOnce
// keeps a fourth spelling from appearing.
func (m *Manager) lookup(workDir, id string) (*Workspace, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.workspaces[workspaceKey(workDir, id)]
	if ok {
		w.LastUsed = time.Now()
	}
	return w, ok
}

func (m *Manager) remember(workDir, id string, w *Workspace) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.LastUsed = time.Now()
	m.workspaces[workspaceKey(workDir, id)] = w
}

func (m *Manager) forget(workDir, id string) (*Workspace, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := workspaceKey(workDir, id)
	w, ok := m.workspaces[key]
	delete(m.workspaces, key)
	return w, ok
}

// containerName derives a podman container name from that pair. The digest
// keeps the name short and legal while staying stable across restarts, so a
// workspace reattaches to its own container rather than someone else's.
//
// This is the only place the name is spelled. Delete and PreviewDelete used to
// build "data-toolbox-mcp-<id>" by hand — the name from before the work
// directory was part of the identity — and so looked for a container Ensure
// never creates.
func containerName(workDir, id string) string {
	sum := sha256.Sum256([]byte(workDir))
	return "data-toolbox-mcp-" + id + "-" + hex.EncodeToString(sum[:4])
}

// Release removes the container for id. Disk state (analysis.duckdb, work/)
// is preserved so the workspace can be ensured again later.
func (m *Manager) Release(ctx context.Context, workDir, id string) error {
	w, ok := m.forget(workDir, id)
	if !ok {
		return nil
	}
	lctx, cancel := lifecycle(ctx)
	defer cancel()
	return m.podman.Remove(lctx, w.ContainerID)
}

// lifecycleTimeout bounds one container creation, stop or removal.
const lifecycleTimeout = 5 * time.Minute

// lifecycle is the context a container's creation, stop or removal runs
// under: the call's values without its cancellation, bounded by
// lifecycleTimeout. These steps change what exists, and podman killed half-way
// leaves a state no one recorded — a container created but never remembered,
// which Cleanup then never stops, or one half removed. Since the module began
// cancelling calls (notifications/cancelled, the server's end; ADR-0013), a
// cancellation reaches them; it now waits for the step to finish instead.
func lifecycle(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), lifecycleTimeout)
}

// Exec runs cmd inside the container backing w, with an optional per-call
// timeout. A timeout of 0 means no timeout. Returns the container's stdout,
// stderr, and exit code. A non-zero exit code is not itself an error — the
// caller checks ExitCode (e.g. script errors are propagated via stderr).
//
// Exit 125 is podman's own failure. When the container behind w is then not
// running — stopped, removed, or replaced under the same name — the handle is
// dropped and Exec answers an error, so the next call's Ensure starts a new
// container (architecture §5.3, ADR-0015). The command is not run again: it
// cannot be told whether it ran part-way. A script that itself exits 125 in
// a running container is returned as a result, as any other exit code.
func (m *Manager) Exec(ctx context.Context, w *Workspace, cmd []string, timeout time.Duration) (*ExecResult, error) {
	runCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	res, err := m.podman.Exec(runCtx, ExecOpts{
		ContainerID: w.ContainerID,
		Cmd:         cmd,
	})
	if err != nil || res.ExitCode != podmanFailed {
		return res, err
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateCheckTimeout)
	defer cancel()
	c, ferr := m.podman.Find(fctx, w.ContainerName)
	if ferr != nil || (c != nil && c.Running() && c.ID == w.ContainerID) {
		return res, nil
	}
	if cached, ok := m.lookup(w.WorkDir, w.ID); ok && cached == w {
		m.forget(w.WorkDir, w.ID)
	}
	return nil, errors.New("the workspace's container is no longer running (it was stopped or removed " +
		"outside this call), so the code did not run or did not finish; call again to start a new container")
}

// podmanFailed is the exit code podman answers for its own failure, as
// opposed to one from the command it ran.
const podmanFailed = 125

// stateCheckTimeout bounds the look at a container after a failed exec.
const stateCheckTimeout = 30 * time.Second

// defaultUserns returns the --userns spec to pass to podman so the container
// can write to bind-mounted host files. On rootless Podman we map the current
// host user to the container's USER (uid 1000 per the runtime Dockerfile).
// Returns empty when running as root (no remap needed).
func defaultUserns() string {
	if os.Getuid() <= 0 {
		return ""
	}
	return "keep-id:uid=1000,gid=1000"
}

// WorkspaceInfo is the shape returned by Manager.List, designed to match the
// `list_workspaces` MCP tool's contract (ADR-0006).
type WorkspaceInfo struct {
	ID             string    `json:"id"`
	LastUsed       time.Time `json:"last_used"`
	ContainerState string    `json:"container_state"` // "running" / "stopped" / "absent"
	// HostWorkDir is the absolute host path of the workspace's /work mount
	// (added in v0.2.1 per ADR-0006 amendment). Lets the LLM tell the user
	// where artifacts written to /work/<name> actually land on disk.
	HostWorkDir string `json:"host_work_dir"`
}

// List returns metadata for every workspace whose disk state is present under
// workspace_dir. Truth source is disk (ADR-0006); the in-memory map is not
// consulted so workspaces left over from previous server runs are also
// discovered. An absent workspace_dir is not an error — an empty slice is
// returned.
func (m *Manager) List(ctx context.Context, workDir string) ([]WorkspaceInfo, error) {
	entries, err := os.ReadDir(workDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []WorkspaceInfo{}, nil
		}
		return nil, fmt.Errorf("read work_dir: %w", err)
	}
	infos := make([]WorkspaceInfo, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		if err := ValidateID(id); err != nil {
			// Skip non-workspace directories (hidden files, stray dirs, etc.).
			continue
		}
		// A valid-looking name is not evidence of a workspace. The shipped
		// config nests the log directory inside workspace_dir
		// (log_file = "<workspace_dir>/logs/server.log"), and "logs" passes
		// ValidateID, so it was listed as a workspace with a host_work_dir
		// that does not exist — and an agent told to "discover prior
		// workspaces" could pick it and have execute_code create work/ and
		// analysis.duckdb inside the log directory.
		//
		// Ensure always creates <id>/work, so that directory is the marker.
		// An operator may nest anything under workspace_dir; the listing
		// must not assume otherwise.
		if st, err := os.Stat(filepath.Join(workDir, id, "work")); err != nil || !st.IsDir() {
			continue
		}
		info := WorkspaceInfo{
			ID:          id,
			HostWorkDir: filepath.Join(workDir, id, "work"),
		}
		// last_used: prefer the DuckDB file mtime; fall back to the directory mtime.
		dbPath := filepath.Join(workDir, id, "work", "analysis.duckdb")
		if st, err := os.Stat(dbPath); err == nil {
			info.LastUsed = st.ModTime()
		} else if fi, err := e.Info(); err == nil {
			info.LastUsed = fi.ModTime()
		}
		// container_state: ask podman; "absent" is the safe default on error.
		if state, err := m.podman.ContainerState(ctx, containerName(workDir, id)); err == nil {
			info.ContainerState = state
		} else {
			info.ContainerState = "absent"
		}
		infos = append(infos, info)
	}
	return infos, nil
}

// ContainerStateOf returns the workspace container's state ("running" /
// "stopped" / "absent") without ensuring the workspace. Used by tools that
// want to surface state without side-effects.
func (m *Manager) ContainerStateOf(ctx context.Context, workDir, id string) (string, error) {
	return m.podman.ContainerState(ctx, containerName(workDir, id))
}

// DeletePreview describes what would be removed by Delete, without doing
// anything (ADR-0010 / v0.4.0). Returned by PreviewDelete.
type DeletePreview struct {
	WorkspaceID    string
	ContainerID    string // empty when absent
	ContainerState string // "running" / "stopped" / "absent"
	HostBaseDir    string
	HostWorkDir    string
	HostDBPath     string
	DiskUsageBytes int64
}

// PreviewDelete returns metadata describing what a Delete(id) call would
// remove, without removing anything. Same defense-in-depth ID + path-traversal
// checks as Delete, so it errors on bad input before doing any work.
func (m *Manager) PreviewDelete(ctx context.Context, workDir, id string) (*DeletePreview, error) {
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	if err := m.judge(workDir, id); err != nil {
		return nil, err
	}
	baseDir := filepath.Join(workDir, id)
	cleaned := filepath.Clean(baseDir)
	parentClean := filepath.Clean(workDir)
	if filepath.Dir(cleaned) != parentClean {
		return nil, fmt.Errorf("refused: %s is not a direct child of %s", cleaned, parentClean)
	}
	preview := &DeletePreview{
		WorkspaceID: id,
		HostBaseDir: cleaned,
		HostWorkDir: filepath.Join(cleaned, "work"),
		HostDBPath:  filepath.Join(cleaned, "work", "analysis.duckdb"),
	}
	name := containerName(workDir, id)
	if cid, err := m.podman.FindByName(ctx, name); err == nil {
		preview.ContainerID = cid
	}
	if state, err := m.podman.ContainerState(ctx, name); err == nil {
		preview.ContainerState = state
	} else {
		preview.ContainerState = "absent"
	}
	preview.DiskUsageBytes = diskUsage(cleaned)
	return preview, nil
}

// diskUsage returns the cumulative byte count of all regular files under root.
// Missing root → 0 (not an error). Walk errors mid-way → best-effort partial.
func diskUsage(root string) int64 {
	var total int64
	_ = filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// Delete tears down a workspace completely: the container (if any) is
// force-removed and the on-disk state (analysis.duckdb, work/, _upload/,
// _code/, ...) is wiped. Irreversible.
//
// Defense-in-depth: even though ValidateID restricts the id syntax, we
// recompute the cleaned absolute path and verify it is a direct child of
// workspace_dir before calling os.RemoveAll, to make path-traversal bugs
// reachable only by lying about workspace_dir itself.
func (m *Manager) Delete(ctx context.Context, workDir, id string) error {
	if err := ValidateID(id); err != nil {
		return err
	}
	if err := m.judge(workDir, id); err != nil {
		return err
	}

	baseDir := filepath.Join(workDir, id)
	cleaned := filepath.Clean(baseDir)
	parentClean := filepath.Clean(workDir)
	if filepath.Dir(cleaned) != parentClean {
		return fmt.Errorf("refused to delete: %s is not a direct child of %s", cleaned, parentClean)
	}

	// Remove the container if it exists. Use FindByName so an absent
	// container is not an error.
	containerID, err := m.podman.FindByName(ctx, containerName(workDir, id))
	if err != nil {
		return err
	}
	// Drop the cached handle first: it names the container being removed, and
	// a removal that fails half-way must not leave Ensure answering with it;
	// the next Ensure finds whatever remains by name.
	m.forget(workDir, id)
	if containerID != "" {
		lctx, cancel := lifecycle(ctx)
		defer cancel()
		if err := m.podman.Remove(lctx, containerID); err != nil {
			return fmt.Errorf("remove container: %w", err)
		}
	}

	// Wipe disk state.
	if err := os.RemoveAll(cleaned); err != nil {
		return fmt.Errorf("remove disk state: %w", err)
	}
	return nil
}

// cleanupTimeout bounds the whole of Cleanup. The signals are held while it
// runs (cmd's holdSignals), so this bound is the way out of a podman that
// hangs; a container it leaves behind is swept by the next server's start
// (ADR-0015).
const cleanupTimeout = 30 * time.Second

// Cleanup removes every tracked workspace's container, all at once, and
// returns how many it tried. Intended for the server's exit. Removing one
// container takes a fraction of a second (Remove), and the removals run side
// by side, so a client that sends SIGTERM a few seconds after closing stdin
// finds them done. Every workspace is attempted; the errors are joined.
func (m *Manager) Cleanup(ctx context.Context) (int, error) {
	m.mu.Lock()
	tracked := make([]*Workspace, 0, len(m.workspaces))
	for key, w := range m.workspaces {
		tracked = append(tracked, w)
		delete(m.workspaces, key)
	}
	m.mu.Unlock()

	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.cleanupTimeout)
	defer cancel()
	errs := make([]error, len(tracked))
	var wg sync.WaitGroup
	for i, w := range tracked {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.podman.Remove(cctx, w.ContainerID); err != nil {
				errs[i] = fmt.Errorf("%s: %w", w.ContainerName, err)
			}
		}()
	}
	wg.Wait()
	return len(tracked), errors.Join(errs...)
}

// SweepResult is what Sweep did.
type SweepResult struct {
	Removed int // containers whose owner is gone, removed
	Kept    int // containers with a live owner, or none recorded, or one that could not be judged
	Failed  int // removals that failed
}

// Sweep removes the containers whose owner is gone: every container this
// server's binary created (Label) whose owner labels name a process that no
// longer runs, or a later process under the same PID (ADR-0015). Several
// servers run side by side, one per client session, so a container is never
// removed for carrying Label alone: one without owner labels — created with
// stop_on_exit = false, or by v0.10.0 and before — and one whose owner cannot
// be judged are kept. Containers are removed by ID, so one that an Ensure has
// just replaced under the same name is not touched.
func (m *Manager) Sweep(ctx context.Context) (SweepResult, error) {
	var res SweepResult
	all, err := m.podman.ListLabeled(ctx)
	if err != nil {
		return res, err
	}
	judged := map[Owner]bool{} // owner -> may be removed
	var errs []error
	for _, c := range all {
		o, ok := c.Owner()
		if !ok {
			res.Kept++
			continue
		}
		gone, seen := judged[o]
		if !seen {
			alive, known := ownerAlive(ctx, m.procs, o)
			gone = known && !alive
			judged[o] = gone
		}
		if !gone {
			res.Kept++
			continue
		}
		if err := m.podman.Remove(ctx, c.ID); err != nil {
			res.Failed++
			errs = append(errs, err)
			continue
		}
		res.Removed++
	}
	return res, errors.Join(errs...)
}
