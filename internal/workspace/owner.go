package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Owner is the server process a container ends with (ADR-0015): its PID and
// its start time as ps reports it. The start time tells a live process from
// a later one that was given the same PID.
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

// osProcesses reads the process table: existence through kill(pid, 0), the
// start time through `ps -o lstart=` (macOS and Linux both have it).
type osProcesses struct{}

func (osProcesses) Started(ctx context.Context, pid int) (string, bool, error) {
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C") // one spelling of the date, whoever wrote the label
	out, err := cmd.Output()
	started := normaliseStarted(string(out))
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 && started == "" {
			return "", false, nil // ps -p answers 1 with nothing for a process that is not there
		}
		return "", false, fmt.Errorf("ps -p %d: %w", pid, err)
	}
	if started == "" {
		return "", false, fmt.Errorf("ps -p %d: no start time in the answer", pid)
	}
	return started, true, nil
}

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
