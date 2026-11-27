package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/mcpserver"
	"github.com/nlink-jp/data-toolbox-mcp/internal/toolerr"
	"github.com/nlink-jp/data-toolbox-mcp/internal/transport"
	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
)

// Organization ADR-021 §4: an argument a tool does not declare is refused by
// name — the schemas' additionalProperties:false only tells a client what is
// allowed, and a client that does not check sends the typo anyway. Every
// registered tool, including those that take no argument; and a declared name
// spelt in another case is not the declared one.
func TestEveryToolRefusesAnUndeclaredArgumentByName(t *testing.T) {
	srv := mcpserver.New("data-toolbox-mcp", "test",
		transport.NewStdioTransport(strings.NewReader(""), io.Discard), nil)
	cfg := config.Default()
	Register(srv, workspace.NewManager(cfg, workspace.NewPodmanClient(), WorkspaceCheck), cfg)
	tools := srv.Tools()
	if len(tools) == 0 {
		t.Fatal("no tools are registered")
	}
	cases := []struct{ args, name string }{
		{`{"no_such_argument":1}`, "no_such_argument"},
		{`{"Workspace_ID":"x"}`, "Workspace_ID"},
	}
	for _, tool := range tools {
		for _, c := range cases {
			_, err := srv.Call(context.Background(), tool.Name, json.RawMessage(c.args))
			var te *toolerr.Error
			if !errors.As(err, &te) || te.Code != toolerr.CodeInvalidArguments {
				t.Errorf("%s %s: err = %v, want invalid_arguments", tool.Name, c.args, err)
				continue
			}
			if !strings.Contains(te.Message, `"`+c.name+`"`) {
				t.Errorf("%s: the message does not name %q: %s", tool.Name, c.name, te.Message)
			}
		}
	}
}

// argNames follows what the decode target declares: an explicit json name
// exactly; a field with no name (or ",omitempty") in any case, as
// encoding/json reads it; an embedded struct's fields; a map, anything.
func TestArgNamesFollowsTheTarget(t *testing.T) {
	type inner struct {
		Shared string `json:"shared"`
	}
	type target struct {
		inner
		Named   string `json:"named"`
		Untag   string
		Omit    string `json:",omitempty"`
		Skipped string `json:"-"`
	}
	ok := argNames(&target{})
	for name, want := range map[string]bool{
		"named": true, "Named": false, "shared": true,
		"untag": true, "Untag": true, "omit": true, "OMIT": true,
		"Skipped": false, "-": false, "other": false,
	} {
		if got := ok(name); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
	if !argNames(&map[string]any{})("anything") {
		t.Error("a map target must not refuse names")
	}
}

// Organization ADR-021 §10: every tool's input schema is closed at its top
// level, so a client that validates refuses a mistyped argument before
// sending it. Read from what tools/list carries, every registered tool.
func TestEveryToolSchemaIsClosed(t *testing.T) {
	srv := mcpserver.New("data-toolbox-mcp", "test",
		transport.NewStdioTransport(strings.NewReader(""), io.Discard), nil)
	cfg := config.Default()
	Register(srv, workspace.NewManager(cfg, workspace.NewPodmanClient(), WorkspaceCheck), cfg)
	tools := srv.Tools()
	if len(tools) == 0 {
		t.Fatal("no tools are registered")
	}
	for _, tool := range tools {
		var schema struct {
			Type                 string `json:"type"`
			AdditionalProperties *bool  `json:"additionalProperties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Errorf("%s: schema is not JSON: %v", tool.Name, err)
			continue
		}
		if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
			t.Errorf("%s: schema is not a closed object (type %q, additionalProperties %v)", tool.Name, schema.Type, schema.AdditionalProperties)
		}
	}
}
