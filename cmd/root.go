package cmd

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/assets"
	"github.com/simone-vibes/vibez/internal/auth"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/lastfm"
	demoPlayer "github.com/simone-vibes/vibez/internal/player/demo"
	localPlayer "github.com/simone-vibes/vibez/internal/player/local"
	"github.com/simone-vibes/vibez/internal/provider"
	demoProvider "github.com/simone-vibes/vibez/internal/provider/demo"
	localProvider "github.com/simone-vibes/vibez/internal/provider/local"
	"github.com/simone-vibes/vibez/internal/tui"
	"github.com/simone-vibes/vibez/internal/tui/styles"
	"github.com/simone-vibes/vibez/internal/vibe"
	"github.com/spf13/cobra"
)

var cfgFile string
var debug bool
var memProfiling bool
var demo bool
var noUpdate bool
var local bool
var hybrid bool
var musicDir string
var noDiscord bool

var rootCmd = &cobra.Command{
	Use:   "vibez",
	Short: "vibez — a vibe-driven music player for your terminal",
	Long:  "vibez — a vibe-driven music player for your terminal.\n\nRun without arguments to open the TUI.",
	RunE:  runTUI,
}

type teaProgram interface {
	Run() (tea.Model, error)
	Send(msg tea.Msg)
	Quit()
}

var (
	osExit         = os.Exit
	executeRoot    = func() error { return rootCmd.Execute() }
	configPathFn   = config.ConfigPath
	configLoadFn   = config.Load
	newLocalPlayer = localPlayer.New
	getLocalTracks = func(ctx context.Context, p provider.Provider) ([]provider.Track, error) {
		return p.GetLibraryTracks(ctx)
	}
	newTeaProgram                = func(m tea.Model, opts ...tea.ProgramOption) teaProgram { return tea.NewProgram(m, opts...) }
	authResolveDeveloperTokenAsy = auth.ResolveDeveloperTokenAsync
	runBrowserlessFlowFn         = runBrowserlessFlow
)

func Execute() {
	if err := executeRoot(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		osExit(1)
	}
}

func init() {
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default: ~/.config/vibez/config.json; Windows: %APPDATA%\\vibez\\config.json)")
	rootCmd.PersistentFlags().BoolVar(&debug, "debug", false, "enable debug logging")
	rootCmd.PersistentFlags().BoolVar(&memProfiling, "mem-profiling", false, "show live RSS in the header")
	rootCmd.PersistentFlags().BoolVar(&demo, "demo", false, "run with built-in fake data — no Apple account or internet required")
	rootCmd.PersistentFlags().BoolVar(&noUpdate, "no-update", false, "skip automatic update check on startup")
	rootCmd.PersistentFlags().BoolVar(&desktopNotifications, "notifications", false, "enable standalone OS track-change notifications")
	rootCmd.PersistentFlags().BoolVar(&local, "local", false, "run with local music files (no Apple account required)")
	rootCmd.PersistentFlags().BoolVar(&hybrid, "hybrid", false, "play matching local lossless files from music_dir in Apple Music queues")
	rootCmd.PersistentFlags().StringVar(&musicDir, "music-dir", "", "path to your music directory (saved to config)")
	rootCmd.PersistentFlags().BoolVar(&noDiscord, "no-discord", false, "disable Discord Rich Presence")
	rootCmd.PersistentFlags().BoolVar(&mcpIPC, "mcp-ipc", false, "enable local authenticated control IPC for 'vibez mcp'")
}

func runTUI(_ *cobra.Command, _ []string) error {
	defer vibe.CloseDefaultACPPool()

	cfgPath, err := configPathFn(cfgFile)
	if err != nil {
		return fmt.Errorf("resolving config path: %w", err)
	}
	cfg, err := configLoadFn(cfgFile)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	audioBitrateKbps, err := cfg.AudioBitrateKbps()
	if err != nil {
		return err
	}

	opts := tui.Options{MemProfiling: memProfiling}

	// Apply theme before creating any TUI model so all panels pick up the palette.
	theme, themeErr := styles.LoadTheme(cfg.Theme, filepath.Dir(cfgPath))
	if themeErr != nil && debug {
		fmt.Fprintf(os.Stderr, "debug: theme: %v (falling back to default)\n", themeErr)
	}
	styles.Apply(theme)

	if !local && musicDir != "" {
		cfg.MusicDir = musicDir
		if saveErr := saveConfigFn(cfg, cfgFile); saveErr != nil && debug {
			fmt.Fprintf(os.Stderr, "debug: saving music dir: %v\n", saveErr)
		}
	}
	if hybrid {
		cfg.HybridPlayback = true
	}

	if local {
		// if --music-dir was passed, it will save to config.
		if musicDir != "" {
			cfg.MusicDir = musicDir
			if saveErr := saveConfigFn(cfg, cfgFile); saveErr != nil && debug {
				fmt.Fprintf(os.Stderr, "debug: saving music dir: %v\n", saveErr)
			}
		}

		// If musicDir is still empty, prompt the user on the command line
		// before launching the TUI.
		if cfg.MusicDir == "" {
			fmt.Print("Enter path to your music directory: ")
			dir, _ := bufio.NewReader(cmdStdin).ReadString('\n')
			dir = strings.TrimSpace(dir)
			if dir == "" {
				return fmt.Errorf("no music directory provided")
			}
			cfg.MusicDir = dir
			if saveErr := saveConfigFn(cfg, cfgFile); saveErr != nil && debug {
				fmt.Fprintf(os.Stderr, "debug: saving music dir: %v\n", saveErr)
			}
			fmt.Println("Music directory saved. You can change it anytime in Settings.")
		}

		iconPath := assets.InstallIcon()
		assets.InstallDesktopEntry()
		prov, err := localProvider.New(cfg.MusicDir)
		if err != nil {
			return fmt.Errorf("local provider: %w", err)
		}
		plyr, err := newLocalPlayer(func(msg string) {
			fmt.Fprintln(os.Stderr, msg)
		})
		if err != nil {
			return err
		}
		defer func() { _ = plyr.Close() }()
		tracks, err := getLocalTracks(context.Background(), prov)
		if err != nil {
			return fmt.Errorf("loading local tracks: %w", err)
		}
		plyr.LoadTracks(tracks)
		opts.IconPath = iconPath
		opts.InitialTracks = tracks
		opts.Backend = "Local mode · playing from " + cfg.MusicDir
		opts.ScanNotice = prov.ScanNotice()
		var progRef atomic.Pointer[teaProgram]
		stopIPC, ipcLog := startControlIPC(cfg, prov, plyr, func(tracks []provider.Track) {
			if pr := progRef.Load(); pr != nil {
				(*pr).Send(tui.QueueSyncMsg{Tracks: tracks})
			}
		})
		defer stopIPC()
		if ipcLog != "" {
			opts.InitialLogs = append(opts.InitialLogs, ipcLog)
		}
		prog := newTeaProgram(tui.New(cfg, prov, plyr, opts))
		progRef.Store(&prog)
		debugLog := func(msg string) { prog.Send(tui.DebugLogMsg(msg)) }
		stopRPC := startDiscordRPC(cfg, plyr, debugLog)
		defer stopRPC()
		stopNotify := startDesktopNotifications(cfg, plyr, iconPath, func(msg string) { prog.Send(tui.DebugLogMsg(msg)) })
		defer stopNotify()
		_, err = prog.Run()
		return err
	}

	if demo {
		iconPath := assets.InstallIcon()
		assets.InstallDesktopEntry()
		p := demoPlayer.New()
		dp := demoProvider.Provider{}
		opts.IconPath = iconPath
		opts.Backend = "Demo mode · built-in fake tracks, no credentials required"
		var progRef atomic.Pointer[teaProgram]
		stopIPC, ipcLog := startControlIPC(cfg, dp, p, func(tracks []provider.Track) {
			if pr := progRef.Load(); pr != nil {
				(*pr).Send(tui.QueueSyncMsg{Tracks: tracks})
			}
		})
		defer stopIPC()
		if ipcLog != "" {
			opts.InitialLogs = append(opts.InitialLogs, ipcLog)
		}
		prog := newTeaProgram(tui.New(cfg, dp, p, opts))
		progRef.Store(&prog)
		stopNotify := startDesktopNotifications(cfg, p, iconPath, func(msg string) { prog.Send(tui.DebugLogMsg(msg)) })
		defer stopNotify()
		_, err = prog.Run()
		return err
	}

	_, tokenErr := authResolveDeveloperTokenAsy(cfg)
	lastfm.ApplyEmbedded(cfg)

	brokerLogs := auth.BrokerLogs()
	if debug {
		for _, msg := range brokerLogs {
			fmt.Fprintf(os.Stderr, "debug: %s\n", msg)
		}
	}
	opts.InitialLogs = brokerLogs

	if tokenErr != nil && cfg.DeveloperToken() == "" {
		return tokenErr
	}

	if cfg.DeveloperToken() == "" {
		return fmt.Errorf("apple developer token not set.\n\nSet apple_developer_token in %s\nor run: go run ./scripts/gen-devtoken", cfgPath)
	}

	// Make sure the desktop can resolve the MPRIS DesktopEntry property to an
	// icon (idempotent, best-effort). An install that brought its own entry and
	// icon, such as a package or the install script, is left alone; otherwise a
	// hidden fallback entry is written once.
	iconPath := assets.InstallIcon()
	assets.InstallDesktopEntry()
	opts.IconPath = iconPath

	onUserToken := func(token string) {
		cfg.SetUserToken(token)
		if saveErr := saveConfigFn(cfg, ""); saveErr != nil && debug {
			fmt.Fprintf(os.Stderr, "debug: saving user token: %v\n", saveErr)
		}
	}
	var sfMu sync.Mutex
	onStorefront := func(sf string) {
		if sf == "" {
			return
		}
		sfMu.Lock()
		defer sfMu.Unlock()
		if sf != cfg.Storefront() {
			cfg.SetStorefront(sf)
			if saveErr := saveConfigFn(cfg, ""); saveErr != nil && debug {
				fmt.Fprintf(os.Stderr, "debug: saving storefront: %v\n", saveErr)
			}
		}
	}

	return runBrowserlessFlowFn(cfg, opts, onUserToken, onStorefront, audioBitrateKbps)

}
