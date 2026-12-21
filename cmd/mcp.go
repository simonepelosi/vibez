package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/ipc"
	"github.com/simone-vibes/vibez/internal/mcp"
	playerpkg "github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/spf13/cobra"
)

var (
	mcpIPC    bool
	mcpSocket string
)

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Run a stdio Model Context Protocol (MCP) server for controlling vibez",
	Long: `Run a Model Context Protocol (MCP) JSON-RPC 2.0 server over stdin/stdout.

External AI agents (Claude Code, Gemini CLI, Codex, OpenCode, Zed, etc.) can
connect to 'vibez mcp' to inspect playback state, search your library/catalog,
browse playlists, queue tracks, and control a running vibez instance.

The running vibez instance must opt in to local control IPC via --mcp-ipc or
"mcp_ipc": true in config.json.`,
	RunE: func(_ *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		client := ipc.NewClient(mcpSocket)
		srv := mcp.NewServer(client)
		if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil && ctx.Err() == nil {
			return err
		}
		return nil
	},
}

func init() {
	mcpCmd.Flags().StringVar(&mcpSocket, "socket", "", "override local IPC socket/pipe path")
	rootCmd.AddCommand(mcpCmd)
}

// startControlIPC starts the opt-in local control IPC server when enabled via
// --mcp-ipc or config.json ("mcp_ipc": true). It returns a cleanup closure and
// a startup status log line (never calling tea.Program.Send synchronously so
// callers starting IPC before prog.Run() cannot deadlock).
func startControlIPC(
	cfg *config.Config,
	prov provider.Provider,
	plyr playerpkg.Player,
	onQueueChanged func([]provider.Track),
) (stop func(), statusLog string) {
	if !mcpIPC && !cfg.MCPIPCEnabled() {
		return func() {}, ""
	}
	handler := &ipc.Handler{
		Player:         plyr,
		Provider:       prov,
		OnQueueChanged: onQueueChanged,
	}
	srv, err := ipc.Start(mcpSocket, handler, nil)
	if err != nil {
		return func() {}, fmt.Sprintf("[mcp-ipc] failed to start control server: %s", provider.Clean(err.Error()))
	}
	return func() {
		_ = srv.Close()
	}, fmt.Sprintf("[mcp-ipc] listening on %s", provider.Clean(srv.Endpoint()))
}
