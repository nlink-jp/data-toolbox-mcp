//go:build windows

package workspace

import "errors"

// Exists cannot answer on Windows, so no owner is ever judged gone there:
// containers carry no owner labels (Started fails too, with no ps) and the
// sweep keeps everything (ADR-0015).
func (osProcesses) Exists(int) (bool, error) {
	return false, errors.New("process lookup is not supported on windows")
}
