//go:build !linux

package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
)

// Started reads `ps -o lstart=`. macOS keeps a process's start as an
// absolute time, so the answer does not move with the wall clock; but ps
// prints it in the caller's locale and time zone, and two servers started
// from different shells would spell one process two ways — one would take
// the other's live containers for orphans and remove them. Both are fixed
// here: the C locale and UTC.
func (osProcesses) Started(ctx context.Context, pid int) (string, bool, error) {
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC0")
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
