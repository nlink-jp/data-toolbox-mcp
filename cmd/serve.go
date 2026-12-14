package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/serve"
	"github.com/spf13/cobra"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/logging"
	"github.com/nlink-jp/data-toolbox-mcp/internal/tools"
	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
)

// configPath is bound to a persistent flag on rootCmd so both
// `data-toolbox-mcp serve --config=…` and the bare `data-toolbox-mcp --config=…`
// pick it up.
var configPath string

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start the MCP stdio server",
	Long:  "Read JSON-RPC messages from stdin and serve MCP tool calls. This is the default when no subcommand is given.",
	RunE:  runServe,
}

// serveStdin and serveStdout are the process's streams; tests stand in for
// them, and for the signal through mcptool's serve.NotifyContext.
var (
	serveStdin  io.Reader = os.Stdin
	serveStdout io.Writer = os.Stdout
)

func runServe(cmd *cobra.Command, args []string) error {
	cfg, err := resolveConfig(configPath)
	if err != nil {
		return err
	}

	logger, logFile, err := logging.Setup(cfg.Server.LogLevel, cfg.Server.LogFile)
	if err != nil {
		return err
	}
	if logFile != nil {
		defer logFile.Close()
	}

	mgr := newWorkspaceManager(cfg)
	srv, err := newServer(logger, mgr, cfg)
	if err != nil {
		return err
	}

	defer func() {
		if cfg.Container.StopOnExit {
			// Best-effort cleanup; we don't fail shutdown on Podman errors.
			_ = mgr.Cleanup(context.Background())
		}
	}()

	// serve.Run cancels the server's ctx on SIGINT and SIGTERM, and returns nil
	// for EOF and for a signal's cancellation (ADR-0014).
	return serve.Run(context.Background(), srv, serve.Options{Stdin: serveStdin, Stdout: serveStdout, Logger: logger})
}

// newServer builds the MCP server that serve runs: the initialize-time
// instructions and every tool. It is the only place in this package that
// constructs one, so a test that drives it sees what the binary answers.
//
// mcptool's defaults hold what this server asks for: one call at a time (the
// workspace manager and the job state assume it) and calls sent side by side
// waiting in a queue of 256. A nil logger logs warnings to stderr.
func newServer(logger *slog.Logger, mgr *workspace.Manager, cfg *config.Config) (*mcptool.Server, error) {
	srv, err := mcptool.New(mcptool.Info{Name: "data-toolbox-mcp", Version: Version, Instructions: tools.Instructions},
		mcptool.Options{Logger: logger})
	if err != nil {
		return nil, err
	}
	if err := tools.Register(srv, mgr, cfg); err != nil {
		return nil, err
	}
	return srv, nil
}

// resolveConfig loads explicit path if given, otherwise searches standard
// locations. Returns config.Default() when no file is found.
func resolveConfig(explicit string) (*config.Config, error) {
	if explicit != "" {
		return config.Load(explicit)
	}
	for _, c := range config.SearchPaths() {
		if _, err := os.Stat(c); err == nil {
			return config.Load(c)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("stat %s: %w", c, err)
		}
	}
	return config.Default(), nil
}

func init() {
	rootCmd.AddCommand(serveCmd)
}

// newWorkspaceManager is the one place the server builds its workspace
// manager, with the check that judges every <work_dir>/<workspace_id> — a
// function so a test holds the wiring rather than a copy of it.
func newWorkspaceManager(cfg *config.Config) *workspace.Manager {
	return workspace.NewManager(cfg, newPodmanClient(), tools.WorkspaceCheck)
}

// newPodmanClient is the server's podman. Tests point it at a binary that
// does not exist, so that no unit test creates or removes a container
// (ADR-0015).
var newPodmanClient = workspace.NewPodmanClient
