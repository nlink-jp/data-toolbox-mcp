package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
)

// TestMain points the server's podman at a binary that does not exist, so
// that runServe — its start-up sweep and its exit cleanup — and every
// manager built here never create or remove a real container (ADR-0015).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "data-toolbox-cmd-test")
	if err != nil {
		panic(err)
	}
	missing := filepath.Join(dir, "no-podman-in-unit-tests")
	newPodmanClient = func() *workspace.PodmanClient { return workspace.NewPodmanClientAt(missing) }
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
