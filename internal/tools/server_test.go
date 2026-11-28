package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/mcp/client"
	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"
	"github.com/nlink-jp/mcptool/workdir"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/toolerr"
	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
)

// newTestServer builds the server with every tool registered, as serve does
// (cmd's newServer adds only the name, version and instructions).
func newTestServer(t testing.TB) *mcptool.Server {
	t.Helper()
	ms, err := mcptool.New(mcptool.Info{Name: "data-toolbox-mcp", Version: "test", Instructions: Instructions}, mcptool.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	if err := Register(ms, workspace.NewManager(cfg, workspace.NewPodmanClient(), WorkspaceCheck), cfg); err != nil {
		t.Fatal(err)
	}
	return ms
}

// toolErr runs one call that must fail before any work, and returns its
// structured error.
func toolErr(t *testing.T, cl *client.Client, tool, args string) *mcptool.Error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := cl.CallTool(ctx, tool, json.RawMessage(args), nil)
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	e, ok := tooltest.ToolError(res)
	if !ok {
		t.Fatalf("%s %s: not a structured tool error: %+v", tool, args, res)
	}
	return e
}

// ADR-030 §7: the server against the three probe clients.
func TestAgainstTheProbeClients(t *testing.T) {
	tooltest.ProbeMatrix(t, newTestServer)
}

// pathTools are the tools whose answers hold host paths: host_work_dir
// (execute_code, describe_workspace, list_workspaces) and host_paths
// (delete_workspace).
var pathTools = []string{"execute_code", "describe_workspace", "list_workspaces", "delete_workspace"}

// ADR-021 §10: every tool that returns a path requires work_dir, and no
// schema or description holds a retired spelling. (Closed schemas, naming
// exactly their argument structs, are checked when the tools are registered.)
func TestTheSchemaContract(t *testing.T) {
	tooltest.SchemaContract(t, newTestServer(t), tooltest.Contract{PathTools: pathTools})
}

// Every argument is decoded strictly, before any work and before the work
// directory is looked at: an undeclared name, one in another case, a wrong
// type or a required one left out is refused, naming the argument. Codes are
// compared whole (ADR-0014).
func TestArgumentsAreRefusedByNameBeforeAnyWork(t *testing.T) {
	cl := tooltest.Open(t, newTestServer)
	wd := t.TempDir()
	for _, c := range []struct {
		tool, args, code, arg string
	}{
		{"query_data", `{"work_dir":"` + wd + `","workspace_id":"w","sql":"select 1","limit":5}`, mcptool.CodeInvalidArguments, "limit"},
		{"query_data", `{"work_dir":"` + wd + `","Workspace_ID":"w","sql":"select 1"}`, mcptool.CodeInvalidArguments, "Workspace_ID"},
		{"query_data", `{"work_dir":"` + wd + `","workspace_id":7,"sql":"select 1"}`, mcptool.CodeInvalidArguments, "workspace_id"},
		{"query_data", `{"work_dir":"` + wd + `","sql":"select 1"}`, mcptool.CodeMissingArgument, "workspace_id"},
		{"load_data", `{"work_dir":"` + wd + `","workspace_id":"w","file_path":"/x.csv"}`, mcptool.CodeMissingArgument, "table_name"},
		{"attach_files", `{"work_dir":"` + wd + `","workspace_id":"w","paths":"a.png"}`, mcptool.CodeInvalidArguments, "paths"},
		{"describe_runtime", `{"verbose":true}`, mcptool.CodeInvalidArguments, "verbose"},
		{"list_workspaces", `{"work_dir":"` + wd + `","all":true}`, mcptool.CodeInvalidArguments, "all"},
	} {
		e := toolErr(t, cl, c.tool, c.args)
		if e.Code != c.code || e.Details["argument"] != c.arg {
			t.Errorf("%s %s: %s %v (%s), want %s naming %q", c.tool, c.args, e.Code, e.Details, e.Message, c.code, c.arg)
		}
	}
}

// A present but empty value is an argument error naming the argument, for
// every tool that checks one (ADR-0014): not missing_argument, which is for
// an argument absent or null.
func TestEmptyValuesAreRefusedByName(t *testing.T) {
	cl := tooltest.Open(t, newTestServer)
	wd := t.TempDir()
	w := `"work_dir":"` + wd + `"`
	for _, c := range []struct{ tool, args, arg string }{
		{"load_data", `{` + w + `,"workspace_id":"","file_path":"/x.csv","table_name":"t"}`, "workspace_id"},
		{"load_data", `{` + w + `,"workspace_id":"w","file_path":"","table_name":"t"}`, "file_path"},
		{"load_data", `{` + w + `,"workspace_id":"w","file_path":"/x.csv","table_name":""}`, "table_name"},
		{"load_from_work", `{` + w + `,"workspace_id":"w","file_path":"","table_name":"t"}`, "file_path"},
		{"load_from_work", `{` + w + `,"workspace_id":"w","file_path":"x.csv","table_name":""}`, "table_name"},
		{"query_data", `{` + w + `,"workspace_id":"","sql":"select 1"}`, "workspace_id"},
		{"query_data", `{` + w + `,"workspace_id":"w","sql":"  "}`, "sql"},
		{"execute_code", `{` + w + `,"workspace_id":"w","language":"python","code":""}`, "code"},
		{"describe_workspace", `{` + w + `,"workspace_id":""}`, "workspace_id"},
		{"delete_workspace", `{` + w + `,"workspace_id":""}`, "workspace_id"},
		{"attach_files", `{` + w + `,"workspace_id":"","paths":["a"]}`, "workspace_id"},
		{"attach_files", `{` + w + `,"workspace_id":"w","paths":[]}`, "paths"},
	} {
		e := toolErr(t, cl, c.tool, c.args)
		if e.Code != mcptool.CodeInvalidArguments || e.Details["argument"] != c.arg {
			t.Errorf("%s %s: %s %v (%s), want %s naming %q", c.tool, c.args, e.Code, e.Details, e.Message, mcptool.CodeInvalidArguments, c.arg)
		}
	}
}

// Absent, null and empty arguments all mean "none" to a tool that takes none.
func TestNoArgumentsInEverySpelling(t *testing.T) {
	cl := tooltest.Open(t, newTestServer)
	for _, args := range []string{"", "null", "{}"} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var a any
		if args != "" {
			a = json.RawMessage(args)
		}
		res, err := cl.CallTool(ctx, "describe_runtime", a, nil)
		cancel()
		if err != nil || res.IsError {
			t.Errorf("arguments %q: %v %+v", args, err, res)
		}
	}
}

// ADR-021 §2: a runtime names the work directory in _meta and the model may
// leave the argument out, though the schema requires it (§3). The call runs
// in that directory; with neither, it is missing_argument (mcptool v0.1.4).
func TestAWorkDirInMetaAloneIsUsed(t *testing.T) {
	cl := tooltest.Open(t, newTestServer)
	wd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wd, "wsA", "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := cl.CallTool(ctx, "list_workspaces", json.RawMessage(`{}`), map[string]any{workdir.MetaKey: wd})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := tooltest.ToolError(res); ok {
		t.Fatalf("a work_dir given in _meta alone was refused: %+v", e)
	}
	if e := toolErr(t, cl, "list_workspaces", `{}`); e.Code != mcptool.CodeMissingArgument || e.Details["argument"] != "work_dir" {
		t.Errorf("no work_dir at all: %+v", e)
	}
}

// work_dir_required carries this server's sentence: why the directory must be
// one the caller can read back.
func TestWorkDirRequiredSaysWhy(t *testing.T) {
	_, err := resolveWorkDir(context.Background(), "")
	var e *mcptool.Error
	if !errors.As(err, &e) || e.Code != toolerr.CodeWorkDirRequired || !strings.Contains(e.Message, requiredHint) {
		t.Errorf("err = %v, want %s carrying %q", err, toolerr.CodeWorkDirRequired, requiredHint)
	}
}
