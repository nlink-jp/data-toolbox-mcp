package cmd

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/toolerr"
	"github.com/nlink-jp/data-toolbox-mcp/internal/tools"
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
	cfg := config.Default()
	mgr := workspace.NewManager(cfg, workspace.NewPodmanClient(), tools.WorkspaceCheck)
	build := func(t testing.TB) *mcptool.Server {
		srv, err := newServer(nil, mgr, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(srv.Tools()) == 0 {
			t.Error("the served server registers no tools")
		}
		return srv
	}
	if got := tooltest.Open(t, build).Instructions(); got != tools.Instructions {
		t.Errorf("the served server carries instructions %q, want tools.Instructions", got)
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

	constructedIn := map[string]int{} // enclosing function -> mcptool.New calls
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
						if x, ok := f.X.(*ast.Ident); ok && x.Name == "mcptool" && f.Sel.Name == "New" {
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
		t.Error("newServer does not call mcptool.New; the construction point moved and this test guards nothing")
	}
	for fn, n := range constructedIn {
		if fn != "newServer" {
			t.Errorf("%s calls mcptool.New %d time(s); only newServer may, or that server "+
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
	var te *mcptool.Error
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
