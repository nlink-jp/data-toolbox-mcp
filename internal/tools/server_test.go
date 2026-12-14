package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	if err := Register(ms, workspace.NewManager(cfg, workspace.NewPodmanClientAt(missingPodman(t)), WorkspaceCheck), cfg); err != nil {
		t.Fatal(err)
	}
	return ms
}

// missingPodman is a podman binary that does not exist: a unit test never
// creates a container (ADR-0015). A call that reaches podman fails the same
// way on every path.
func missingPodman(t testing.TB) string {
	return filepath.Join(t.TempDir(), "no-podman-in-unit-tests")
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
		{"execute_code", `{` + w + `,"workspace_id":"","language":"python","code":"print(1)"}`, "workspace_id"},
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
// in that directory; with neither, it is §4's work_dir_required (mcptool
// v0.1.5).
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
	if e := toolErr(t, cl, "list_workspaces", `{}`); e.Code != toolerr.CodeWorkDirRequired {
		t.Errorf("no work_dir at all: %+v, want %s", e, toolerr.CodeWorkDirRequired)
	}
}

// work_dir_required carries this server's sentence, word for word as before
// the migration: why the directory must be one the caller can read back.
func TestWorkDirRequiredSaysWhy(t *testing.T) {
	_, err := resolveWorkDir(context.Background(), "")
	want := "work_dir is required: pass the absolute path of a directory you can read back " +
		"(your session or working directory). Results come back as paths, and a path you cannot open is worth nothing."
	var e *mcptool.Error
	if !errors.As(err, &e) || e.Code != toolerr.CodeWorkDirRequired || e.Message != want {
		t.Errorf("err = %v\nwant %s: %s", err, toolerr.CodeWorkDirRequired, want)
	}
}

// Every tool that takes work_dir answers work_dir_required when neither the
// argument nor _meta names one: each resolves it, none reads the field.
func TestEveryToolAnswersWorkDirRequired(t *testing.T) {
	cl := tooltest.Open(t, newTestServer)
	csv := filepath.Join(t.TempDir(), "x.csv") // load_data reads its file before the work directory
	if err := os.WriteFile(csv, []byte("a\n1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for tool, args := range map[string]string{
		"load_data":          `{"workspace_id":"w","file_path":"` + csv + `","table_name":"t"}`,
		"query_data":         `{"workspace_id":"w","sql":"select 1"}`,
		"execute_code":       `{"workspace_id":"w","language":"python","code":"print(1)"}`,
		"list_workspaces":    `{}`,
		"delete_workspace":   `{"workspace_id":"w"}`,
		"attach_files":       `{"workspace_id":"w","paths":["a.png"]}`,
		"load_from_work":     `{"workspace_id":"w","file_path":"/work/x.csv","table_name":"t"}`,
		"describe_workspace": `{"workspace_id":"w"}`,
	} {
		if e := toolErr(t, cl, tool, args); e.Code != toolerr.CodeWorkDirRequired {
			t.Errorf("%s: %s %s, want %s", tool, e.Code, e.Message, toolerr.CodeWorkDirRequired)
		}
	}
}

// A work directory named in _meta is used exactly as one passed as the
// argument, for the tools that answer without a container.
func TestMetaAndArgumentGiveTheSameAnswer(t *testing.T) {
	cl := tooltest.Open(t, newTestServer)
	wd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wd, "wsA", "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd, "wsA", "work", "a.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	answer := func(tool, args string, meta map[string]any) string {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res, err := cl.CallTool(ctx, tool, json.RawMessage(args), meta)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(res)
		return string(b)
	}
	w := `"work_dir":"` + wd + `"`
	for tool, rest := range map[string]string{
		"list_workspaces":    ``,
		"describe_workspace": `"workspace_id":"nope"`,
		"delete_workspace":   `"workspace_id":"nope","dry_run":true`,
		"attach_files":       `"workspace_id":"wsA","paths":["a.txt"]`,
	} {
		withArg, withMeta := "{"+w, "{"+rest+"}"
		if rest != "" {
			withArg += "," + rest
		}
		withArg += "}"
		a := answer(tool, withArg, nil)
		m := answer(tool, withMeta, map[string]any{workdir.MetaKey: wd})
		if a != m {
			t.Errorf("%s:\nargument: %.300s\n_meta:    %.300s", tool, a, m)
		}
	}
}
