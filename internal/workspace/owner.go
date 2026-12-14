package workspace

import (
	"context"
	"strings"
)

// Owner is the server process a container ends with (ADR-0015): its PID and
// its start time as osProcesses.Started spells it. The start time tells a
// live process from a later one that was given the same PID. It must read
// the same for one process from any server: no time zone, no wall clock.
type Owner struct {
	PID     int
	Started string
}

// processTable answers about processes on this machine. It is a seam for
// tests; the server's is osProcesses.
type processTable interface {
	// Exists reports whether a process with pid exists. An error means the
	// answer is unknown.
	Exists(pid int) (bool, error)
	// Started returns the start time of pid, normalised; found is false when
	// there is no such process. An error means the answer is unknown.
	Started(ctx context.Context, pid int) (started string, found bool, err error)
}

// osProcesses reads the process table: existence through kill(pid, 0)
// (owner_unix.go), the start time per OS (owner_linux.go, owner_other.go).
type osProcesses struct{}

// normaliseStarted folds the padding ps puts in its date ("Dec  4", trailing
// blanks) to single spaces.
func normaliseStarted(s string) string { return strings.Join(strings.Fields(s), " ") }

// ownerAlive reports whether o is still running. known is false when the
// process table could not answer; a caller must then leave the container
// alone. A PID that is there under another start time was reused: the owner
// is gone.
func ownerAlive(ctx context.Context, procs processTable, o Owner) (alive, known bool) {
	exists, err := procs.Exists(o.PID)
	if err != nil {
		return false, false
	}
	if !exists {
		return false, true
	}
	started, found, err := procs.Started(ctx, o.PID)
	if err != nil {
		return false, false
	}
	if !found {
		return false, true // it ended between the two questions
	}
	return started == o.Started, true
}
