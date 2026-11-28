// Package toolerr holds the stable codes of this server's tool errors. The
// error type itself is nlink-jp/mcptool's (mcptool.NewError, Errorf,
// WithDetails; organization ADR-031, ADR-0014): this package is the list of
// codes only, which stays with each server.
package toolerr

import "github.com/nlink-jp/mcptool"

// Stable error codes used across the tool implementations. Adding a new code
// is a no-op for older clients (they fall back to inspecting Message), but
// renaming an existing code is a breaking change.
const (
	CodeInvalidArguments   = mcptool.CodeInvalidArguments // mcptool's own, also answered by a tool's own argument checks
	CodeMissingArgument    = mcptool.CodeMissingArgument
	CodeInvalidWorkspaceID = "invalid_workspace_id"
	CodeInvalidTableName   = "invalid_table_name"
	CodePathNotAllowed     = "path_not_allowed"

	// Work directory, per organization ADR-021. Split out of path_not_allowed
	// so a caller can tell "you did not pass one" from "it is not there" from
	// "this server refuses to write there".
	CodeWorkDirRequired     = "work_dir_required"
	CodeWorkDirInvalid      = "work_dir_invalid"
	CodeWorkDirNotFound     = "work_dir_not_found"
	CodeWorkDirNotWritable  = "work_dir_not_writable"
	CodeWorkDirDenied       = "work_dir_denied"
	CodeUnsupportedLanguage = "unsupported_language"
	CodeWorkspaceFailed     = "workspace_failed"
	CodeContainerFailed     = "container_failed"
	CodeScriptOutputParse   = "script_output_parse"
	CodeScriptFailed        = "script_failed"
)
