package workspace

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
)

// ctxRunner answers like podman and records, for each subcommand, whether its
// ctx had ended by the time the command finished. "run" and "rm" take a while,
// so a cancellation can land while they are going.
type ctxRunner struct {
	mu    sync.Mutex
	ended map[string]error
}

func (r *ctxRunner) Run(ctx context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
	var out []byte
	switch args[0] {
	case "ps":
		out = []byte("")
	case "run", "rm":
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
		if args[0] == "run" {
			out = []byte("abc123\n")
		}
	}
	r.mu.Lock()
	r.ended[args[0]] = ctx.Err()
	r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, -1, err
	}
	return out, nil, 0, nil
}

// A call cancelled while its container is being created lets the creation
// finish and records the container, so Cleanup stops it. podman run killed
// half-way would leave a container no one recorded.
func TestACancelledEnsureStillRecordsTheContainer(t *testing.T) {
	cfg := config.Default()
	work := t.TempDir()
	r := &ctxRunner{ended: map[string]error{}}
	m := NewManager(cfg, &PodmanClient{binary: "podman", runner: r}, allowAll)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := m.Ensure(ctx, work, "alpha"); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := r.ended["run"]; err != nil {
		t.Fatalf("podman run saw the call's cancellation: %v", err)
	}
	if w, ok := m.lookup(work, "alpha"); !ok || w.ContainerID != "abc123" {
		t.Fatalf("the created container is not recorded: %+v %v", w, ok)
	}
}

// A call already cancelled creates nothing.
func TestAnAlreadyCancelledEnsureCreatesNothing(t *testing.T) {
	cfg := config.Default()
	r := &ctxRunner{ended: map[string]error{}}
	m := NewManager(cfg, &PodmanClient{binary: "podman", runner: r}, allowAll)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Ensure(ctx, t.TempDir(), "alpha"); err == nil {
		t.Fatal("a cancelled Ensure succeeded")
	}
	if _, ran := r.ended["run"]; ran {
		t.Fatal("a cancelled Ensure ran podman run")
	}
}

// Delete forgets the handle and finishes the removal even when its call is
// cancelled half-way.
func TestACancelledDeleteFinishesTheRemoval(t *testing.T) {
	cfg := config.Default()
	work := t.TempDir()
	r := &ctxRunner{ended: map[string]error{}}
	m := NewManager(cfg, &PodmanClient{binary: "podman", runner: r}, allowAll)
	if _, err := m.Ensure(context.Background(), work, "alpha"); err != nil {
		t.Fatal(err)
	}
	// FindByName answers the container from here on.
	m.podman.runner = &findRunner{ctxRunner: r}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if err := m.Delete(ctx, work, "alpha"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := r.ended["rm"]; err != nil {
		t.Fatalf("podman rm saw the call's cancellation: %v", err)
	}
	if _, ok := m.lookup(work, "alpha"); ok {
		t.Fatal("the deleted workspace's handle is still cached")
	}
}

// findRunner answers ps with a container id; everything else as ctxRunner.
type findRunner struct{ *ctxRunner }

func (f *findRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	if args[0] == "ps" {
		return []byte("abc123\n"), nil, 0, nil
	}
	return f.ctxRunner.Run(ctx, name, args...)
}
