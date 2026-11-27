package workspace_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
)

// A command whose exec times out is killed inside the container, not only on
// the host. Measured before the fix: SIGKILL to the podman exec client left
// the command running in the container. Skipped unless
// DATA_TOOLBOX_TEST_PODMAN=1 is set.
func TestIntegrationATimedOutExecLeavesNothingRunning(t *testing.T) {
	if os.Getenv("DATA_TOOLBOX_TEST_PODMAN") != "1" {
		t.Skip("set DATA_TOOLBOX_TEST_PODMAN=1 to run podman integration tests")
	}
	// The runtime image, which keeps its container running for exec; alpine's
	// default command ends at once. DATA_TOOLBOX_TEST_EXEC_IMAGE overrides.
	cfg := config.Default()
	image := cfg.Container.Image
	if v := os.Getenv("DATA_TOOLBOX_TEST_EXEC_IMAGE"); v != "" {
		image = v
	}
	cfg.Container.Image = image
	cfg.Container.Limits.CPU = ""
	cfg.Container.Limits.Memory = ""
	pc := workspace.NewPodmanClient()
	ctx := context.Background()
	if ok, err := pc.ImageExists(ctx, image); err != nil {
		t.Skipf("podman image exists failed (is podman running?): %v", err)
	} else if !ok {
		t.Skipf("test image %q not present locally; run `podman pull %s` first", image, image)
	}
	m := workspace.NewManager(cfg, pc, func(string) error { return nil })
	work := t.TempDir()
	t.Cleanup(func() { _ = m.Delete(ctx, work, "itestkill") })
	w, err := m.Ensure(ctx, work, "itestkill")
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	if state, err := m.ContainerStateOf(ctx, work, "itestkill"); err != nil || state != "running" {
		t.Fatalf("container state = %q (%v); the test image must keep its container running", state, err)
	}
	start := time.Now()
	_, _ = m.Exec(ctx, w, []string{"sleep", "37"}, time.Second)
	if took := time.Since(start); took < time.Second || took > 20*time.Second {
		t.Fatalf("the exec took %v; it should have run until its 1 s timeout", took)
	}
	res, err := m.Exec(ctx, w, []string{"sh", "-c", `for p in /proc/[0-9]*; do tr '\000' ' ' < "$p/cmdline"; echo; done`}, 10*time.Second)
	if err != nil {
		t.Fatalf("list processes: %v", err)
	}
	if strings.Contains(string(res.Stdout), "sleep 37") {
		t.Fatalf("the timed-out command is still running in the container:\n%s", res.Stdout)
	}
}
