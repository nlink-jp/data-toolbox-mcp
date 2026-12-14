//go:build unix

// The hold is tested by sending this process real signals, which Windows
// cannot. serve.go is one file for every OS, so its wiring is held here too.

package cmd

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// A client closes stdin and sends SIGTERM a few seconds later. serve.Run has
// let go of the signals by then (EOF), so the SIGTERM must land in
// holdSignals' hold, not end the process while stop_on_exit's cleanup runs
// (ADR-0015). A signal that escaped the hold would kill the test binary,
// which go test reports as a failure.
func TestTheSignalsAreHeldUntilTheCleanupIsDone(t *testing.T) {
	cleaned := false
	err := holdSignals(func(ctx context.Context) error {
		// serve.Run's own hold, released when Serve returns on EOF.
		_, release := signal.NotifyContext(ctx, syscall.SIGTERM)
		release()
		// The cleanup: the client's SIGTERM arrives in the middle of it.
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("the SIGTERM did not reach the hold")
		}
		time.Sleep(100 * time.Millisecond) // a second one, too
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		cleaned = true
		return nil
	})
	if err != nil || !cleaned {
		t.Errorf("holdSignals = %v, cleaned %v", err, cleaned)
	}
}

// runServe defers the cleanup and starts the sweep inside holdSignals, and
// nowhere else: moved out, the client's SIGTERM would end the process in the
// middle of the cleanup again. A test of holdSignals alone passes with the
// defer moved, so the wiring is held here, on the syntax tree.
func TestTheCleanupRunsWithinTheSignalHold(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "serve.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var fn *ast.FuncDecl
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == "runServe" {
			fn = f
		}
	}
	if fn == nil {
		t.Fatal("no runServe in serve.go")
	}
	inside := map[string]int{}
	total := map[string]int{}
	count := func(n ast.Node, into map[string]int) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.DeferStmt:
				if id, ok := s.Call.Fun.(*ast.Ident); ok && id.Name == "cleanupWorkspaces" {
					into["defer cleanupWorkspaces"]++
				}
			case *ast.GoStmt:
				if id, ok := s.Call.Fun.(*ast.Ident); ok && id.Name == "sweepLeftovers" {
					into["go sweepLeftovers"]++
				}
			case *ast.CallExpr:
				if sel, ok := s.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Run" {
					if x, ok := sel.X.(*ast.Ident); ok && x.Name == "serve" {
						into["serve.Run"]++
					}
				}
			}
			return true
		})
	}
	count(fn.Body, total)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "holdSignals" && len(call.Args) == 1 {
			if lit, ok := call.Args[0].(*ast.FuncLit); ok {
				count(lit.Body, inside)
			}
			return false
		}
		return true
	})
	for _, k := range []string{"defer cleanupWorkspaces", "go sweepLeftovers", "serve.Run"} {
		if inside[k] != 1 || total[k] != 1 {
			t.Errorf("%s: %d inside holdSignals, %d in runServe; want 1 and 1", k, inside[k], total[k])
		}
	}
}
