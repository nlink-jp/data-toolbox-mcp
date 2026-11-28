package cmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/nlink-jp/mcptool/serve"
)

// SIGINT and SIGTERM end the server through its ctx, even while stdin is
// open (server-migration §2), and both are the ones registered (mcptool's
// serve.Run, ADR-0014); the workspace cleanup then runs.
func TestASignalEndsTheServer(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func(p string) { configPath = p }(configPath)
	configPath = cfgFile
	defer func(orig func(context.Context, ...os.Signal) (context.Context, context.CancelFunc)) {
		serve.NotifyContext = orig
	}(serve.NotifyContext)
	var registered []os.Signal
	serve.NotifyContext = func(parent context.Context, sigs ...os.Signal) (context.Context, context.CancelFunc) {
		registered = sigs
		ctx, cancel := context.WithCancel(parent)
		go func() { time.Sleep(100 * time.Millisecond); cancel() }() // the signal arrives
		return ctx, cancel
	}
	inR, inW := io.Pipe()
	defer func() { _ = inW.Close() }()
	defer func(in io.Reader, out io.Writer) { serveStdin, serveStdout = in, out }(serveStdin, serveStdout)
	serveStdin, serveStdout = inR, io.Discard
	done := make(chan error, 1)
	go func() { done <- runServe(nil, nil) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runServe: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not end on the signal")
	}
	for _, want := range []os.Signal{syscall.SIGINT, syscall.SIGTERM} {
		if !slices.Contains(registered, want) {
			t.Errorf("%v is not among the signals that end the server: %v", want, registered)
		}
	}
}
