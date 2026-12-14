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
	"time"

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

	return holdSignals(func(ctx context.Context) error {
		// The cleanup is deferred inside holdSignals: a client closes stdin
		// and sends SIGTERM a few seconds later, which reaches the process
		// while the cleanup runs, after serve.Run has let go of the signals
		// (ADR-0015).
		defer cleanupWorkspaces(mgr, cfg, logger)
		go sweepLeftovers(ctx, mgr, logger)
		// serve.Run cancels the server's ctx on SIGINT and SIGTERM, and
		// returns nil for EOF and for a signal's cancellation (ADR-0014).
		return serve.Run(ctx, srv, serve.Options{Stdin: serveStdin, Stdout: serveStdout, Logger: logger})
	})
}

// holdSignals runs fn under a ctx that SIGINT or SIGTERM cancels, and keeps
// the two signals caught until fn returns. serve.Run releases its own hold
// once Serve returns — on EOF, before any signal has come — so without this
// the client's SIGTERM that follows its closing stdin ended the process in
// the middle of stop_on_exit's cleanup, and the containers stayed running
// (ADR-0015, after voice-studio-mcp's). A later signal is absorbed; the way
// out of a cleanup that hangs is workspace's cleanupTimeout, or SIGKILL.
func holdSignals(fn func(ctx context.Context) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return fn(ctx)
}

// cleanupWorkspaces removes the containers this server created, when
// stop_on_exit is set, and says so at info: the log is where an operator
// looks when containers are left behind.
func cleanupWorkspaces(mgr *workspace.Manager, cfg *config.Config, logger *slog.Logger) {
	if !cfg.Container.StopOnExit {
		return
	}
	start := time.Now()
	n, err := mgr.Cleanup(context.Background())
	if err != nil {
		logger.Warn("workspace cleanup", "containers", n, "took", time.Since(start).Round(time.Millisecond), "err", err)
		return
	}
	logger.Info("workspace cleanup", "containers", n, "took", time.Since(start).Round(time.Millisecond))
}

// sweepTimeout bounds the start-up sweep.
const sweepTimeout = 2 * time.Minute

// sweepLeftovers removes, in the background, the containers whose owning
// server is gone (workspace.Manager.Sweep): a cleanup that never ran — the
// server was killed — or was cut short. It runs beside the serving, so
// initialize does not wait for podman.
func sweepLeftovers(ctx context.Context, mgr *workspace.Manager, logger *slog.Logger) {
	if owner, err := mgr.Owner(ctx); err != nil {
		logger.Warn("containers will carry no owner labels: a server killed before its cleanup leaves them for good", "err", err)
	} else if owner != nil {
		logger.Info("containers end with this process", "owner_pid", owner.PID)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sweepTimeout)
	defer cancel()
	res, err := mgr.Sweep(sctx)
	if err != nil {
		logger.Warn("sweep of leftover containers", "removed", res.Removed, "kept", res.Kept, "failed", res.Failed, "err", err)
		return
	}
	logger.Info("sweep of leftover containers", "removed", res.Removed, "kept", res.Kept)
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
