package tui

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/vibe"
)

func TestCovModelHandleKeySearchAndInputHelpers(t *testing.T) {
	p := newMockPlayer()
	m := newModel(p)
	m.introStep = introDone
	m.width = 100
	m.height = 30
	m.search.SetSize(80, 20)

	// handleKey ctrl+c closes player and quits.
	cmd := m.handleKey(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil || !p.closeCalled {
		t.Fatalf("ctrl+c: cmd=%v closeCalled=%v", cmd != nil, p.closeCalled)
	}

	// handleSearchKey with album selected: enter, tab, shift+tab.
	m.mode = modeSearch
	m.search.SetResults(&provider.SearchResult{
		Albums: []provider.Album{{ID: "al1", Title: "Kind of Blue", Artist: "Miles Davis"}},
	}, false, nil)
	if m.search.SelectedAlbum() == nil {
		t.Fatal("expected album selected")
	}
	if cmd := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil {
		t.Fatal("enter on album should return fetch cmd")
	}
	if cmd := m.handleSearchKey("tab", tea.KeyPressMsg{Code: tea.KeyTab}); cmd == nil {
		t.Fatal("tab on album should return fetch cmd")
	}
	if cmd := m.handleSearchKey("shift+tab", tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); cmd == nil {
		t.Fatal("shift+tab on album should return fetch cmd")
	}

	// handleSearchKey with playlist selected: enter, tab, shift+tab.
	m.search.SetResults(&provider.SearchResult{
		Playlists: []provider.Playlist{{ID: "pl1", Name: "Jazz Essentials"}},
	}, false, nil)
	if m.search.SelectedPlaylist() == nil {
		t.Fatal("expected playlist selected")
	}
	if cmd := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil {
		t.Fatal("enter on playlist should return fetch cmd")
	}
	if cmd := m.handleSearchKey("tab", tea.KeyPressMsg{Code: tea.KeyTab}); cmd == nil {
		t.Fatal("tab on playlist should return fetch cmd")
	}
	if cmd := m.handleSearchKey("shift+tab", tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); cmd == nil {
		t.Fatal("shift+tab on playlist should return fetch cmd")
	}

	// handleSearchKey with track selected: shift+tab and ctrl+p.
	m.search.SetResults(&provider.SearchResult{
		Tracks: []provider.Track{{ID: "t1", Title: "So What", Artist: "Miles Davis"}},
	}, false, nil)
	if m.search.SelectedTrack() == nil {
		t.Fatal("expected track selected")
	}
	if cmd := m.handleSearchKey("shift+tab", tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); cmd == nil {
		t.Fatal("shift+tab on track should return playNextCmd")
	}
	_ = m.handleSearchKey("ctrl+p", tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	if m.mode != modePlaylistPicker {
		t.Fatalf("ctrl+p mode = %v, want modePlaylistPicker", m.mode)
	}
	m.mode = modeSearch

	// handleSearchKey with nothing selected: tab, shift+tab, ctrl+r, ctrl+p.
	m.search.SetResults(&provider.SearchResult{}, false, nil)
	if cmd := m.handleSearchKey("tab", tea.KeyPressMsg{Code: tea.KeyTab}); cmd != nil {
		t.Fatal("tab with empty results should return nil")
	}
	if cmd := m.handleSearchKey("shift+tab", tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); cmd != nil {
		t.Fatal("shift+tab with empty results should return nil")
	}
	if cmd := m.handleSearchKey("ctrl+r", tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}); cmd != nil {
		t.Fatal("ctrl+r with empty results should return nil")
	}
	if cmd := m.handleSearchKey("ctrl+p", tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}); cmd != nil {
		t.Fatal("ctrl+p with empty results should return nil")
	}

	// handleSearchKey backspace and ctrl+w at cursor == 0, delete at end.
	m.searchQuery = "abc"
	m.searchCursor = 0
	if cmd := m.handleSearchKey("backspace", tea.KeyPressMsg{Code: tea.KeyBackspace}); cmd != nil {
		t.Fatal("backspace at 0 should return nil")
	}
	if cmd := m.handleSearchKey("ctrl+w", tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl}); cmd != nil {
		t.Fatal("ctrl+w at 0 should return nil")
	}
	m.searchCursor = 3
	if cmd := m.handleSearchKey("delete", tea.KeyPressMsg{Code: tea.KeyDelete}); cmd != nil {
		t.Fatal("delete at end should return nil")
	}

	// extractPrintableKeyText returning "".
	if got := extractPrintableKeyText("up", tea.KeyPressMsg{Code: tea.KeyUp}); got != "" {
		t.Fatalf("extractPrintableKeyText(up) = %q, want empty", got)
	}

	// insertSearchText and insertCommandText: remaining<=0 and empty sanitized input.
	m.searchQuery = strings.Repeat("a", maxInputRunes)
	if cmd := m.insertSearchText("x", false); cmd != nil {
		t.Fatal("insertSearchText at max runes should return nil")
	}
	m.searchQuery = "a"
	m.searchCursor = 1
	if cmd := m.insertSearchText("\x00\x07", false); cmd != nil {
		t.Fatal("insertSearchText control-only should return nil")
	}

	m.cmdBuf = strings.Repeat("a", maxInputRunes)
	m.insertCommandText("x", false)
	if len(m.cmdBuf) != maxInputRunes {
		t.Fatalf("cmdBuf grew past maxInputRunes")
	}
	m.cmdBuf = "a"
	m.insertCommandText("\x00\x07", false)
	if m.cmdBuf != "a" {
		t.Fatalf("cmdBuf changed on control-only input: %q", m.cmdBuf)
	}

	// handleCommandKeyMsg: tab with out-of-range cmdSuggIdx, ctrl+w with trailing spaces.
	m.cmdBuf = "vol"
	m.cmdSuggIdx = 99
	_ = m.handleCommandKey("tab")
	if !strings.HasPrefix(m.cmdBuf, "vol") {
		t.Fatalf("cmdBuf after tab = %q", m.cmdBuf)
	}
	m.cmdBuf = "vol   "
	_ = m.handleCommandKey("ctrl+w")
	if m.cmdBuf != "" {
		t.Fatalf("cmdBuf after ctrl+w = %q, want empty", m.cmdBuf)
	}

	// moveCmdSuggestion when no suggestions match.
	m.cmdBuf = "zzz_unknown_cmd"
	m.moveCmdSuggestion(1)
}

func TestCovModelExecuteCommands(t *testing.T) {
	origOpenURL := openURL
	var openedURL string
	openURL = func(u string) error {
		openedURL = u
		return nil
	}
	t.Cleanup(func() { openURL = origOpenURL })

	p := newMockPlayer()
	m := newModel(p)
	m.introStep = introDone
	m.playerState.Track = &provider.Track{ID: "t1", Title: "Track 1", Artist: "Artist", Duration: 3 * time.Minute}
	m.playerState.Volume = 0.5

	// :about
	_ = m.executeCommand("about")
	if m.activePanel < 0 || m.panels[m.activePanel] != m.aboutP {
		t.Fatal(":about did not activate about panel")
	}

	// :donate (mocked openURL!)
	donateCmd := m.executeCommand("donate")
	if donateCmd == nil {
		t.Fatal(":donate returned nil cmd")
	}
	_ = donateCmd()
	if openedURL != "https://ko-fi.com/pelpsi" {
		t.Fatalf("openedURL = %q", openedURL)
	}

	// :discover variants: empty/auto, drift off->on, refresh when disabled, bad arg, numeric.
	_ = m.executeCommand("discover")
	m.discovery.enabled = false
	m.discovery.drift = false
	_ = m.executeCommand("discover drift")
	if !m.discovery.drift {
		t.Fatal(":discover drift did not enable drift")
	}
	_ = m.executeCommand("discover refresh")
	if !strings.Contains(m.errMsg, "not active") {
		t.Fatalf("errMsg = %q", m.errMsg)
	}
	_ = m.executeCommand("discover 0")
	if !strings.Contains(m.errMsg, "positive number") {
		t.Fatalf("errMsg = %q", m.errMsg)
	}
	_ = m.executeCommand("discover 3")
	m.cancelDiscoverySearch()
	m.discovery.enabled = false

	// :art when cfg.Save("") fails.
	mArt := New(covMdlUnwritableCfg(t), &mockProvider{}, p, Options{})
	mArt.supportsArtColor = func() bool { return true }
	mArt.artMode = false
	_ = mArt.executeCommand("art")

	// :mute
	_ = m.executeCommand("mute")

	// :login without onReauth callback.
	m.onReauth = nil
	_ = m.executeCommand("login")
	if !strings.Contains(m.errMsg, "Apple Music mode") {
		t.Fatalf("errMsg = %q", m.errMsg)
	}

	// :logout with unwritable cfg (early error), and :logout while modePlaylistPicker.
	mLogoutErr := New(covMdlUnwritableCfg(t), &mockProvider{}, p, Options{})
	_ = mLogoutErr.executeCommand("logout")
	if !strings.Contains(mLogoutErr.errMsg, "logout save error") {
		t.Fatalf("errMsg = %q", mLogoutErr.errMsg)
	}

	cfgWritable := testCfg()
	if err := cfgWritable.Save(filepath.Join(t.TempDir(), "cfg.json")); err != nil {
		t.Fatal(err)
	}
	mLogout := New(cfgWritable, &mockProvider{}, p, Options{})
	mLogout.mode = modePlaylistPicker
	_ = mLogout.executeCommand("logout")
	if mLogout.mode != modeNormal {
		t.Fatalf("mode after logout = %v, want modeNormal", mLogout.mode)
	}

	// :quality empty arg, nil player, player generic error.
	_ = m.executeCommand("quality")
	if !strings.Contains(m.errMsg, "requires") {
		t.Fatalf("errMsg = %q", m.errMsg)
	}
	mNilPlayer := New(testCfg(), &mockProvider{}, nil, Options{})
	qNilCmd := mNilPlayer.executeCommand("quality high")
	if msg := qNilCmd(); msg == nil {
		t.Fatal("quality high with nil player should return errMsg")
	}
	pErr := newMockPlayer()
	pErr.err = errors.New("bitrate fail")
	mQErr := newModel(pErr)
	qErrCmd := mQErr.executeCommand("quality 256")
	if msg, ok := qErrCmd().(errMsg); !ok || msg.err == nil {
		t.Fatalf("quality with player error = %T", msg)
	}

	// :vol variants: empty, +bad, +10, -bad, -5, out-of-range, valid with nil/err/ok player.
	_ = m.executeCommand("vol")
	_ = m.executeCommand("vol +abc")
	_ = m.executeCommand("vol +10")
	_ = m.executeCommand("vol -abc")
	_ = m.executeCommand("vol -5")
	_ = m.executeCommand("vol 150")

	vNilCmd := mNilPlayer.executeCommand("vol 50")
	if _, ok := vNilCmd().(errMsg); !ok {
		t.Fatal("vol 50 with nil player should return errMsg")
	}
	vErrCmd := mQErr.executeCommand("vol 50")
	if _, ok := vErrCmd().(errMsg); !ok {
		t.Fatal("vol 50 with failing player should return errMsg")
	}
	vOkCmd := m.executeCommand("vol 75")
	if sv, ok := vOkCmd().(saveVolumeMsg); !ok || sv.vol != 0.75 {
		t.Fatalf("vol 75 msg = %#v", sv)
	}

	// :seek variants: empty with track, invalid, valid (run returned cmd).
	_ = m.executeCommand("seek")
	if !strings.Contains(m.errMsg, "position:") {
		t.Fatalf("seek empty errMsg = %q", m.errMsg)
	}
	_ = m.executeCommand("seek -3")
	seekCmd := m.executeCommand("seek 42")
	_ = seekCmd()
	if !p.seekCalled || p.seekPos != 42*time.Second {
		t.Fatalf("seek 42: called=%v pos=%v", p.seekCalled, p.seekPos)
	}

	// :vibe empty with vibePlanner set, and :vibe auto with unwritable cfg.
	m.vibePlanner = &vibe.KeywordAgent{}
	_ = m.executeCommand("vibe")
	if !strings.Contains(m.errMsg, "keyword") {
		t.Fatalf("vibe empty errMsg = %q", m.errMsg)
	}
	mVibeErr := New(covMdlUnwritableCfg(t), &mockProvider{}, p, Options{})
	_ = mVibeErr.executeCommand("vibe auto")
}
