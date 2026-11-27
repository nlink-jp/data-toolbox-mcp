package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/nlink-jp/data-toolbox-mcp/internal/config"
	"github.com/nlink-jp/data-toolbox-mcp/internal/logging"
	"github.com/nlink-jp/data-toolbox-mcp/internal/mcpserver"
	"github.com/nlink-jp/data-toolbox-mcp/internal/tools"
	"github.com/nlink-jp/data-toolbox-mcp/internal/transport"
	"github.com/nlink-jp/data-toolbox-mcp/internal/workspace"
	"github.com/spf13/cobra"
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

// notifyContext is signal.NotifyContext, and serveStdin and serveStdout the
// process's streams; tests stand in for them.
var (
	notifyContext           = signal.NotifyContext
	serveStdin    io.Reader = os.Stdin
	serveStdout   io.Writer = os.Stdout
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
	srv := newServer(transport.NewStdioTransport(serveStdin, serveStdout), logger, mgr, cfg)

	ctx, cancel := notifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	defer func() {
		if cfg.Container.StopOnExit {
			// Best-effort cleanup; we don't fail shutdown on Podman errors.
			_ = mgr.Cleanup(context.Background())
		}
	}()

	// Serve returns nil for EOF and for a signal's cancellation.
	return srv.Serve(ctx)
}

// newServer builds the MCP server that serve runs: the initialize-time
// instructions and every tool. It is the only place in this package that
// constructs one, so a test that drives it sees what the binary answers.
func newServer(tr *transport.StdioTransport, logger *slog.Logger, mgr *workspace.Manager, cfg *config.Config) *mcpserver.Server {
	srv := mcpserver.New("data-toolbox-mcp", Version, tr, logger)
	srv.SetInstructions(tools.Instructions)
	tools.Register(srv, mgr, cfg)
	return srv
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
	return workspace.NewManager(cfg, workspace.NewPodmanClient(), tools.WorkspaceCheck)
}
