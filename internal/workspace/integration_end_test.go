package workspace_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
)

// endingSetup is the real podman and the runtime image, or a skip.
func endingSetup(t *testing.T) (*config.Config, *workspace.PodmanClient) {
	t.Helper()
	if os.Getenv("DATA_TOOLBOX_TEST_PODMAN") != "1" {
		t.Skip("set DATA_TOOLBOX_TEST_PODMAN=1 to run podman integration tests")
	}
	image := os.Getenv("DATA_TOOLBOX_TEST_IMAGE")
	if image == "" {
		image = "localhost/data-toolbox-runtime:latest"
	}
	pc := workspace.NewPodmanClient()
	if ok, err := pc.ImageExists(context.Background(), image); err != nil || !ok {
		t.Fatalf("image %s: present %v, %v (make runtime-image)", image, ok, err)
	}
	cfg := config.Default()
	cfg.Container.Image = image
	cfg.Container.StopOnExit = true
	return cfg, pc
}

// podmanOut runs podman and returns its trimmed stdout.
func podmanOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("podman", args...).Output()
	if err != nil {
		t.Fatalf("podman %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// Cleanup removes three real containers in well under a second each and all
// at once: the stop that waited 10 seconds per container is gone (ADR-0015).
func TestIntegrationCleanupIsFast(t *testing.T) {
	cfg, pc := endingSetup(t)
	m := workspace.NewManager(cfg, pc, func(string) error { return nil })
	ctx := context.Background()
	work := t.TempDir()
	var ids []string
	for i := range 3 {
		w, err := m.Ensure(ctx, work, fmt.Sprintf("fast%d", i))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, w.ContainerID)
	}
	start := time.Now()
	n, err := m.Cleanup(ctx)
	took := time.Since(start)
	if n != 3 || err != nil {
		t.Fatalf("Cleanup = %d, %v", n, err)
	}
	if took > 5*time.Second {
		t.Errorf("Cleanup of 3 containers took %v", took)
	}
	for _, id := range ids {
		if got := podmanOut(t, "ps", "-a", "-q", "--filter", "id="+id); got != "" {
			t.Errorf("container %s is still there", id)
		}
	}
	t.Logf("Cleanup of 3 containers: %v", took)
}

// A workspace whose container stopped — a cut cleanup, a podman machine
// restart — runs code again: Ensure replaces the stopped container rather
// than attaching to it, and its labels name this process.
func TestIntegrationAStoppedContainerIsReplaced(t *testing.T) {
	cfg, pc := endingSetup(t)
	ctx := context.Background()
	work := t.TempDir()
	first := workspace.NewManager(cfg, pc, func(string) error { return nil })
	w, err := first.Ensure(ctx, work, "stopped")
	if err != nil {
		t.Fatal(err)
	}
	podmanOut(t, "stop", "-t", "0", w.ContainerID)

	m := workspace.NewManager(cfg, pc, func(string) error { return nil })
	defer func() { _, _ = m.Cleanup(ctx) }()
	w2, err := m.Ensure(ctx, work, "stopped")
	if err != nil {
		t.Fatal(err)
	}
	if w2.ContainerID == w.ContainerID {
		t.Fatal("Ensure attached to the stopped container")
	}
	res, err := m.Exec(ctx, w2, []string{"python", "-c", "print(1)"}, 30*time.Second)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("exec in the replacement: %+v, %v", res, err)
	}
	if got := podmanOut(t, "inspect", "--format", `{{index .Config.Labels "owner_pid"}}`, w2.ContainerID); got != fmt.Sprint(os.Getpid()) {
		t.Errorf("owner_pid = %q, want %d", got, os.Getpid())
	}
}

// The sweep removes a container whose owner is gone and keeps one whose owner
// lives and one without owner labels.
func TestIntegrationSweepRemovesOnlyOrphans(t *testing.T) {
	cfg, pc := endingSetup(t)
	ctx := context.Background()
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	orphan := podmanOut(t, "run", "-d", "--label", workspace.Label,
		"--label", fmt.Sprintf("owner_pid=%d", dead.Process.Pid), "--label", "owner_started=Thu Jan 1 00:00:00 1970",
		"--name", "data-toolbox-mcp-itest-orphan-"+suffix, cfg.Container.Image)
	unowned := podmanOut(t, "run", "-d", "--label", workspace.Label,
		"--name", "data-toolbox-mcp-itest-unowned-"+suffix, cfg.Container.Image)
	defer podmanOut(t, "rm", "-f", "-t", "0", orphan, unowned)

	m := workspace.NewManager(cfg, pc, func(string) error { return nil })
	defer func() { _, _ = m.Cleanup(ctx) }()
	mine, err := m.Ensure(ctx, t.TempDir(), "sweep")
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	present := func(id string) bool {
		return podmanOut(t, "ps", "-a", "-q", "--no-trunc", "--filter", "id="+id) != ""
	}
	if present(orphan) {
		t.Error("the sweep kept a container whose owner is gone")
	}
	if !present(unowned) {
		t.Error("the sweep removed a container without owner labels")
	}
	if !present(mine.ContainerID) {
		t.Error("the sweep removed this process's container")
	}
	if res.Removed < 1 {
		t.Errorf("sweep result %+v", res)
	}
}
