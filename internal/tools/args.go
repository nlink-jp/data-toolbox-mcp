package tools

import (
	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/data-toolbox-mcp/internal/toolerr"
)

// Arguments are decoded by mcptool before a tool runs (ADR-0014): an
// undeclared name, one in another case or of the wrong type is refused as
// invalid_arguments, and a required one absent or null as missing_argument,
// each naming the argument. What mcptool's "required" cannot see — a present
// but empty value — is refused here, as an argument error naming it.

// firstEmpty refuses the first of the name/value pairs whose value is
// empty, as invalid_arguments naming it; nil when none is. A caller that also
// refuses white space passes the value trimmed (query_data's sql).
func firstEmpty(pairs ...string) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			return emptyArg(pairs[i])
		}
	}
	return nil
}

// emptyArg refuses the argument name for holding nothing.
func emptyArg(name string) error {
	return mcptool.NewError(toolerr.CodeInvalidArguments, name+" must not be empty").With("argument", name)
}
