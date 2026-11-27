package cmd

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/mcp"
	"github.com/nlink-jp/mcp/client"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/toolerr"
	"github.com/nlink-jp/data-toolbox-mcp/internal/tools"
	"github.com/nlink-jp/data-toolbox-mcp/internal/transport"
	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
)

// The instructions only reach a model if the served server carries them:
// a constant that nothing sets is an instructions field that is never sent.
// This serves what serve builds and opens it with nlink-jp/mcp's client, as a
// client would, reading back what it receives.
func TestServedServerAnswersInitializeWithTheInstructions(t *testing.T) {
	if tools.Instructions == "" {
		t.Fatal("tools.Instructions is empty; there is nothing to wire")
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	cfg := config.Default()
	srv := newServer(transport.NewStdioTransport(inR, outW), nil,
		workspace.NewManager(cfg, workspace.NewPodmanClient(), tools.WorkspaceCheck), cfg)
	if len(srv.Tools()) == 0 {
		t.Error("the served server registers no tools")
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(context.Background()); _ = outW.Close() }()
	conn, err := client.NewLineConn(outR, inW, func() { _ = inW.Close() }, client.LineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cl, err := client.Open(ctx, conn, client.Options{Client: mcp.Implementation{Name: "test", Version: "0"}})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got := cl.Instructions(); got != tools.Instructions {
		t.Errorf("the served server carries instructions %q, want tools.Instructions", got)
	}
	_ = cl.Close()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

// The test above proves newServer is wired; it proves nothing about serve if
// serve stops calling it. So newServer must be the only place in this
// package that constructs a server, and runServe must call it.
func TestServeBuildsItsServerOnlyThroughNewServer(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) == 0 {
		t.Fatal("parsed no packages; the test is watching nothing")
	}

	constructedIn := map[string]int{} // enclosing function -> mcpserver.New calls
	runServeCallsNewServer := false
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					switch f := call.Fun.(type) {
					case *ast.SelectorExpr:
						if x, ok := f.X.(*ast.Ident); ok && x.Name == "mcpserver" && f.Sel.Name == "New" {
							constructedIn[fn.Name.Name]++
						}
					case *ast.Ident:
						if f.Name == "newServer" && fn.Name.Name == "runServe" {
							runServeCallsNewServer = true
						}
					}
					return true
				})
			}
		}
	}

	if constructedIn["newServer"] == 0 {
		t.Error("newServer does not call mcpserver.New; the construction point moved and this test guards nothing")
	}
	for fn, n := range constructedIn {
		if fn != "newServer" {
			t.Errorf("%s calls mcpserver.New %d time(s); only newServer may, or that server "+
				"is served without the initialize instructions", fn, n)
		}
	}
	if !runServeCallsNewServer {
		t.Error("runServe does not call newServer, so what the served binary answers is not what the test above checked")
	}
}

// The server's workspace manager judges the directory a call actually uses:
// work_dir=~/.config with workspace_id=gh would mount ~/.config/gh into the
// container, or delete it.
func TestTheServersWorkspaceManagerJudgesWorkspaceDirectories(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	cfgDir := filepath.Join(home, ".config")
	if err := os.MkdirAll(filepath.Join(cfgDir, "gh"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := newWorkspaceManager(config.Default())
	var te *toolerr.Error
	if _, err := m.PreviewDelete(context.Background(), cfgDir, "gh"); !errors.As(err, &te) || te.Code != toolerr.CodeWorkDirDenied {
		t.Errorf("PreviewDelete(~/.config, gh) = %v, want %s", err, toolerr.CodeWorkDirDenied)
	}
	if err := m.Delete(context.Background(), cfgDir, "gh"); !errors.As(err, &te) || te.Code != toolerr.CodeWorkDirDenied {
		t.Errorf("Delete(~/.config, gh) = %v, want %s", err, toolerr.CodeWorkDirDenied)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "gh")); err != nil {
		t.Errorf("~/.config/gh is gone after a refused delete: %v", err)
	}
}
