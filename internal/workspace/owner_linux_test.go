//go:build linux

package workspace

import (
	"strings"
	"testing"
)

// Field 22 is counted from the last ')': a command name may hold spaces and
// parentheses.
func TestStartTicksSkipsTheCommandName(t *testing.T) {
	rest := []string{"S"}
	for i := 4; i <= 25; i++ {
		rest = append(rest, "f"+strings.Repeat("x", i%3)+string(rune('a'+i-4)))
	}
	rest[19] = "987654"
	line := "4242 (evil) 1 2 3 (x) " + strings.Join(rest, " ") + "\n"
	got, err := startTicks(line)
	if err != nil || got != "987654" {
		t.Errorf("startTicks = %q, %v", got, err)
	}
	if _, err := startTicks("4242 (short) S 1"); err == nil {
		t.Error("a short line gave a start time")
	}
}
