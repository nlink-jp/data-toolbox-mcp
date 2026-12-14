//go:build linux

package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

// Started reads the kernel's own record: field 22 of /proc/<pid>/stat, the
// start in clock ticks since boot, prefixed with the boot's id. procps'
// `ps -o lstart` adds those ticks to a boot time it derives from the current
// wall clock, so its answer moves when the clock is stepped (and by a second
// between two calls) — every live server's owner_started would stop
// matching, and the next start would sweep their containers.
func (osProcesses) Started(_ context.Context, pid int) (string, bool, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	ticks, err := startTicks(string(stat))
	if err != nil {
		return "", false, fmt.Errorf("/proc/%d/stat: %w", pid, err)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(string(boot)) + ":" + ticks, true, nil
}

// startTicks returns field 22 of a /proc/<pid>/stat line. The command name
// (field 2) is in parentheses and may hold spaces and parentheses itself, so
// the fields are counted from the last ')'.
func startTicks(stat string) (string, error) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return "", errors.New("no command name")
	}
	fields := strings.Fields(stat[i+1:]) // fields[0] is field 3
	if len(fields) < 20 {
		return "", errors.New("too few fields")
	}
	return fields[19], nil
}
