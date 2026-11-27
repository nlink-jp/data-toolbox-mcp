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

// killRunner answers podman exec: the first exec waits for its ctx; later
// ones are recorded with the state of their ctx.
type killRunner struct {
	mu    sync.Mutex
	execs [][]string
	live  []bool
}

func (k *killRunner) Run(ctx context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
	k.mu.Lock()
	first := len(k.execs) == 0
	k.execs = append(k.execs, args)
	k.live = append(k.live, ctx.Err() == nil)
	k.mu.Unlock()
	if first {
		<-ctx.Done()
		return nil, nil, -1, ctx.Err()
	}
	return nil, nil, 0, nil
}

// When an exec's ctx ends first, Exec follows with a kill inside the
// container, on a ctx of its own, matching the exec's command line.
func TestAnExecWhoseCtxEndsIsKilledInTheContainer(t *testing.T) {
	k := &killRunner{}
	pc := &PodmanClient{binary: "podman", runner: k}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, _ = pc.Exec(ctx, ExecOpts{ContainerID: "c1", Cmd: []string{"python", "/work/_code/exec-ab12.py"}})
	if len(k.execs) != 2 {
		t.Fatalf("podman calls = %v, want the exec and a kill", k.execs)
	}
	kill := k.execs[1]
	if kill[0] != "exec" || kill[1] != "c1" || kill[2] != "sh" || kill[len(kill)-1] != "python /work/_code/exec-ab12.py" {
		t.Errorf("kill = %q", kill)
	}
	if !k.live[1] {
		t.Error("the kill ran on the exec's ended ctx")
	}
}

// An exec that finishes on its own is not followed by a kill.
func TestAFinishedExecIsNotKilled(t *testing.T) {
	k := &killRunner{execs: [][]string{{"warm"}}, live: []bool{true}}
	pc := &PodmanClient{binary: "podman", runner: k}
	_, _ = pc.Exec(context.Background(), ExecOpts{ContainerID: "c1", Cmd: []string{"python", "x.py"}})
	if len(k.execs) != 2 {
		t.Fatalf("podman calls = %v, want the exec alone", k.execs[1:])
	}
}
