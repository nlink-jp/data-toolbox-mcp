package tools

import (
	"context"
	"errors"
	"testing"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/toolerr"
)

// loadFromWorkInput is a small fixture helper.
type loadFromWorkInput struct {
	wsID  string
	path  string
	table string
}

func (a loadFromWorkInput) args() loadFromWorkArgs {
	return loadFromWorkArgs{WorkspaceID: a.wsID, FilePath: a.path, TableName: a.table}
}

func TestLoadFromWork_RejectsNonWorkPath(t *testing.T) {
	cfg := config.Default()

	cases := []struct {
		name     string
		filePath string
	}{
		{"absolute host path", "/etc/passwd"},
		{"relative path", "data.csv"},
		{"absolute outside work", "/tmp/foo.csv"},
		{"work without slash", "/work"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadFromWork(context.Background(), nil, cfg, loadFromWorkInput{
				wsID: "wsA", path: c.filePath, table: "t",
			}.args())
			if err == nil {
				t.Fatalf("expected error for %q", c.filePath)
			}
			var te *mcptool.Error
			if !errors.As(err, &te) {
				t.Fatalf("expected *mcptool.Error, got %T: %v", err, err)
			}
			if te.Code != toolerr.CodeInvalidArguments {
				t.Errorf("got code %q, want %q", te.Code, toolerr.CodeInvalidArguments)
			}
		})
	}
}

// TestLoadFromWork_RejectsBadArgs validates empty-argument and table-name
// handling at the same boundary as load_data. (An argument left out of a call
// is mcptool's missing_argument before the tool runs; see server_test.go.)
func TestLoadFromWork_RejectsBadArgs(t *testing.T) {
	cfg := config.Default()

	cases := []struct {
		name  string
		input loadFromWorkArgs
		code  string
		arg   string
	}{
		{"empty workspace_id", loadFromWorkArgs{FilePath: "/work/x.csv", TableName: "t"}, toolerr.CodeInvalidArguments, "workspace_id"},
		{"empty file_path", loadFromWorkArgs{WorkspaceID: "wsA", TableName: "t"}, toolerr.CodeInvalidArguments, "file_path"},
		{"empty table_name", loadFromWorkArgs{WorkspaceID: "wsA", FilePath: "/work/x.csv"}, toolerr.CodeInvalidArguments, "table_name"},
		{"invalid table_name", loadFromWorkArgs{WorkspaceID: "wsA", FilePath: "/work/x.csv", TableName: "1bad"}, toolerr.CodeInvalidTableName, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadFromWork(context.Background(), nil, cfg, c.input)
			if err == nil {
				t.Fatalf("expected error")
			}
			var te *mcptool.Error
			if !errors.As(err, &te) {
				t.Fatalf("expected *mcptool.Error, got %T: %v", err, err)
			}
			if te.Code != c.code {
				t.Errorf("got code %q, want %q (err=%v)", te.Code, c.code, err)
			}
			if got, _ := te.Details["argument"].(string); got != c.arg {
				t.Errorf("details.argument = %q, want %q", got, c.arg)
			}
		})
	}
}
