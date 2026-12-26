package views

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/styles"
)

type libraryPane int

const (
	paneSections libraryPane = iota
	paneItems
	paneTracks
)

const (
	libraryLoadTimeout = 20 * time.Second
	libraryTracksTTL   = 5 * time.Minute
)

// errLibraryUnavailable is reported when a library section is opened before a
// provider exists. The browserless flow starts the TUI with a nil provider and
// only supplies one on EngineReadyMsg, which never arrives if the audio engine
// fails to start (e.g. the Widevine CDM is missing).
var errLibraryUnavailable = errors.New("library unavailable: Apple Music engine did not start (see :debug-logs)")

type librarySection int

const (
	sectionSongs librarySection = iota
	sectionAlbums
	sectionArtists
	sectionPlaylists
)

type libraryRequestKind int

const (
	libraryRequestNone libraryRequestKind = iota
	libraryRequestTracks
	libraryRequestPlaylists
)

type libraryLoadedMsg struct {
	generation uint64
	section    librarySection
	kind       libraryRequestKind
	playlists  []provider.Playlist
	err        error
}

type libraryTracksLoadedMsg struct {
	generation uint64
	section    librarySection
	kind       libraryRequestKind
	tracks     []provider.Track
	err        error
}

type playlistRequestKind int

const (
	playlistRequestNone playlistRequestKind = iota
	playlistRequestTracks
	playlistRequestPlay
)

type playlistTracksMsg struct {
	playlist   provider.Playlist
	generation uint64
	kind       playlistRequestKind
	tracks     []provider.Track
	err        error
}

type trackGroup struct {
	title  string
	desc   string
	tracks []provider.Track
}

type LibraryModel struct {
	provider provider.Provider
	loading  bool
	loadErr  error
	list     list.Model
	spinner  spinner.Model

	pane              libraryPane
	selectedSection   librarySection
	libraryTracks     []provider.Track
	tracksLoaded      bool
	libraryTracksTime time.Time
	playlists         []provider.Playlist
	playlistsLoaded   bool
	albums            []trackGroup
	artists           []trackGroup

	libraryRequestGeneration uint64
	libraryRequestSection    librarySection
	libraryRequestKind       libraryRequestKind

	drillTitle             string
	drillPlaylist          provider.Playlist
	drillTracks            []provider.Track
	drillLoading           bool
	drillErr               error
	drillList              list.Model
	drillRequestGeneration uint64
	drillRequestKind       playlistRequestKind
	tracksBackPane         libraryPane

	width    int
	height   int
	sized    bool
	themeSig listThemeSig
}

func NewLibrary(prov provider.Provider) *LibraryModel {
	l := list.New(nil, list.NewDefaultDelegate(), 0, 0)
	l.SetShowTitle(false)
	l.SetShowHelp(false)
	l.SetFilteringEnabled(false)
	drill := list.New(nil, list.NewDefaultDelegate(), 0, 0)
	drill.SetShowTitle(false)
	drill.SetShowHelp(false)
	drill.SetFilteringEnabled(false)
	sig := applyListTheme(&l, &drill)
	sp := spinner.New()
	sp.Style = styles.Spinner
	sp.Spinner = spinner.Dot
	m := &LibraryModel{provider: prov, list: l, drillList: drill, spinner: sp, pane: paneSections, themeSig: sig}
	m.showSections()
	return m
}

func (m *LibraryModel) Init() tea.Cmd      { return m.spinner.Tick }
func (m *LibraryModel) Width() int         { return m.width }
func (m *LibraryModel) Height() int        { return m.height }
func (m *LibraryModel) DrillErr() error    { return m.drillErr }
func (m *LibraryModel) LoadErr() error     { return m.loadErr }
func (m *LibraryModel) InTracksPane() bool { return m.pane == paneTracks }
func (m *LibraryModel) CanPlayAll() bool   { return m.pane != paneSections }

func (m *LibraryModel) ResetTopLevel() {
	m.invalidateLibraryRequest()
	m.invalidatePlaylistRequest()
	m.pane = paneSections
	m.showSections()
}

// InvalidateTracksCache marks the cached library tracks as stale so the next
// Songs or Favorites view reloads fresh data from the provider.
func (m *LibraryModel) InvalidateTracksCache() {
	m.tracksLoaded = false
	m.libraryTracksTime = time.Time{}
}

// Reset clears cached library tracks, playlists, and groups and returns the
// panel to its top-level section list.
func (m *LibraryModel) Reset() {
	m.loading = false
	m.loadErr = nil
	m.drillErr = nil
	m.libraryTracks = nil
	m.tracksLoaded = false
	m.libraryTracksTime = time.Time{}
	m.playlists = nil
	m.playlistsLoaded = false
	m.albums = nil
	m.artists = nil
	m.ResetTopLevel()
}

func (m *LibraryModel) Back() bool {
	switch m.pane {
	case paneSections:
		return false
	case paneItems:
		m.invalidateLibraryRequest()
		m.invalidatePlaylistRequest()
		m.pane = paneSections
		m.showSections()
		return true
	case paneTracks:
		m.invalidatePlaylistRequest()
		if m.tracksBackPane == paneSections && m.drillTitle == "" {
			m.pane = paneItems
		} else {
			m.pane = m.tracksBackPane
		}
		return true
	default:
		return false
	}
}

func (m *LibraryModel) listHeightFor(pane libraryPane) int {
	if pane == paneSections {
		return max(0, m.height)
	}
	return max(0, m.height-3)
}

func (m *LibraryModel) SetSize(w, h int) {
	if m.sized && m.width == w && m.height == h {
		return
	}
	m.sized = true
	m.width = w
	m.height = h
	m.list.SetSize(w, m.listHeightFor(m.pane))
	m.drillList.SetSize(w, max(0, h-3))
}

func (m *LibraryModel) loadLibraryTracks() tea.Cmd {
	m.libraryRequestGeneration++
	m.libraryRequestSection = m.selectedSection
	m.libraryRequestKind = libraryRequestTracks
	generation := m.libraryRequestGeneration
	section := m.libraryRequestSection
	kind := m.libraryRequestKind
	m.loading = true
	prov := m.provider
	return func() tea.Msg {
		if prov == nil {
			return libraryTracksLoadedMsg{generation: generation, section: section, kind: kind, err: errLibraryUnavailable}
		}
		ctx, cancel := context.WithTimeout(context.Background(), libraryLoadTimeout)
		defer cancel()
		tracks, err := prov.GetLibraryTracks(ctx)
		return libraryTracksLoadedMsg{generation: generation, section: section, kind: kind, tracks: tracks, err: err}
	}
}

func (m *LibraryModel) loadPlaylists() tea.Cmd {
	m.libraryRequestGeneration++
	m.libraryRequestSection = m.selectedSection
	m.libraryRequestKind = libraryRequestPlaylists
	generation := m.libraryRequestGeneration
	section := m.libraryRequestSection
	kind := m.libraryRequestKind
	m.loading = true
	prov := m.provider
	return func() tea.Msg {
		if prov == nil {
			return libraryLoadedMsg{generation: generation, section: section, kind: kind, err: errLibraryUnavailable}
		}
		ctx, cancel := context.WithTimeout(context.Background(), libraryLoadTimeout)
		defer cancel()
		playlists, err := prov.GetLibraryPlaylists(ctx)
		return libraryLoadedMsg{generation: generation, section: section, kind: kind, playlists: playlists, err: err}
	}
}

func (m *LibraryModel) loadPlaylistTracks(pl provider.Playlist) tea.Cmd {
	return m.loadPlaylistTracksFor(pl, playlistRequestTracks)
}

func (m *LibraryModel) loadPlaylistTracksFor(pl provider.Playlist, kind playlistRequestKind) tea.Cmd {
	m.drillRequestGeneration++
	m.drillRequestKind = kind
	generation := m.drillRequestGeneration

	m.drillLoading = true
	prov := m.provider
	return func() tea.Msg {
		if prov == nil {
			return playlistTracksMsg{playlist: pl, generation: generation, kind: kind, err: errLibraryUnavailable}
		}
		ctx, cancel := context.WithTimeout(context.Background(), libraryLoadTimeout)
		defer cancel()
		tracks, err := prov.GetPlaylistTracks(ctx, pl.ID)
		return playlistTracksMsg{playlist: pl, generation: generation, kind: kind, tracks: tracks, err: err}
	}
}

func (m *LibraryModel) Update(msg tea.Msg) (*LibraryModel, tea.Cmd) {
	switch msg := msg.(type) {
	case libraryTracksLoadedMsg:
		if !m.currentLibraryRequest(msg.generation, msg.section, msg.kind) || msg.kind != libraryRequestTracks {
			return m, nil
		}
		m.loading = false
		m.loadErr = msg.err
		if msg.err == nil {
			m.libraryTracks = append([]provider.Track{}, msg.tracks...)
			m.tracksLoaded = true
			m.libraryTracksTime = time.Now()
			m.routeLoadedLibraryTracks()
		} else {
			m.pane = paneItems
			m.list.SetItems(nil)
		}
		return m, nil
	case libraryLoadedMsg:
		if !m.currentLibraryRequest(msg.generation, msg.section, msg.kind) || msg.kind != libraryRequestPlaylists {
			return m, nil
		}
		m.loading = false
		m.loadErr = msg.err
		if msg.err == nil {
			m.playlists = append([]provider.Playlist{}, msg.playlists...)
			m.playlistsLoaded = true
			m.showPlaylists()
		} else {
			m.pane = paneItems
			m.list.SetItems(nil)
		}
		return m, nil
	case playlistTracksMsg:
		if m.drillPlaylist.ID != msg.playlist.ID || m.drillRequestGeneration != msg.generation || m.drillRequestKind != msg.kind {
			return m, nil
		}
		switch msg.kind {
		case playlistRequestTracks:
			if m.pane != paneTracks {
				return m, nil
			}
			m.drillLoading = false
			m.drillErr = msg.err
			if msg.err == nil {
				m.showPlaylistTrackPane(msg.playlist.Name, msg.tracks, paneItems)
			}
			return m, nil
		case playlistRequestPlay:
			if m.pane != paneItems {
				return m, nil
			}
			m.drillLoading = false
			m.drillRequestKind = playlistRequestNone
			m.drillPlaylist = provider.Playlist{}
			if msg.err != nil {
				m.drillErr = msg.err
				return m, nil
			}
			if len(msg.tracks) == 0 {
				m.drillErr = errors.New("no playable tracks found")
				return m, nil
			}
			return m, playTracksCmd(msg.tracks, 0, true, provider.Container{Kind: "playlist", ID: msg.playlist.ID})
		default:
			return m, nil
		}
	case spinner.TickMsg:
		if m.loading || m.drillLoading {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}
	return m.updateActiveList(msg)
}

func (m *LibraryModel) handleKey(msg tea.KeyPressMsg) (*LibraryModel, tea.Cmd) {
	switch m.pane {
	case paneSections:
		if msg.String() == "tab" {
			return m, nil
		}
		if msg.String() == "enter" {
			if item, ok := m.list.SelectedItem().(sectionItem); ok {
				m.selectedSection = item.section
				return m.openSelectedSection()

			}
			return m, nil
		}
	case paneItems:
		switch msg.String() {
		case "esc", "backspace", "b":
			m.invalidatePlaylistRequest()
			m.loadErr = nil
			m.pane = paneSections
			m.showSections()
			return m, nil
		case "enter":
			return m.openSelectedItem()
		case "P":
			return m.playSelectedItem()
		case "tab":
			return m.queueSelectedItem(false)
		case "shift+tab":
			return m.queueSelectedItem(true)
		}
	case paneTracks:
		switch msg.String() {
		case "esc", "backspace", "b":
			m.Back()
			return m, nil
		case "enter":
			return m, m.playTracksFromSelection()
		case "P":
			return m, m.playAllDrillTracks()
		case "tab":
			return m, m.queueTracksFromSelection(false)
		case "shift+tab":
			return m, m.queueTracksFromSelection(true)
		}
	}
	return m.updateActiveList(msg)
}

func (m *LibraryModel) updateActiveList(msg tea.Msg) (*LibraryModel, tea.Cmd) {
	var cmd tea.Cmd
	if m.pane == paneTracks {
		m.drillList, cmd = m.drillList.Update(msg)
		return m, cmd
	}
	m.list, cmd = m.list.Update(msg)
	return m, cmd
}

func (m *LibraryModel) openSelectedSection() (*LibraryModel, tea.Cmd) {
	m.invalidateLibraryRequest()
	m.invalidatePlaylistRequest()
	switch m.selectedSection {
	case sectionSongs, sectionAlbums, sectionArtists:
		if !m.tracksLoaded || m.libraryTracksExpired(time.Now()) {
			m.loading = true
			return m, tea.Batch(m.spinner.Tick, m.loadLibraryTracks())
		}
		m.routeLoadedLibraryTracks()
		return m, nil
	case sectionPlaylists:
		if !m.playlistsLoaded {
			m.loading = true
			return m, tea.Batch(m.spinner.Tick, m.loadPlaylists())
		}
		m.showPlaylists()
		return m, nil
	default:
		m.loadErr = fmt.Errorf("unknown library section: %d", m.selectedSection)
		m.pane = paneSections
		m.showSections()
		return m, nil
	}
}

func (m *LibraryModel) currentLibraryRequest(generation uint64, section librarySection, kind libraryRequestKind) bool {
	return m.libraryRequestGeneration == generation && m.libraryRequestSection == section && m.libraryRequestKind == kind && m.selectedSection == section
}

func (m *LibraryModel) invalidateLibraryRequest() {
	m.libraryRequestGeneration++
	m.libraryRequestSection = m.selectedSection
	m.libraryRequestKind = libraryRequestNone
	m.loading = false
}

func (m *LibraryModel) libraryTracksExpired(now time.Time) bool {
	if !m.tracksLoaded {
		return true
	}
	if m.libraryTracksTime.IsZero() {
		return true
	}
	return now.Sub(m.libraryTracksTime) >= libraryTracksTTL
}

func (m *LibraryModel) routeLoadedLibraryTracks() {
	switch m.selectedSection {
	case sectionSongs:
		m.showTrackPane("Songs", m.libraryTracks, paneSections)
	case sectionAlbums:
		m.albums = buildLibraryAlbums(m.libraryTracks)
		m.showGroups(m.albums)
	case sectionArtists:
		m.artists = buildLibraryArtists(m.libraryTracks)
		m.showGroups(m.artists)
	case sectionPlaylists:
		m.showPlaylists()
	default:
		m.loadErr = fmt.Errorf("unknown library section: %d", m.selectedSection)
		m.pane = paneSections
		m.showSections()
	}
}

func (m *LibraryModel) openSelectedItem() (*LibraryModel, tea.Cmd) {
	switch item := m.list.SelectedItem().(type) {
	case albumItem:
		m.showTrackPane(item.group.title, item.group.tracks, paneItems)
	case artistItem:
		m.showTrackPane(item.group.title, item.group.tracks, paneItems)
	case playlistItem:
		pl := provider.Playlist(item)
		m.drillPlaylist = pl
		m.drillTitle = pl.Name
		m.pane = paneTracks
		m.tracksBackPane = paneItems
		m.drillTracks = nil
		m.drillErr = nil
		m.drillList.SetItems(nil)
		return m, tea.Batch(m.spinner.Tick, m.loadPlaylistTracks(pl))
	}
	return m, nil
}

func (m *LibraryModel) queueSelectedItem(playNext bool) (*LibraryModel, tea.Cmd) {
	switch item := m.list.SelectedItem().(type) {
	case albumItem:
		return m, queueTracksCmd(item.group.title, item.group.tracks, playNext, provider.Container{})
	case artistItem:
		return m, queueTracksCmd(item.group.title, item.group.tracks, playNext, provider.Container{})
	case playlistItem:
		pl := provider.Playlist(item)
		m.drillPlaylist = pl
		m.drillTitle = pl.Name
		m.pane = paneTracks
		m.tracksBackPane = paneItems
		m.drillTracks = nil
		m.drillErr = nil
		m.drillList.SetItems(nil)
		return m, tea.Batch(m.spinner.Tick, m.loadPlaylistTracks(pl))
	default:
		return m, nil
	}
}

func (m *LibraryModel) playSelectedItem() (*LibraryModel, tea.Cmd) {
	switch item := m.list.SelectedItem().(type) {
	case albumItem:
		return m, playTracksCmd(item.group.tracks, 0, true, provider.Container{})
	case artistItem:
		return m, playTracksCmd(item.group.tracks, 0, true, provider.Container{})
	case playlistItem:
		pl := provider.Playlist(item)
		m.drillPlaylist = pl
		m.drillErr = nil
		return m, tea.Batch(m.spinner.Tick, m.loadPlaylistTracksFor(pl, playlistRequestPlay))
	default:
		return m, nil
	}
}

func (m *LibraryModel) playTracksFromSelection() tea.Cmd {
	if selected := m.drillList.SelectedItem(); selected == nil {
		return nil
	}
	idx := m.drillList.Index()
	if idx < 0 || idx >= len(m.drillTracks) {
		return nil
	}
	return playTracksCmd(m.drillTracks, idx, false, m.drillContainer())
}

func (m *LibraryModel) playAllDrillTracks() tea.Cmd {
	if m.drillLoading || len(m.drillTracks) == 0 {
		return nil
	}
	return playTracksCmd(m.drillTracks, 0, true, m.drillContainer())
}

func playTracksCmd(tracks []provider.Track, startIdx int, fromTop bool, container provider.Container) tea.Cmd {
	if len(tracks) == 0 {
		return nil
	}
	if startIdx < 0 || startIdx >= len(tracks) {
		startIdx = 0
	}
	queued := slices.Clone(tracks)
	ids := make([]string, len(queued))
	for i, t := range queued {
		ids[i] = PlaybackID(t)
	}
	first := queued[startIdx]
	return func() tea.Msg {
		return PlayTracksMsg{
			IDs:       ids,
			Tracks:    queued,
			Track:     &first,
			StartIdx:  startIdx,
			FromTop:   fromTop,
			Container: container,
		}
	}
}

func (m *LibraryModel) queueTracksFromSelection(playNext bool) tea.Cmd {
	if selected := m.drillList.SelectedItem(); selected == nil {
		return nil
	}
	idx := m.drillList.Index()
	if idx < 0 || idx >= len(m.drillTracks) {
		return nil
	}
	if m.tracksBackPane == paneSections && m.drillTitle == "Songs" {
		return queueTracksCmd(m.drillTracks[idx].Title, m.drillTracks[idx:idx+1], playNext, provider.Container{})
	}
	return queueTracksCmd(m.drillTitle, m.drillTracks[idx:], playNext, m.drillContainer())
}

// drillContainer returns the playlist the track pane shows, or a zero
// Container for an album or artist grouped from library songs, which carry no
// album ID.
func (m *LibraryModel) drillContainer() provider.Container {
	if m.drillPlaylist.ID == "" {
		return provider.Container{}
	}
	return provider.Container{Kind: "playlist", ID: m.drillPlaylist.ID}
}

func queueTracksCmd(label string, tracks []provider.Track, playNext bool, container provider.Container) tea.Cmd {
	if len(tracks) == 0 {
		return nil
	}
	queued := append([]provider.Track{}, tracks...)
	ids := make([]string, len(queued))
	for i, track := range queued {
		ids[i] = PlaybackID(track)
	}
	return func() tea.Msg {
		return QueueTracksMsg{IDs: ids, Tracks: queued, Label: label, PlayNext: playNext, Container: container}
	}
}

func (m *LibraryModel) showSections() {
	items := []list.Item{sectionItem{sectionSongs}, sectionItem{sectionAlbums}, sectionItem{sectionArtists}, sectionItem{sectionPlaylists}}
	m.list.SetItems(items)
	m.list.Select(0)
}

func (m *LibraryModel) showPlaylists() {
	m.pane = paneItems
	items := make([]list.Item, len(m.playlists))
	for i, pl := range m.playlists {
		items[i] = playlistItem(pl)
	}
	m.list.SetItems(items)
	m.list.Select(0)
}

func (m *LibraryModel) showGroups(groups []trackGroup) {
	m.pane = paneItems
	items := make([]list.Item, len(groups))
	for i, group := range groups {
		if m.selectedSection == sectionAlbums {
			items[i] = albumItem{group}
		} else {
			items[i] = artistItem{group}
		}
	}
	m.list.SetItems(items)
	m.list.Select(0)
}

func (m *LibraryModel) invalidatePlaylistRequest() {
	m.drillRequestGeneration++
	m.drillRequestKind = playlistRequestNone
	m.drillPlaylist = provider.Playlist{}
	m.drillLoading = false
	m.drillErr = nil
}

func (m *LibraryModel) showTrackPane(title string, tracks []provider.Track, back libraryPane) {
	m.invalidatePlaylistRequest()
	m.showPlaylistTrackPane(title, tracks, back)
}

func (m *LibraryModel) showPlaylistTrackPane(title string, tracks []provider.Track, back libraryPane) {
	m.pane = paneTracks
	m.tracksBackPane = back
	m.drillTitle = title
	m.drillTracks = append([]provider.Track{}, tracks...)
	items := make([]list.Item, len(tracks))
	for i, t := range tracks {
		items[i] = trackListItem{t}
	}
	m.drillList.SetItems(items)
	m.drillList.Select(0)
}

func (m *LibraryModel) View() string {
	if m.themeSig != currentListThemeSig() {
		m.themeSig = applyListTheme(&m.list, &m.drillList)
		m.spinner.Style = styles.Spinner
	}
	if m.pane == paneTracks {
		return m.renderDrillView()
	}
	if m.sized {
		if wantH := m.listHeightFor(m.pane); m.list.Height() != wantH {
			m.list.SetSize(m.width, wantH)
		}
	}
	header := m.renderHeader()
	if m.loading {
		if header == "" {
			return "\n  " + m.spinner.View() + " " + m.loadingText()
		}
		return header + "\n\n  " + m.spinner.View() + " " + m.loadingText()
	}
	if m.loadErr != nil && m.pane != paneSections {
		return header + "\n\n" + centerLine(styles.QueueItemMuted.Render("Could not load: "+provider.Clean(m.loadErr.Error())), m.width)
	}
	if len(m.list.Items()) == 0 {
		if header == "" {
			return "\n" + centerLine(styles.QueueItemMuted.Render(m.emptyText()), m.width)
		}
		return header + "\n\n" + centerLine(styles.QueueItemMuted.Render(m.emptyText()), m.width)
	}
	if header == "" {
		return m.list.View()
	}
	return header + "\n" + m.list.View()
}

func (m *LibraryModel) renderDrillView() string {
	name := styles.SidebarActive.Render(m.drillTitle)
	if m.drillTitle == "" {
		name = styles.SidebarActive.Render("Tracks")
	}
	hint := styles.QueueItemMuted.Render("  b/esc back · enter play · P play all · tab queue · shift+tab next")
	header := name + hint + "\n" + lipgloss.NewStyle().Foreground(styles.ColorMuted).Render(strings.Repeat("─", max(1, m.width)))
	if m.drillLoading {
		return header + "\n\n  " + m.spinner.View() + " Loading tracks…"
	}
	if m.drillErr != nil {
		return header + "\n\n" + centerLine(styles.QueueItemMuted.Render("Could not load tracks: "+provider.Clean(m.drillErr.Error())), m.width)
	}
	if len(m.drillTracks) == 0 {
		return header + "\n\n" + centerLine(styles.QueueItemMuted.Render("No tracks found"), m.width)
	}
	m.drillList.SetSize(m.width, max(0, m.height-3))
	return header + "\n" + m.drillList.View()
}

func (m *LibraryModel) renderHeader() string {
	if m.pane == paneSections {
		return ""
	}
	title := styles.TabActive.Render(sectionTitle(m.selectedSection))
	var hint string
	if m.drillLoading && m.drillRequestKind == playlistRequestPlay {
		hint = "  " + m.spinner.View() + " " + styles.QueueItemMuted.Render("Loading "+provider.Clean(m.drillPlaylist.Name)+"…")
	} else {
		hint = styles.QueueItemMuted.Render("  b/esc back · enter open · P play · tab queue · shift+tab next")
	}
	return title + hint + "\n" + lipgloss.NewStyle().Foreground(styles.ColorMuted).Render(strings.Repeat("─", max(1, m.width)))
}

func (m *LibraryModel) loadingText() string {
	switch m.selectedSection {
	case sectionSongs:
		return "Loading songs…"
	case sectionAlbums:
		return "Loading albums…"
	case sectionArtists:
		return "Loading artists…"
	case sectionPlaylists:
		return "Loading playlists…"
	default:
		return "Loading…"
	}
}

func (m *LibraryModel) emptyText() string {
	switch m.selectedSection {
	case sectionSongs:
		return "No songs found"
	case sectionAlbums:
		return "No albums found"
	case sectionArtists:
		return "No artists found"
	case sectionPlaylists:
		return "No playlists found"
	default:
		return "No items found"
	}
}

func sectionTitle(section librarySection) string {
	switch section {
	case sectionSongs:
		return "Songs"
	case sectionAlbums:
		return "Albums"
	case sectionArtists:
		return "Artists"
	case sectionPlaylists:
		return "Playlists"
	default:
		return "Library"
	}
}

func buildLibraryAlbums(tracks []provider.Track) []trackGroup {
	groups := make([]trackGroup, 0)
	index := make(map[string]int, len(tracks))
	for _, track := range tracks {
		title := track.Album
		if title == "" {
			title = "Unknown Album"
		}
		key := track.Artist + "\x00" + title
		if i, ok := index[key]; ok {
			groups[i].tracks = append(groups[i].tracks, track)
			continue
		}
		index[key] = len(groups)
		groups = append(groups, trackGroup{title: title, desc: track.Artist, tracks: []provider.Track{track}})
	}
	// Library songs arrive sorted by title, so put each album back in
	// disc and track order. The sort is stable, so an album with no numbers
	// keeps the order it arrived in.
	for i := range groups {
		slices.SortStableFunc(groups[i].tracks, func(a, b provider.Track) int {
			return cmp.Or(cmp.Compare(a.DiscNumber, b.DiscNumber), cmp.Compare(a.TrackNumber, b.TrackNumber))
		})
	}
	return groups
}

func buildLibraryArtists(tracks []provider.Track) []trackGroup {
	groups := make([]trackGroup, 0)
	index := make(map[string]int, len(tracks))
	for _, track := range tracks {
		title := track.Artist
		if title == "" {
			title = "Unknown Artist"
		}
		if i, ok := index[title]; ok {
			groups[i].tracks = append(groups[i].tracks, track)
			continue
		}
		index[title] = len(groups)
		groups = append(groups, trackGroup{title: title, desc: fmt.Sprintf("%d tracks", 1), tracks: []provider.Track{track}})
	}
	for i := range groups {
		groups[i].desc = fmt.Sprintf("%d tracks", len(groups[i].tracks))
	}
	return groups
}

type sectionItem struct{ section librarySection }

func (s sectionItem) Title() string       { return sectionTitle(s.section) }
func (s sectionItem) Description() string { return "enter to browse" }
func (s sectionItem) FilterValue() string { return s.Title() }

type albumItem struct{ group trackGroup }

func (a albumItem) Title() string       { return a.group.title }
func (a albumItem) Description() string { return a.group.desc }
func (a albumItem) FilterValue() string { return a.group.title + " " + a.group.desc }

type artistItem struct{ group trackGroup }

func (a artistItem) Title() string       { return a.group.title }
func (a artistItem) Description() string { return a.group.desc }
func (a artistItem) FilterValue() string { return a.group.title }

type playlistItem provider.Playlist

func (p playlistItem) Title() string { return p.Name }
func (p playlistItem) Description() string {
	if p.TrackCount > 0 {
		return fmt.Sprintf("%d tracks", p.TrackCount)
	}
	return "playlist · enter to browse"
}
func (p playlistItem) FilterValue() string { return p.Name }

type trackListItem struct{ t provider.Track }

func (i trackListItem) Title() string       { return i.t.Title }
func (i trackListItem) Description() string { return fmt.Sprintf("%s — %s", i.t.Artist, i.t.Album) }
func (i trackListItem) FilterValue() string { return i.t.Title + " " + i.t.Artist }
