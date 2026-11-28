package tools

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// A tool's work_dir field is read only as resolveWorkDir's argument. When a
// runtime names the work directory in _meta alone, the field is empty
// (mcptool v0.1.5, ADR-0014): a tool reading it directly would work in the
// wrong place, or nowhere. This walks the syntax trees for any other use.
func TestTheWorkDirFieldIsReadOnlyThroughResolveWorkDir(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	resolved, other := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		allowed := map[ast.Node]bool{}
		// The rule below watches args.WorkDir, so every tool's argument struct
		// is named args: a tool taking it as a or in would slip past.
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Type.Params == nil {
				continue
			}
			for _, p := range fn.Type.Params.List {
				if id, ok := p.Type.(*ast.Ident); ok && strings.HasSuffix(id.Name, "Args") {
					for _, name := range p.Names {
						if name.Name != "args" {
							t.Errorf("%s: %s takes its %s as %q; name it args", fset.Position(name.Pos()), fn.Name.Name, id.Name, name.Name)
						}
					}
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "resolveWorkDir" && len(call.Args) == 2 {
					allowed[call.Args[1]] = true
				}
			}
			return true
		})
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "WorkDir" {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "args" {
				return true // a workspace's own WorkDir, not the argument
			}
			if allowed[sel] {
				resolved++
			} else {
				other++
				t.Errorf("%s: args.WorkDir read outside resolveWorkDir", fset.Position(sel.Pos()))
			}
			return true
		})
	}
	// One per tool that takes work_dir: every tool but describe_runtime.
	if want := len(registeredTools(t)) - 1; resolved != want {
		t.Errorf("args.WorkDir is passed to resolveWorkDir %d times, want %d (one per tool taking work_dir)", resolved, want)
	}
}
