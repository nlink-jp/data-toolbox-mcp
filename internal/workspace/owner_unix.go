//go:build unix

package workspace

import (
	"errors"
	"syscall"
)

// Exists asks kill(pid, 0), which the OS answers for any process: ESRCH
// means there is none, EPERM that there is one owned by another user.
func (osProcesses) Exists(pid int) (bool, error) {
	err := syscall.Kill(pid, 0)
	switch {
	case err == nil, errors.Is(err, syscall.EPERM):
		return true, nil
	case errors.Is(err, syscall.ESRCH):
		return false, nil
	default:
		return false, err
	}
}
