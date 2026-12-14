package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Label is the Podman container label used to tag every container created by
// this server. Orphan detection (architecture §6.4) filters on this label.
const Label = "app=data-toolbox-mcp"

// The owner labels name the server process a container ends with (ADR-0015):
// its PID and its start time, which tells a reused PID apart. Only a server
// with stop_on_exit = true writes them; a container without them is never
// swept.
const (
	labelOwnerPID     = "owner_pid"
	labelOwnerStarted = "owner_started"
)

// runner abstracts external command execution so tests can substitute a fake.
// This is NOT a container-engine abstraction (forbidden by ADR-0002); it is
// purely a seam for exec.Command.
type runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	return stdout.Bytes(), stderr.Bytes(), exitCode, err
}

// PodmanClient calls the local podman binary via exec. Per ADR-0002, there is
// no engine-abstraction interface (Docker is not supported in Phase 1).
type PodmanClient struct {
	binary string
	runner runner
}

// NewPodmanClient returns a client that invokes the `podman` binary on PATH.
func NewPodmanClient() *PodmanClient {
	return NewPodmanClientAt("podman")
}

// NewPodmanClientAt returns a client that invokes the podman binary at
// binary. Unit tests name one that does not exist, so that no test outside
// the opt-in integration files creates a container (ADR-0015).
func NewPodmanClientAt(binary string) *PodmanClient {
	return &PodmanClient{binary: binary, runner: execRunner{}}
}

// Mount is a host->container bind mount.
type Mount struct {
	HostPath, ContainerPath string
	ReadOnly                bool
}

// RunOpts describes parameters for `podman run -d`.
type RunOpts struct {
	Image       string
	Name        string
	WorkspaceID string
	Mounts      []Mount
	CPU         string
	Memory      string
	Network     string
	// Userns maps host UID/GID into the container so bind-mounted host files
	// (owned by the invoking user) stay writable from inside. On macOS/Linux
	// rootless Podman this is typically "keep-id:uid=1000,gid=1000" so the
	// container's uid 1000 (USER directive in the runtime Dockerfile) is the
	// host user. See shell-agent-v2 ADR-0004.
	Userns string
	// Owner, when set, is written as the owner labels: the container ends
	// with that process (ADR-0015).
	Owner *Owner
}

// Run starts a detached container and returns its ID.
func (c *PodmanClient) Run(ctx context.Context, opts RunOpts) (string, error) {
	args := []string{"run", "-d",
		"--label", Label,
		"--label", "workspace_id=" + opts.WorkspaceID,
		"--name", opts.Name,
	}
	if opts.Owner != nil {
		args = append(args,
			"--label", labelOwnerPID+"="+strconv.Itoa(opts.Owner.PID),
			"--label", labelOwnerStarted+"="+opts.Owner.Started)
	}
	if opts.CPU != "" {
		args = append(args, "--cpus", opts.CPU)
	}
	if opts.Memory != "" {
		args = append(args, "--memory", opts.Memory)
	}
	if opts.Network != "" {
		args = append(args, "--network", opts.Network)
	}
	if opts.Userns != "" {
		args = append(args, "--userns", opts.Userns)
	}
	for _, m := range opts.Mounts {
		spec := fmt.Sprintf("%s:%s", m.HostPath, m.ContainerPath)
		if m.ReadOnly {
			spec += ":ro"
		}
		args = append(args, "-v", spec)
	}
	args = append(args, opts.Image)

	stdout, stderr, code, err := c.runner.Run(ctx, c.binary, args...)
	if err != nil || code != 0 {
		return "", fmt.Errorf("podman run failed (exit %d): %s: %w", code, string(stderr), err)
	}
	return strings.TrimSpace(string(stdout)), nil
}

// ExecOpts describes parameters for `podman exec`.
type ExecOpts struct {
	ContainerID string
	Cmd         []string
}

// ExecResult bundles the result of one exec call.
type ExecResult struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Exec runs a command inside the container.
// A non-zero ExitCode is NOT returned as an error; the caller inspects ExitCode
// (typical for Python script runs where exit != 0 is just a script failure).
// A returned error indicates podman itself failed (binary missing, container
// gone, etc.).
//
// When ctx ends first (a timeout, a cancelled call, the server's end), killing
// the podman client leaves the command running inside the container, so Exec
// then kills it there too (killInContainer).
func (c *PodmanClient) Exec(ctx context.Context, opts ExecOpts) (*ExecResult, error) {
	args := append([]string{"exec", opts.ContainerID}, opts.Cmd...)
	stdout, stderr, code, err := c.runner.Run(ctx, c.binary, args...)
	if ctx.Err() != nil {
		c.killInContainer(ctx, opts)
	}
	if err != nil && code == -1 {
		return nil, fmt.Errorf("podman exec failed to start: %w", err)
	}
	return &ExecResult{Stdout: stdout, Stderr: stderr, ExitCode: code}, nil
}

// killScript kills, inside the container, every process whose command line
// begins with $0 (the exec's own command line). It reads /proc with the shell
// and tr alone, which every image has; the runtime image has no ps or pkill.
// Its own command line begins with "sh", so it never matches itself.
const killScript = `for p in /proc/[0-9]*; do
  c=$(tr '\000' ' ' < "$p/cmdline" 2>/dev/null) || continue
  case "$c" in "$0 "*) kill -KILL "${p#/proc/}" 2>/dev/null ;; esac
done`

// killTimeout bounds the kill that follows an exec whose ctx ended.
const killTimeout = 30 * time.Second

// killInContainer ends what opts.Cmd started inside the container, after
// ctx ended. Measured with podman 5 on macOS: SIGKILL to the `podman exec`
// client leaves the command running in the container, so a timed-out or
// cancelled execute_code kept its Python going. The command line carries a
// script name random per call, so the match finds that call's process and no
// other; a process the code itself started under another command line is not
// followed. It runs apart from ctx, which has already ended.
func (c *PodmanClient) killInContainer(ctx context.Context, opts ExecOpts) {
	if len(opts.Cmd) == 0 {
		return
	}
	kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), killTimeout)
	defer cancel()
	_, _, _, _ = c.runner.Run(kctx, c.binary, "exec", opts.ContainerID,
		"sh", "-c", killScript, strings.Join(opts.Cmd, " "))
}

// exactName is the `podman ps --filter` that matches one container name and
// nothing else. Podman reads `name=` as an unanchored regular expression, so
// `name=data-toolbox-mcp-gamma` also matches data-toolbox-mcp-gamma2-… and the
// same id under another work directory. With two hits the "ID" came back as
// two lines, and with one wrong hit a delete force-removed somebody else's
// container.
func exactName(name string) string {
	return "name=^" + regexp.QuoteMeta(name) + "$"
}

// ContainerState reports whether the container named `name` is running,
// stopped (exited / created / paused), or absent. Used by list_workspaces
// (ADR-0006) to surface workspace state to the LLM without an Ensure.
func (c *PodmanClient) ContainerState(ctx context.Context, name string) (string, error) {
	stdout, stderr, code, err := c.runner.Run(ctx, c.binary,
		"ps", "-a", "--filter", exactName(name), "--format", "{{.State}}")
	if err != nil && code == -1 {
		return "", fmt.Errorf("podman ps: %w", err)
	}
	if code != 0 {
		return "", fmt.Errorf("podman ps (exit %d): %s", code, string(stderr))
	}
	state := strings.TrimSpace(string(stdout))
	switch state {
	case "":
		return "absent", nil
	case "running":
		return "running", nil
	default:
		// exited, created, paused, configured — all "not running".
		return "stopped", nil
	}
}

// FindByName returns the container ID for the given name, or "" if no
// container with that name exists.
func (c *PodmanClient) FindByName(ctx context.Context, name string) (string, error) {
	stdout, stderr, code, err := c.runner.Run(ctx, c.binary,
		"ps", "-a", "--filter", exactName(name), "--format", "{{.ID}}")
	if err != nil && code == -1 {
		return "", fmt.Errorf("podman ps: %w", err)
	}
	if code != 0 {
		return "", fmt.Errorf("podman ps (exit %d): %s", code, string(stderr))
	}
	return strings.TrimSpace(string(stdout)), nil
}

// Remove removes the container at once: `rm -f -t 0` kills it without the
// stop timeout. The image's PID 1 is `sleep infinity`, which ignores SIGTERM,
// so the default stop always waited the full 10 seconds before SIGKILL
// (10.12 s measured against 0.19 s), and a server's exit cleanup ran out of
// time. The container holds no state of its own — /work is on the host — so
// there is nothing the wait protects (ADR-0015). A container already gone is
// not an error (podman 6.2.1 exits 0).
func (c *PodmanClient) Remove(ctx context.Context, containerID string) error {
	_, stderr, code, err := c.runner.Run(ctx, c.binary, "rm", "-f", "-t", "0", containerID)
	if err != nil && code == -1 {
		return fmt.Errorf("podman rm: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("podman rm (exit %d): %s", code, string(stderr))
	}
	return nil
}

// Container is what `podman ps --format json` says about one container.
type Container struct {
	ID     string            `json:"Id"`
	State  string            `json:"State"`
	Labels map[string]string `json:"Labels"`
}

// Running reports whether the container can take an exec.
func (c Container) Running() bool { return c.State == "running" }

// Owner returns the process the container ends with, read from its owner
// labels; ok is false when it has none or they cannot be read.
func (c Container) Owner() (Owner, bool) {
	ps, okPID := c.Labels[labelOwnerPID]
	started, okStarted := c.Labels[labelOwnerStarted]
	if !okPID || !okStarted || started == "" {
		return Owner{}, false
	}
	pid, err := strconv.Atoi(ps)
	if err != nil || pid <= 0 {
		return Owner{}, false
	}
	return Owner{PID: pid, Started: started}, true
}

// psJSON runs `podman ps -a --filter <filter> --format json`.
func (c *PodmanClient) psJSON(ctx context.Context, filter string) ([]Container, error) {
	stdout, stderr, code, err := c.runner.Run(ctx, c.binary,
		"ps", "-a", "--filter", filter, "--format", "json")
	if err != nil && code == -1 {
		return nil, fmt.Errorf("podman ps: %w", err)
	}
	if code != 0 {
		return nil, fmt.Errorf("podman ps (exit %d): %s", code, string(stderr))
	}
	if len(bytes.TrimSpace(stdout)) == 0 {
		return nil, nil
	}
	var out []Container
	if err := json.Unmarshal(stdout, &out); err != nil {
		return nil, fmt.Errorf("podman ps: read the listing: %w", err)
	}
	return out, nil
}

// Find returns the container named name with its state and labels, or nil
// when there is none.
func (c *PodmanClient) Find(ctx context.Context, name string) (*Container, error) {
	found, err := c.psJSON(ctx, exactName(name))
	if err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return &found[0], nil
	default:
		return nil, fmt.Errorf("podman ps: %d containers answer to the name %s", len(found), name)
	}
}

// ListLabeled returns every container this server's binary created, by any
// process: the ones carrying Label.
func (c *PodmanClient) ListLabeled(ctx context.Context) ([]Container, error) {
	return c.psJSON(ctx, "label="+Label)
}

// ImageExists reports whether the image is present locally.
func (c *PodmanClient) ImageExists(ctx context.Context, image string) (bool, error) {
	_, _, code, err := c.runner.Run(ctx, c.binary, "image", "exists", image)
	if err != nil && code == -1 {
		return false, fmt.Errorf("podman image exists: %w", err)
	}
	switch code {
	case 0:
		return true, nil
	case 1:
		return false, nil
	default:
		return false, fmt.Errorf("podman image exists: unexpected exit %d", code)
	}
}
