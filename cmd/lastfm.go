package cmd

import (
	"bufio"
	"fmt"
	"io"
	"os"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/lastfm"
	"github.com/simone-vibes/vibez/internal/openurl"
	playerpkg "github.com/simone-vibes/vibez/internal/player"
	"github.com/spf13/cobra"
)

type lastfmAuthClient interface {
	GetToken() (string, error)
	AuthorizeURL(token string) string
	GetSession(token string) (string, error)
}

var (
	openURL                 = openurl.Open
	cmdStdin      io.Reader = os.Stdin
	newLastfmAuth           = func(apiKey, apiSecret string) lastfmAuthClient {
		return lastfm.NewClient(apiKey, apiSecret, "")
	}
	saveConfigFn = func(cfg *config.Config, path string) error { return cfg.Save(path) }
)

var lastfmCmd = &cobra.Command{
	Use:   "lastfm",
	Short: "Manage Last.fm scrobbling",
}

var lastfmLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Connect your Last.fm account to enable scrobbling",
	Long: `Authenticate with Last.fm using the application credentials embedded in
vibez. Your play history will be scrobbled automatically during playback.

The session key is stored in the vibez config file selected by --config.
If you built vibez from source without embedded keys, set lastfm_api_key and
lastfm_api_secret in that file first (obtain them from https://www.last.fm/api/account/create).`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("loading config: %w", err)
		}
		lastfm.ApplyEmbedded(cfg)

		if cfg.LastfmAPIKey == "" || cfg.LastfmAPISecret == "" {
			return fmt.Errorf(`last.fm API credentials are not configured.

Register a Last.fm API application at
  https://www.last.fm/api/account/create
and add to your vibez config file:
  "lastfm_api_key":    "<your API key>",
  "lastfm_api_secret": "<your shared secret>"`)
		}

		client := newLastfmAuth(cfg.LastfmAPIKey, cfg.LastfmAPISecret)

		token, err := client.GetToken()
		if err != nil {
			return fmt.Errorf("requesting Last.fm token: %w", err)
		}

		authURL := client.AuthorizeURL(token)
		fmt.Println("Connecting to Last.fm…")
		_ = openURL(authURL) // best-effort browser open

		fmt.Printf("\nIf your browser did not open, visit:\n  %s\n\n", authURL)
		fmt.Print("Press Enter after you have granted access in your browser: ")
		_, _ = bufio.NewReader(cmdStdin).ReadString('\n')

		sessionKey, err := client.GetSession(token)
		if err != nil {
			return fmt.Errorf("getting Last.fm session: %w", err)
		}

		cfg.LastfmSessionKey = sessionKey
		if err := saveConfigFn(cfg, cfgFile); err != nil {
			return fmt.Errorf("saving config: %w", err)
		}
		fmt.Println("✓ Last.fm connected! Vibez will scrobble your plays automatically.")
		return nil
	},
}

var lastfmLogoutCmd = &cobra.Command{
	Use:   "logout",
	Short: "Disconnect Last.fm and disable scrobbling",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("loading config: %w", err)
		}
		cfg.LastfmSessionKey = ""
		if err := saveConfigFn(cfg, cfgFile); err != nil {
			return fmt.Errorf("saving config: %w", err)
		}
		fmt.Println("Last.fm disconnected. Scrobbling disabled.")
		return nil
	},
}

var lastfmStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show Last.fm connection status",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("loading config: %w", err)
		}
		lastfm.ApplyEmbedded(cfg)

		switch {
		case cfg.LastfmAPIKey == "" || cfg.LastfmAPISecret == "":
			fmt.Println("Last.fm: not configured (no API credentials).")
			fmt.Println("Set lastfm_api_key and lastfm_api_secret in your config file, then run 'vibez auth lastfm login'.")
		case cfg.LastfmSessionKey == "":
			fmt.Println("Last.fm: API credentials available, but not authenticated.")
			fmt.Println("Run 'vibez auth lastfm login' to connect your account.")
		default:
			fmt.Println("Last.fm: connected. Scrobbling is enabled.")
		}
		return nil
	},
}

func init() {
	lastfmCmd.AddCommand(lastfmLoginCmd, lastfmLogoutCmd, lastfmStatusCmd)
	authCmd.AddCommand(lastfmCmd)
}

func startLastfmScrobbler(cfg *config.Config, player interface {
	Subscribe() <-chan playerpkg.State
}, log func(string)) {
	if cfg.LastfmAPIKey == "" || cfg.LastfmAPISecret == "" || cfg.LastfmSessionKey == "" {
		return
	}
	lfmClient := lastfm.NewClient(cfg.LastfmAPIKey, cfg.LastfmAPISecret, cfg.LastfmSessionKey)
	scrobbler := lastfm.NewScrobbler(lfmClient)
	scrobbler.SetLogger(log)
	go func() {
		for st := range player.Subscribe() {
			scrobbler.Update(st)
		}
	}()
}
