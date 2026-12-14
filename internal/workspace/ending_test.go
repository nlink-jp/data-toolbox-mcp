package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
)

// fakeProcs is a process table: pid -> start time. A pid in unknown answers
// an error, as a ps that cannot run does.
type fakeProcs struct {
	started map[int]string
	unknown map[int]bool
}

func (f *fakeProcs) Exists(pid int) (bool, error) {
	if f.unknown[pid] {
		return false, errors.New("cannot tell")
	}
	_, ok := f.started[pid]
	return ok, nil
}

func (f *fakeProcs) Started(_ context.Context, pid int) (string, bool, error) {
	if f.unknown[pid] {
		return "", false, errors.New("cannot tell")
	}
	s, ok := f.started[pid]
	return s, ok, nil
}

// selfProcs knows this process, started at "T0".
func selfProcs() *fakeProcs {
	return &fakeProcs{started: map[int]string{os.Getpid(): "T0"}}
}

// podmanHost is a podman that holds containers with a state and labels, and
// answers the json listing, run, rm and exec. Exec answers 125 for a
// container that is not running or not there, as podman does.
type podmanHost struct {
	mu         sync.Mutex
	next       int
	containers []Container
	names      map[string]string // id -> name
	calls      [][]string
	execCode   int // what an exec in a running container exits with
}

func newPodmanHost() *podmanHost { return &podmanHost{names: map[string]string{}} }

func (h *podmanHost) add(name, state string, labels map[string]string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	id := fmt.Sprintf("cid-%d", h.next)
	if labels == nil {
		labels = map[string]string{}
	}
	labels["app"] = "data-toolbox-mcp"
	h.containers = append(h.containers, Container{ID: id, State: state, Labels: labels})
	h.names[id] = name
	return id
}

func (h *podmanHost) find(id string) (int, bool) {
	for i, c := range h.containers {
		if c.ID == id {
			return i, true
		}
	}
	return 0, false
}

func (h *podmanHost) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, int, error) {
	h.mu.Lock()
	h.calls = append(h.calls, args)
	h.mu.Unlock()
	switch args[0] {
	case "run":
		name := ""
		labels := map[string]string{}
		for i := 0; i+1 < len(args); i++ {
			switch args[i] {
			case "--name":
				name = args[i+1]
			case "--label":
				k, v, _ := strings.Cut(args[i+1], "=")
				labels[k] = v
			}
		}
		return []byte(h.add(name, "running", labels) + "\n"), nil, 0, nil
	case "ps":
		h.mu.Lock()
		defer h.mu.Unlock()
		filter := args[3]
		var out []string
		for _, c := range h.containers {
			if strings.HasPrefix(filter, "name=") && filter != exactName(h.names[c.ID]) {
				continue
			}
			lb := []string{}
			for k, v := range c.Labels {
				lb = append(lb, fmt.Sprintf("%q:%q", k, v))
			}
			out = append(out, fmt.Sprintf(`{"Id":%q,"State":%q,"Labels":{%s}}`, c.ID, c.State, strings.Join(lb, ",")))
		}
		return []byte("[" + strings.Join(out, ",") + "]"), nil, 0, nil
	case "rm":
		h.mu.Lock()
		defer h.mu.Unlock()
		if i, ok := h.find(args[len(args)-1]); ok {
			h.containers = append(h.containers[:i], h.containers[i+1:]...)
		}
		return nil, nil, 0, nil // rm -f: a missing container is not an error
	case "exec":
		h.mu.Lock()
		defer h.mu.Unlock()
		if i, ok := h.find(args[1]); ok && h.containers[i].State == "running" {
			return nil, nil, h.execCode, nil
		}
		return nil, []byte("no such container"), 125, nil
	}
	return nil, nil, 0, nil
}

// removed lists the ids rm was called with.
func (h *podmanHost) removed() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var ids []string
	for _, c := range h.calls {
		if c[0] == "rm" {
			ids = append(ids, c[len(c)-1])
		}
	}
	return ids
}

func (h *podmanHost) ran() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if c[0] == "run" {
			n++
		}
	}
	return n
}

func newEndingManager(stopOnExit bool) (*Manager, *podmanHost, *fakeProcs) {
	cfg := config.Default()
	cfg.Container.StopOnExit = stopOnExit
	h := newPodmanHost()
	m := NewManager(cfg, &PodmanClient{binary: "podman", runner: h}, allowAll)
	p := selfProcs()
	m.procs = p
	return m, h, p
}

func owned(pid int, started string) map[string]string {
	return map[string]string{labelOwnerPID: fmt.Sprint(pid), labelOwnerStarted: started}
}

// Remove kills at once: `rm -f -t 0`, never the 10-second stop.
func TestRemoveKillsAtOnce(t *testing.T) {
	fr := &fakeRunner{}
	if err := newFakeClient(fr).Remove(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fr.calls[0], " "); got != "podman rm -f -t 0 c1" {
		t.Errorf("Remove ran %q", got)
	}
}

// A container this server creates with stop_on_exit carries this process as
// its owner; with stop_on_exit off it carries none, and is never swept.
func TestContainersCarryTheirOwnerOnlyWithStopOnExit(t *testing.T) {
	for _, stop := range []bool{true, false} {
		m, h, _ := newEndingManager(stop)
		w, err := m.Ensure(context.Background(), t.TempDir(), "alpha")
		if err != nil {
			t.Fatal(err)
		}
		i, _ := h.find(w.ContainerID)
		o, ok := h.containers[i].Owner()
		switch {
		case stop && (!ok || o != Owner{PID: os.Getpid(), Started: "T0"}):
			t.Errorf("stop_on_exit: owner %+v %v, want this process", o, ok)
		case !stop && ok:
			t.Errorf("stop_on_exit off: the container carries owner %+v", o)
		}
	}
}

// Without a readable start time of its own, the server labels nothing: an
// owner it cannot name would be judged gone by the next sweep.
func TestAnUnreadableStartTimeLabelsNothing(t *testing.T) {
	m, h, p := newEndingManager(true)
	p.unknown = map[int]bool{os.Getpid(): true}
	w, err := m.Ensure(context.Background(), t.TempDir(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Owner(context.Background()); err == nil {
		t.Error("Owner answered without the start time")
	}
	i, _ := h.find(w.ContainerID)
	if o, ok := h.containers[i].Owner(); ok {
		t.Errorf("the container carries owner %+v", o)
	}
}

// Ensure attaches to a container found by name only when it can serve and no
// sweep will remove it under us.
func TestEnsureSortsTheContainerItFinds(t *testing.T) {
	const otherPID = 4242
	cases := []struct {
		name    string
		state   string
		labels  map[string]string
		procs   map[int]string
		unknown bool
		reuse   bool
	}{
		{"exited, no owner", "exited", nil, nil, false, false},
		{"exited, live owner", "exited", owned(otherPID, "S"), map[int]string{otherPID: "S"}, false, false},
		{"running, no owner", "running", nil, nil, false, true},
		{"running, live owner", "running", owned(otherPID, "S"), map[int]string{otherPID: "S"}, false, true},
		{"running, owner gone", "running", owned(otherPID, "S"), nil, false, false},
		{"running, pid reused", "running", owned(otherPID, "S"), map[int]string{otherPID: "LATER"}, false, false},
		{"running, owner unknown", "running", owned(otherPID, "S"), nil, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, h, p := newEndingManager(true)
			for pid, s := range tc.procs {
				p.started[pid] = s
			}
			if tc.unknown {
				p.unknown = map[int]bool{otherPID: true}
			}
			work := t.TempDir()
			old := h.add(containerName(work, "alpha"), tc.state, tc.labels)
			w, err := m.Ensure(context.Background(), work, "alpha")
			if err != nil {
				t.Fatal(err)
			}
			if tc.reuse {
				if w.ContainerID != old || h.ran() != 0 || len(h.removed()) != 0 {
					t.Errorf("got %s, ran %d, removed %v; want %s reused", w.ContainerID, h.ran(), h.removed(), old)
				}
				return
			}
			if w.ContainerID == old || h.ran() != 1 || strings.Join(h.removed(), ",") != old {
				t.Errorf("got %s, ran %d, removed %v; want %s replaced", w.ContainerID, h.ran(), h.removed(), old)
			}
		})
	}
}

// Cleanup removes the containers side by side, not one after another.
func TestCleanupRemovesSideBySide(t *testing.T) {
	const n = 3
	var mu sync.Mutex
	inFlight := 0
	all := make(chan struct{})
	r := &fakeRunner{}
	r.respond = func(args []string) ([]byte, []byte, int, error) {
		switch args[0] {
		case "run":
			return []byte(fmt.Sprintf("c-%d\n", time.Now().UnixNano())), nil, 0, nil
		case "rm":
			mu.Lock()
			inFlight++
			if inFlight == n {
				close(all)
			}
			mu.Unlock()
			select {
			case <-all:
				return nil, nil, 0, nil
			case <-time.After(2 * time.Second):
				return nil, []byte("removed one at a time"), 1, nil
			}
		}
		return nil, nil, 0, nil
	}
	m := NewManager(config.Default(), newFakeClient(r), allowAll)
	m.procs = selfProcs()
	work := t.TempDir()
	for i := range n {
		if _, err := m.Ensure(context.Background(), work, fmt.Sprintf("w%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	count, err := m.Cleanup(context.Background())
	if count != n || err != nil {
		t.Fatalf("Cleanup = %d, %v; want %d removed side by side", count, err, n)
	}
	if len(m.workspaces) != 0 {
		t.Errorf("Cleanup left %d handles", len(m.workspaces))
	}
}

// Cleanup gives up at its bound: the signals are held while it runs, so the
// bound is the way out of a podman that hangs.
func TestCleanupIsBounded(t *testing.T) {
	r := &ctxRunner{ended: map[string]error{}}
	m := NewManager(config.Default(), &PodmanClient{binary: "podman", runner: r}, allowAll)
	m.procs = selfProcs()
	if _, err := m.Ensure(context.Background(), t.TempDir(), "alpha"); err != nil {
		t.Fatal(err)
	}
	m.podman.runner = hangingRM{r}
	m.cleanupTimeout = 100 * time.Millisecond
	start := time.Now()
	if _, err := m.Cleanup(context.Background()); err == nil {
		t.Error("a hanging removal reported no error")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Cleanup took %v past a bound of 100ms", took)
	}
}

// hangingRM answers rm only when its ctx ends.
type hangingRM struct{ *ctxRunner }

func (h hangingRM) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	if args[0] == "rm" {
		<-ctx.Done()
		return nil, nil, -1, ctx.Err()
	}
	return h.ctxRunner.Run(ctx, name, args...)
}

// Sweep removes, by id, exactly the containers whose owner is gone: never one
// without owner labels, nor one whose owner lives or cannot be judged.
func TestSweepRemovesOnlyContainersWhoseOwnerIsGone(t *testing.T) {
	m, h, p := newEndingManager(true)
	p.started[100] = "S100"
	p.started[200] = "LATER" // pid 200 was reused
	p.unknown = map[int]bool{300: true}
	gone := h.add("a", "running", owned(999, "S999"))
	reused := h.add("b", "exited", owned(200, "S200"))
	h.add("c", "running", owned(100, "S100"))                                            // live owner
	h.add("d", "running", owned(os.Getpid(), "T0"))                                      // this server
	h.add("e", "running", nil)                                                           // no owner: v0.10.0 or stop_on_exit off
	h.add("f", "exited", nil)                                                            // no owner, exited
	h.add("g", "running", owned(300, "S300"))                                            // cannot be judged
	h.add("h", "running", map[string]string{labelOwnerPID: "x", labelOwnerStarted: "S"}) // unreadable

	res, err := m.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(h.removed(), ","); got != gone+","+reused {
		t.Errorf("removed %s, want %s,%s", got, gone, reused)
	}
	if res != (SweepResult{Removed: 2, Kept: 6}) {
		t.Errorf("result %+v", res)
	}
}

// An exec that podman fails because the container is gone drops the handle,
// answers an error, and the next Ensure starts a new container.
func TestExecDropsTheHandleOfAContainerThatIsGone(t *testing.T) {
	m, h, _ := newEndingManager(true)
	ctx := context.Background()
	work := t.TempDir()
	w, err := m.Ensure(ctx, work, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, _ = h.Run(ctx, "podman", "rm", "-f", "-t", "0", w.ContainerID) // removed outside this server
	if _, err := m.Exec(ctx, w, []string{"python", "x.py"}, time.Second); err == nil {
		t.Fatal("an exec in a removed container answered a result")
	}
	if _, ok := m.lookup(work, "alpha"); ok {
		t.Fatal("the handle of the removed container is still cached")
	}
	w2, err := m.Ensure(ctx, work, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if w2.ContainerID == w.ContainerID {
		t.Error("Ensure returned the removed container again")
	}
}

// A script that itself exits 125 in a running container is a result.
func TestAScriptExiting125IsAResult(t *testing.T) {
	m, h, _ := newEndingManager(true)
	h.execCode = 125
	ctx := context.Background()
	work := t.TempDir()
	w, err := m.Ensure(ctx, work, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Exec(ctx, w, []string{"python", "x.py"}, time.Second)
	if err != nil || res.ExitCode != 125 {
		t.Fatalf("Exec = %+v, %v; want exit 125 as a result", res, err)
	}
	if _, ok := m.lookup(work, "alpha"); !ok {
		t.Error("the handle of a running container was dropped")
	}
}

// The real process table knows this process and its start time, and knows
// that an ended process is gone.
func TestTheProcessTableKnowsWhoIsAlive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process table on windows: nothing is labelled or swept there")
	}
	var p osProcesses
	ctx := context.Background()
	started, found, err := p.Started(ctx, os.Getpid())
	if err != nil || !found || started == "" {
		t.Fatalf("Started(self) = %q %v %v", started, found, err)
	}
	if alive, known := ownerAlive(ctx, p, Owner{PID: os.Getpid(), Started: started}); !alive || !known {
		t.Errorf("this process is not alive: %v %v", alive, known)
	}
	if alive, _ := ownerAlive(ctx, p, Owner{PID: os.Getpid(), Started: "Thu Jan 1 00:00:00 1970"}); alive {
		t.Error("another start time under this pid was taken for this process")
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if exists, err := p.Exists(cmd.Process.Pid); err != nil || exists {
		t.Errorf("Exists(ended %d) = %v, %v", cmd.Process.Pid, exists, err)
	}
	if _, found, err := p.Started(ctx, cmd.Process.Pid); err != nil || found {
		t.Errorf("Started(ended %d) found %v, %v", cmd.Process.Pid, found, err)
	}
}

func TestNormaliseStarted(t *testing.T) {
	if got := normaliseStarted("Fri Dec  4 09:01:02 2026    \n"); got != "Fri Dec 4 09:01:02 2026" {
		t.Errorf("got %q", got)
	}
}

// One process reads the same start time whatever the reader's time zone:
// servers started from different shells judge each other's containers, and a
// second spelling made a live owner look gone.
func TestTheStartTimeDoesNotDependOnTheTimeZone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process table on windows")
	}
	var p osProcesses
	read := func(tz string) string {
		t.Setenv("TZ", tz)
		s, found, err := p.Started(context.Background(), os.Getpid())
		if err != nil || !found {
			t.Fatalf("TZ=%s: %q %v %v", tz, s, found, err)
		}
		return s
	}
	if a, b := read("UTC"), read("America/New_York"); a != b {
		t.Errorf("one process, two start times: %q (UTC) and %q (New York)", a, b)
	}
}

// ctxProcs fails on an ended ctx, as ps under exec.CommandContext does.
type ctxProcs struct{ fakeProcs }

func (c *ctxProcs) Started(ctx context.Context, pid int) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	return c.fakeProcs.Started(ctx, pid)
}

// Owner is read once for the life of the process, so a first caller whose
// ctx has ended must not leave every later container unlabelled.
func TestOwnerIsNotSpoiledByACancelledFirstCall(t *testing.T) {
	m, _, _ := newEndingManager(true)
	m.procs = &ctxProcs{*selfProcs()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	o, err := m.Owner(ctx)
	if err != nil || o == nil || o.Started != "T0" {
		t.Errorf("Owner(cancelled ctx) = %+v, %v", o, err)
	}
}
