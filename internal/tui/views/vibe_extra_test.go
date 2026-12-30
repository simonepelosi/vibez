package views

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestVibe_PickerBlurResetAndHelpers(t *testing.T) {
	// closestOptionIdx covers both negative and positive diffs.
	if idx := closestOptionIdx(0.50); idx != 2 {
		t.Fatalf("closestOptionIdx(0.50) = %d, want 2", idx)
	}
	if idx := closestOptionIdx(0.95); idx != 0 {
		t.Fatalf("closestOptionIdx(0.95) = %d, want 0", idx)
	}

	v := NewVibe()
	if v.PickerActive() || v.IsAnimating() {
		t.Fatal("fresh vibe must not have picker active or be animating")
	}

	// BackendEmoji keyword and default fallback, Backend/Usage accessors, BackendBadge empty/keyword/truncated.
	if got := BackendEmoji("keyword"); got != "⌕" {
		t.Fatalf("BackendEmoji(keyword) = %q, want ⌕", got)
	}
	if got := BackendEmoji("unknown-backend"); got != "✦" {
		t.Fatalf("BackendEmoji(unknown) = %q, want ✦", got)
	}
	if v.BackendBadge() != "" {
		t.Fatal("empty backend badge must be empty")
	}
	v.SetBackend("keyword")
	if v.Backend() != "keyword" || v.BackendBadge() != "" {
		t.Fatalf("keyword backend=%q badge=%q", v.Backend(), v.BackendBadge())
	}
	v.SetBackend("ollama:super-long-model-name-over-twenty-four-runes")
	if badge := v.BackendBadge(); !strings.HasSuffix(badge, "…") {
		t.Fatalf("long BackendBadge = %q, want truncated with ellipsis", badge)
	}
	v.SetUsage("100 tok")
	if v.Usage() != "100 tok" {
		t.Fatalf("Usage() = %q, want '100 tok'", v.Usage())
	}

	// Blur in vibeInputting with discovery inactive -> vibeIdle; with discovery active -> vibeDiscovery.
	v.Focus()
	v.Blur()
	if v.state != vibeIdle {
		t.Fatalf("Blur without discovery: state=%v, want vibeIdle", v.state)
	}
	v.SetDiscovery(DiscoveryInfo{Active: true, SeedArtist: "A", SeedTitle: "S", Similarity: 0.95})
	v.Focus()
	v.Blur()
	if v.state != vibeDiscovery {
		t.Fatalf("Blur with discovery: state=%v, want vibeDiscovery", v.state)
	}

	// SetResultWithSummary while discovery is active stays in vibeDiscovery.
	v.SetResultWithSummary(3, "great mix", nil)
	if v.state != vibeDiscovery {
		t.Fatalf("SetResultWithSummary during discovery: state=%v, want vibeDiscovery", v.state)
	}

	// IsAnimating during discovery refilling and searching.
	v.SetDiscovery(DiscoveryInfo{Active: true, Refilling: true})
	if !v.IsAnimating() {
		t.Fatal("expected IsAnimating() true while discovery refilling")
	}
	v.SetSearching()
	if !v.IsAnimating() {
		t.Fatal("expected IsAnimating() true while searching")
	}

	// ShowPicker is a no-op while searching.
	v.ShowPicker(0.5)
	if v.PickerActive() {
		t.Fatal("ShowPicker must be a no-op while searching")
	}

	// Reset clears everything back to vibeIdle.
	v.Reset()
	if v.state != vibeIdle || v.DiscoveryActive() || v.usage != "" || v.explanation != "" {
		t.Fatalf("Reset did not clear vibe state: %+v", v)
	}

	// HidePicker no-op when not active, and active -> vibeIdle.
	v.HidePicker()
	v.ShowPicker(0.5)
	if !v.PickerActive() {
		t.Fatal("ShowPicker should open picker")
	}
	v.HidePicker()
	if v.PickerActive() || v.state != vibeIdle {
		t.Fatal("HidePicker should close picker to vibeIdle")
	}
}

func TestVibe_InputEdgeKeysPickerUpdateAndSelectRow(t *testing.T) {
	v := NewVibe()

	// vibeInputting: ctrl-modified text and text sanitizing to empty return nil.
	v.Focus()
	if cmd := v.Update(tea.KeyPressMsg{Code: 'a', Text: "a", Mod: tea.ModCtrl}); cmd != nil {
		t.Fatal("ctrl-modified text in vibeInputting must return nil")
	}
	if cmd := v.Update(tea.KeyPressMsg{Text: "\u202e"}); cmd != nil {
		t.Fatal("unsafe text sanitizing to empty must return nil")
	}
	v.Blur()

	// SelectPickerAtRow when picker inactive -> nil; selectPickerOption out-of-range -> nil.
	if cmd := v.SelectPickerAtRow(2); cmd != nil {
		t.Fatal("SelectPickerAtRow when inactive must return nil")
	}
	if cmd := v.selectPickerOption(-1); cmd != nil {
		t.Fatal("selectPickerOption(-1) must return nil")
	}

	// Open picker and test non-key msg, navigation, esc, enter, and SelectPickerAtRow.
	v.ShowPicker(0.50) // pickerIdx = 2
	if cmd := v.Update(tea.PasteMsg{Content: "ignored"}); cmd != nil {
		t.Fatal("non-key msg in picker must return nil")
	}
	v.Update(tea.KeyPressMsg{Text: "up"})
	if v.pickerIdx != 1 {
		t.Fatalf("picker up: idx=%d, want 1", v.pickerIdx)
	}
	v.Update(tea.KeyPressMsg{Text: "down"})
	if v.pickerIdx != 2 {
		t.Fatalf("picker down: idx=%d, want 2", v.pickerIdx)
	}
	// Render picker Lines()
	pickerLines := v.Lines(60, 12, 0)
	if len(pickerLines) != 12 || !strings.Contains(strings.Join(pickerLines, "\n"), "select metric:") {
		t.Fatalf("unexpected picker Lines:\n%s", strings.Join(pickerLines, "\n"))
	}

	// Out of range row -> nil; valid row -> emits DiscoveryMetricSelectedMsg.
	if cmd := v.SelectPickerAtRow(0); cmd != nil {
		t.Fatal("SelectPickerAtRow(0) must return nil")
	}
	if cmd := v.SelectPickerAtRow(99); cmd != nil {
		t.Fatal("SelectPickerAtRow(99) must return nil")
	}
	cmd := v.SelectPickerAtRow(2)
	if cmd == nil {
		t.Fatal("SelectPickerAtRow(2) returned nil")
	}
	if msg, ok := cmd().(DiscoveryMetricSelectedMsg); !ok || msg.Similarity != discoveryOptions[0].similarity {
		t.Fatalf("SelectPickerAtRow(2) msg = %+v", msg)
	}

	// Re-open picker and select via Enter, then re-open and cancel via esc.
	v.ShowPicker(0.75)
	cmd = v.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("picker enter returned nil")
	}
	if _, ok := cmd().(DiscoveryMetricSelectedMsg); !ok {
		t.Fatal("picker enter did not emit DiscoveryMetricSelectedMsg")
	}

	v.ShowPicker(0.75)
	v.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if v.PickerActive() || v.state != vibeIdle {
		t.Fatal("esc in picker should return to vibeIdle")
	}
}

func TestVibe_LinesEdgeCasesAndDiscoveryModes(t *testing.T) {
	v := NewVibe()
	if lines := v.Lines(60, 0, 0); lines != nil {
		t.Fatalf("Lines(h=0) = %v, want nil", lines)
	}

	// similarityBar >= 0.9 ("same artist") and >= 0.25 ("exploring")
	_, label := similarityBar(0.95, 10)
	if label != "same artist" {
		t.Fatalf("similarityBar(0.95) label = %q, want 'same artist'", label)
	}
	_, exploring := similarityBar(0.30, 10)
	if exploring != "exploring" {
		t.Fatalf("similarityBar(0.30) label = %q, want 'exploring'", exploring)
	}

	// vibeDiscovery with Discovered > 0, AutoMode=true, Drift=true, and Source fitting in width.
	v.SetDiscovery(DiscoveryInfo{
		Active:     true,
		SeedArtist: "Boards of Canada",
		SeedTitle:  "Roygbiv",
		Similarity: 0.95,
		Refilling:  false,
		AutoMode:   true,
		Drift:      true,
		Discovered: 4,
		Source:     "Apple similar",
	})
	lines := v.Lines(60, 12, 0)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "+4 queued") || !strings.Contains(joined, "auto · drift") || !strings.Contains(joined, "Apple similar") {
		t.Fatalf("discovery Lines missing expected details:\n%s", joined)
	}
}
