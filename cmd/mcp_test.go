package cmd

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/ipc"
	demoPlayer "github.com/simone-vibes/vibez/internal/player/demo"
	localPlayer "github.com/simone-vibes/vibez/internal/player/local"
	demoProvider "github.com/simone-vibes/vibez/internal/provider/demo"
)

// Compile-time check that both demo and local players expose Queue/QueueIndex
// so MCP queue sync and play_next work identically in --demo and --local modes.
var (
	_ ipc.QueueReader = (*demoPlayer.Player)(nil)
	_ ipc.QueueReader = (*localPlayer.Player)(nil)
)

func TestStartControlIPC_NonBlockingBeforeProgramRun(t *testing.T) {
	origFlag := mcpIPC
	origSock := mcpSocket
	defer func() {
		mcpIPC = origFlag
		mcpSocket = origSock
	}()

	var ep string
	if runtime.GOOS == "windows" {
		ep = `\\.\pipe\vibez-cmd-ipc-test`
	} else {
		dir, err := os.MkdirTemp("", "vbz-cmd-*")
		if err != nil {
			t.Fatalf("MkdirTemp: %v", err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		ep = filepath.Join(dir, "c.sock")
	}

	mcpIPC = true
	mcpSocket = ep

	plyr := demoPlayer.New()
	defer func() { _ = plyr.Close() }()
	cfg := &config.Config{}

	// Must return immediately with a status log line without invoking any
	// blocking tea.Program.Send callback.
	stop, statusLog := startControlIPC(cfg, demoProvider.Provider{}, plyr, nil)
	defer stop()

	if !strings.Contains(statusLog, "[mcp-ipc] listening on") {
		t.Fatalf("statusLog = %q, want [mcp-ipc] listening on ...", statusLog)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := ipc.NewClient(ep).GetState(ctx)
	if err != nil {
		t.Fatalf("Client.GetState failed: %v", err)
	}
	if !st.Playing || st.Track == nil {
		t.Fatalf("unexpected state from demo IPC server: %+v", st)
	}
}
