package tools

import (
	"context"
	"strings"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/toolerr"
	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
)

type executeCodeArgs struct {
	WorkDir     string `json:"work_dir"`
	WorkspaceID string `json:"workspace_id"`
	Language    string `json:"language"`
	Code        string `json:"code"`
}

// ExecuteCodeResult is the structured return of execute_code.
//
// HostWorkDir was added in v0.2.1 (ADR-0006 amendment) so the LLM can tell
// the user where artifacts written to /work/<name> actually land on the host.
type ExecuteCodeResult struct {
	Stdout      string `json:"stdout"`
	Stderr      string `json:"stderr"`
	ExitCode    int    `json:"exit_code"`
	HostWorkDir string `json:"host_work_dir"`
}

// ExecuteCode implements the execute_code MCP tool.
// Only language="python" is accepted (ADR-0003).
func ExecuteCode(ctx context.Context, mgr *workspace.Manager, cfg *config.Config, args executeCodeArgs) (any, error) {
	if err := firstEmpty("workspace_id", args.WorkspaceID, "code", args.Code); err != nil {
		return nil, err
	}
	if args.Language != "python" {
		return nil, mcptool.Errorf(toolerr.CodeUnsupportedLanguage,
			"unsupported_language: %q (only \"python\" is supported in Phase 1)", args.Language).
			WithDetails(map[string]any{"requested": args.Language, "supported": []string{"python"}})
	}

	workDir, err := resolveWorkDir(ctx, args.WorkDir)
	if err != nil {
		return nil, err
	}

	w, err := mgr.Ensure(ctx, workDir, args.WorkspaceID)
	if err != nil {
		return nil, wrapWorkspaceErr(err)
	}

	name := "exec-" + randomHex() + ".py"
	if err := writeInWork(w.WorkDir, w.ID, "_code", name, strings.NewReader(args.Code)); err != nil {
		return nil, mcptool.Errorf(toolerr.CodeWorkspaceFailed, "write code: %v", err)
	}

	timeoutSec := cfg.Container.Limits.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	res, err := mgr.Exec(ctx, w, []string{"python", "/work/_code/" + name}, time.Duration(timeoutSec)*time.Second)
	if err != nil {
		return nil, mcptool.Errorf(toolerr.CodeContainerFailed, "podman exec: %v", err)
	}
	return ExecuteCodeResult{
		Stdout:      string(res.Stdout),
		Stderr:      string(res.Stderr),
		ExitCode:    res.ExitCode,
		HostWorkDir: w.HostWorkDir,
	}, nil
}
