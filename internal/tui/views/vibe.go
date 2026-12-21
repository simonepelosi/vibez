package views

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/simone-vibes/vibez/internal/tui/styles"
)

// VibeQueryMsg is dispatched as a Cmd when the user submits a vibe description.
// The model handles it: calls the vibe agent, searches the provider, appends
// results to the queue, then calls SetResult().
type VibeQueryMsg struct{ Query string }

type vibeState int

const (
	vibeIdle            vibeState = iota // waiting for user to press v
	vibeInputting                        // text input active
	vibeSearching                        // search in progress
	vibeDone                             // tracks added to queue
	vibeError                            // search returned no results / error
	vibeDiscovery                        // discovery mode is active
	vibeDiscoveryPicker                  // metric selection picker is open
)

// DiscoveryInfo carries the discovery-mode display data set by the model.
type DiscoveryInfo struct {
	Active     bool
	SeedArtist string
	SeedTitle  string
	Similarity float64 // 0.0=very different, 1.0=very similar
	Refilling  bool    // background search in progress
	AutoMode   bool    // true = continuous auto-refill; false = one-shot
	Count      int     // songs per discovery cycle
	Source     string  // human-readable provenance of last refill (e.g. "Apple similar · Last.fm")
	Discovered int     // total tracks queued in this discovery session
	Drift      bool    // true when adaptive seed drift is enabled
}

// DiscoveryMetricSelectedMsg is dispatched when the user picks a similarity
// level in the discovery picker. The model handles it to store the selection.
type DiscoveryMetricSelectedMsg struct{ Similarity float64 }

// discoveryOption is one entry in the metric picker.
type discoveryOption struct {
	label      string
	similarity float64
}

var discoveryOptions = []discoveryOption{
	{"same artist", 0.95},
	{"similar artists", 0.75},
	{"same genre", 0.50},
	{"exploring", 0.30},
	{"pure discovery", 0.10},
}

// closestOptionIdx returns the index of the option whose similarity is nearest
// to the given value — used to pre-select the right row when opening the picker.
func closestOptionIdx(similarity float64) int {
	best, bestDiff := 0, 1.0
	for i, opt := range discoveryOptions {
		d := opt.similarity - similarity
		if d < 0 {
			d = -d
		}
		if d < bestDiff {
			bestDiff = d
			best = i
		}
	}
	return best
}

type vibeLinesCacheKey struct {
	valid       bool
	w, h        int
	bearIdx     int
	state       vibeState
	lastQ       string
	added       int
	explanation string
	usage       string
	errStr      string
	discovery   DiscoveryInfo
	pickerIdx   int
	placeholder string
	themeGen    uint64
}

// VibeModel drives the interactive vibe panel (right split of the bottom area).
type VibeModel struct {
	state       vibeState
	input       textinput.Model
	lastQ       string // last submitted query
	added       int    // tracks added on last successful search
	explanation string // optional curator explanation from VibePlan
	backend     string // active planner backend badge (e.g. "ollama:qwen3" or "")
	usage       string // formatted token usage from last VibePlan (e.g. "384 tok (290↑ 94↓)")
	errStr      string // error message from last search
	discovery   DiscoveryInfo
	pickerIdx   int // selected row in the metric picker

	linesCacheKey vibeLinesCacheKey
	linesCache    []string
}

const vibeMaxRunes = 80

func NewVibe() *VibeModel {
	ti := textinput.New()
	ti.Placeholder = "late night coding, gym, rainy day…"
	ti.CharLimit = vibeMaxRunes
	ti.Prompt = ""
	return &VibeModel{input: ti}
}

// Focus activates text input so the user can type a vibe description.
// It is a no-op while a search is in progress.
func (v *VibeModel) Focus() {
	if v.state == vibeSearching {
		return
	}
	v.state = vibeInputting
	v.input.SetValue("")
	v.input.Focus()
}

// Blur leaves input or metric-picker focus so keyboard shortcuts return to the main view.
func (v *VibeModel) Blur() {
	v.input.Blur()
	if v.state == vibeInputting || v.state == vibeDiscoveryPicker {
		if v.discovery.Active {
			v.state = vibeDiscovery
		} else {
			v.state = vibeIdle
		}
	}
}

// ShowPicker opens the similarity metric picker, pre-selecting the option
// closest to currentSimilarity. No-op while a search is in progress.
func (v *VibeModel) ShowPicker(currentSimilarity float64) {
	if v.state == vibeSearching {
		return
	}
	v.pickerIdx = closestOptionIdx(currentSimilarity)
	v.state = vibeDiscoveryPicker
	v.input.Blur()
}

// HidePicker closes the picker and returns to idle. No-op if not in picker state.
func (v *VibeModel) HidePicker() {
	if v.state == vibeDiscoveryPicker {
		v.state = vibeIdle
	}
}

// PickerActive reports whether the metric picker is currently open.
func (v *VibeModel) PickerActive() bool { return v.state == vibeDiscoveryPicker }

// IsFocused reports whether the vibe panel is capturing keyboard input.
func (v *VibeModel) IsFocused() bool { return v.state == vibeInputting }

// SetSearching transitions the panel to the searching state.
// Called by the model immediately after receiving VibeQueryMsg.
func (v *VibeModel) SetSearching() {
	v.state = vibeSearching
	v.usage = ""
	v.input.Blur()
}

// BackendEmoji returns a single-cell geometric/technical glyph for the given
// planner backend identifier (guaranteed 1 terminal column wide across all terminals).
func BackendEmoji(backend string) string {
	b := strings.ToLower(strings.TrimSpace(backend))
	if idx := strings.IndexByte(b, ':'); idx >= 0 {
		b = b[:idx]
	}
	switch b {
	case "omp", "oh-my-pi", "ohmypi":
		return "π"
	case "ollama", "llamacpp", "llama.cpp", "llama-server", "llama-cpp":
		return "◉"
	case "lmstudio":
		return "◈"
	case "apple-fm", "applefm", "foundationmodels", "foundation-models":
		return "⌘"
	case "claude":
		return "✳"
	case "gemini", "gemini-acp":
		return "✦"
	case "codex", "codex-acp", "openai":
		return "⎔"
	case "copilot":
		return "❖"
	case "opencode", "opencode-acp", "local":
		return "⟡"
	case "llm":
		return "◇"
	case "keyword":
		return "⌕"
	default:
		return "✦"
	}
}

// SetBackend sets the planner backend badge displayed in the Vibe header.
func (v *VibeModel) SetBackend(backend string) {
	v.backend = string(SanitizeSingleLineInput(backend, 32, true))
}

// Backend returns the currently configured planner backend badge.
func (v *VibeModel) Backend() string { return v.backend }

// SetUsage sets the formatted token usage summary displayed on completion.
func (v *VibeModel) SetUsage(usage string) {
	v.usage = string(SanitizeSingleLineInput(usage, 40, true))
}

// Usage returns the formatted token usage summary from the last Vibe search.
func (v *VibeModel) Usage() string { return v.usage }

// SetResult transitions to done or error.
// Called by the model after the provider search completes.
func (v *VibeModel) SetResult(n int, err error) {
	v.SetResultWithSummary(n, "", err)
}

// SetResultWithSummary transitions to done or error and stores an optional
// curator explanation from the VibePlan.
func (v *VibeModel) SetResultWithSummary(n int, explanation string, err error) {
	if err != nil {
		v.state = vibeError
		v.errStr = err.Error()
		v.explanation = ""
		v.usage = ""
	} else {
		if v.discovery.Active {
			v.state = vibeDiscovery
		} else {
			v.state = vibeDone
		}
		v.added = n
		v.explanation = string(SanitizeSingleLineInput(explanation, vibeMaxRunes, true))
	}
}

// SetDiscovery updates the discovery-mode display and switches state accordingly.
func (v *VibeModel) SetDiscovery(info DiscoveryInfo) {
	v.discovery = info
	if info.Active {
		if v.state != vibeSearching && v.state != vibeDiscoveryPicker {
			v.state = vibeDiscovery
		}
		v.input.Blur()
	} else if v.state == vibeDiscovery {
		v.state = vibeIdle
	}
}

// DiscoveryActive reports whether discovery mode is currently active.
func (v *VibeModel) DiscoveryActive() bool { return v.discovery.Active }

// Reset clears session vibe query summaries, discovery info, and errors.
func (v *VibeModel) Reset() {
	v.state = vibeIdle
	v.input.Blur()
	v.input.SetValue("")
	v.lastQ = ""
	v.added = 0
	v.explanation = ""
	v.usage = ""
	v.errStr = ""
	v.discovery = DiscoveryInfo{}
	v.pickerIdx = 0
}

// Update processes keyboard and paste input when the vibe panel is focused
// (vibeInputting) or when the metric picker is open (vibeDiscoveryPicker).
// Returns a Cmd that dispatches VibeQueryMsg or DiscoveryMetricSelectedMsg.
// All other key/paste events are forwarded to the bubbles textinput.
func (v *VibeModel) Update(msg tea.Msg) tea.Cmd {
	switch v.state {
	case vibeInputting:
		switch km := msg.(type) {
		case tea.PasteMsg:
			clean := string(SanitizeSingleLineInput(km.Content, vibeMaxRunes, true))
			if clean == "" {
				return nil
			}
			var cmd tea.Cmd
			v.input, cmd = v.input.Update(tea.PasteMsg{Content: clean})
			return cmd
		case tea.KeyPressMsg:
			switch km.String() {
			case "enter":
				q := strings.TrimSpace(string(SanitizeSingleLineInput(v.input.Value(), vibeMaxRunes, true)))
				if q == "" {
					return nil
				}
				v.lastQ = q
				v.state = vibeSearching
				v.input.Blur()
				return func() tea.Msg { return VibeQueryMsg{Query: q} }
			case "esc":
				v.state = vibeIdle
				v.input.Blur()
				v.input.SetValue("")
				return nil
			}
			if km.Text != "" {
				if km.Mod&tea.ModCtrl != 0 {
					return nil
				}
				km.Text = string(SanitizeSingleLineInput(km.Text, vibeMaxRunes, false))
				if km.Text == "" {
					return nil
				}
			}
			var cmd tea.Cmd
			v.input, cmd = v.input.Update(km)
			return cmd
		default:
			return nil
		}

	case vibeDiscoveryPicker:
		km, ok := msg.(tea.KeyPressMsg)
		if !ok {
			return nil
		}
		switch km.String() {
		case "up", "k":
			if v.pickerIdx > 0 {
				v.pickerIdx--
			}
		case "down", "j":
			if v.pickerIdx < len(discoveryOptions)-1 {
				v.pickerIdx++
			}
		case "enter":
			return v.selectPickerOption(v.pickerIdx)
		case "d", "esc":
			v.state = vibeIdle
		}
	}
	return nil
}

// SelectPickerAtRow chooses a discovery similarity option matching visual row
// index inside Lines() when the metric picker is active.
func (v *VibeModel) SelectPickerAtRow(row int) tea.Cmd {
	if v.state != vibeDiscoveryPicker {
		return nil
	}
	idx := row - 2
	if idx < 0 || idx >= len(discoveryOptions) {
		return nil
	}
	return v.selectPickerOption(idx)
}

// BackendBadge returns the planner backend emoji and name (or "" for keyword/empty)
// so card headers can show the active planner without duplicating inside the body.
func (v *VibeModel) BackendBadge() string {
	if v.backend == "" || v.backend == "keyword" {
		return ""
	}
	b := v.backend
	if runes := []rune(b); len(runes) > 24 {
		b = string(runes[:23]) + "…"
	}
	return BackendEmoji(v.backend) + " " + b
}

func (v *VibeModel) selectPickerOption(idx int) tea.Cmd {
	if idx < 0 || idx >= len(discoveryOptions) {
		return nil
	}
	opt := discoveryOptions[idx]
	v.pickerIdx = idx
	v.state = vibeIdle
	return func() tea.Msg { return DiscoveryMetricSelectedMsg{Similarity: opt.similarity} }
}

// similarityBar returns a styled block-progress bar and a label for the similarity value.
// The bar interpolates from blue (adventurous/different) to purple (similar/focused).
func similarityBar(similarity float64, barWidth int) (string, string) {
	similarity = max(0.0, min(1.0, similarity))
	barWidth = max(1, barWidth)
	filled := max(0, min(int(similarity*float64(barWidth)), barWidth))

	// Colour of the filled portion: blue at 0.0 → purple at 1.0
	barColor := styles.LerpColor(styles.ColorProgress, styles.ColorPrimary, similarity)
	barStyle := lipgloss.NewStyle().Foreground(barColor)
	bgStyle := lipgloss.NewStyle().Foreground(styles.ColorSurface)

	bar := barStyle.Render(strings.Repeat("█", filled)) +
		bgStyle.Render(strings.Repeat("░", barWidth-filled))

	var label string
	switch {
	case similarity >= 0.9:
		label = "same artist"
	case similarity >= 0.7:
		label = "similar artists"
	case similarity >= 0.5:
		label = "same genre"
	case similarity >= 0.25:
		label = "exploring"
	default:
		label = "pure discovery"
	}
	return bar, label
}

// Lines returns the vibe panel content as exactly h lines each visually ≤ w chars wide.
func (v *VibeModel) IsAnimating() bool {
	return v.state == vibeSearching || (v.state == vibeDiscovery && v.discovery.Refilling)
}

var vibeThinkFrames = [4]string{"ʕ•ᴥ•ʔ", "ʕ·ᴥ·ʔ", "ʕ˘ᴥ˘ʔ", "ʕ^ᴥ^ʔ"}

func (v *VibeModel) Lines(w, h, step int) []string {
	if h <= 0 {
		return nil
	}

	bearIdx := 0
	if v.state != vibeDiscoveryPicker && v.state != vibeError {
		bearIdx = (step / 10) % len(vibeThinkFrames)
	}

	canCache := v.state != vibeInputting
	var cacheKey vibeLinesCacheKey
	if canCache {
		cacheKey = vibeLinesCacheKey{
			valid:       true,
			w:           w,
			h:           h,
			bearIdx:     bearIdx,
			state:       v.state,
			lastQ:       v.lastQ,
			added:       v.added,
			explanation: v.explanation,
			usage:       v.usage,
			errStr:      v.errStr,
			discovery:   v.discovery,
			pickerIdx:   v.pickerIdx,
			placeholder: v.input.Placeholder,
			themeGen:    styles.ThemeGen(),
		}
		if v.linesCacheKey == cacheKey && len(v.linesCache) == h {
			return v.linesCache[:h:h]
		}
	}

	accent := styles.NowPlayingArtist
	keySt := styles.KeyName
	muted := styles.QueueItemMuted
	primary := styles.Playing
	errSt := lipgloss.NewStyle().Foreground(styles.ColorError)

	bear := styles.BearStyle.Render(vibeThinkFrames[bearIdx])

	v.input.SetWidth(max(w-4, 10))

	clip := func(s string, maxLen int) string {
		if maxLen <= 0 {
			maxLen = max(w-4, 1)
		}
		runes := []rune(s)
		if len(runes) <= maxLen {
			return s
		}
		if maxLen <= 1 {
			return "…"
		}
		return string(runes[:maxLen-1]) + "…"
	}

	var lines []string
	switch v.state {
	case vibeDiscoveryPicker:
		lines = []string{accent.Render("select metric:"), ""}
		for i, opt := range discoveryOptions {
			prefix := "  "
			nameStyle := muted
			if i == v.pickerIdx {
				prefix = accent.Render("▶ ")
				nameStyle = primary
			}
			lines = append(lines, prefix+nameStyle.Render(opt.label))
		}
		lines = append(lines,
			"",
			keySt.Render("↑↓")+muted.Render(" navigate")+
				"  "+keySt.Render("Enter")+muted.Render(" select")+
				"  "+keySt.Render("esc")+muted.Render(" cancel"),
		)

	case vibeDiscovery:
		d := v.discovery
		barW := max(w-20, 6)
		bar, simLabel := similarityBar(d.Similarity, barW)
		pct := fmt.Sprintf("%.0f%%", d.Similarity*100)

		// Label colour follows the bar gradient.
		labelColor := styles.LerpColor(styles.ColorProgress, styles.ColorPrimary, d.Similarity)
		labelStyle := lipgloss.NewStyle().Foreground(labelColor)

		bearStatus := bear + " "
		switch {
		case d.Refilling:
			bearStatus += primary.Render("queuing next…")
		case d.Discovered > 0:
			bearStatus += muted.Render(fmt.Sprintf("listening… · +%d queued", d.Discovered))
		default:
			bearStatus += muted.Render("listening…")
		}

		var modeStr string
		if d.AutoMode {
			modeLabel := "auto"
			if d.Drift {
				modeLabel += " · drift"
			}
			modeStr = muted.Render("Mode  ") + accent.Render(modeLabel)
		} else {
			modeStr = muted.Render("Mode  ") + accent.Render(fmt.Sprintf("%d song", d.Count))
			if d.Count != 1 {
				modeStr += accent.Render("s")
			}
		}
		if d.Source != "" {
			avail := w - 4 - lipgloss.Width(modeStr) - 3
			if avail >= 8 {
				modeStr += muted.Render(" · " + clip(d.Source, avail))
			}
		}

		lines = []string{
			accent.Render(clip(d.SeedArtist, w-4)),
			muted.Render(clip(d.SeedTitle, w-4)),
			"",
			muted.Render("Metric") + "  " + bar + "  " + labelStyle.Render(pct),
			muted.Render("       ") + labelStyle.Render(simLabel),
			modeStr,
			"",
			bearStatus,
			"",
			keySt.Render("+") + muted.Render(" similar") +
				"  " + keySt.Render("-") + muted.Render(" diff") +
				"  " + keySt.Render("D") + muted.Render(" drift") +
				"  " + keySt.Render("d") + muted.Render(" stop"),
		}

	case vibeIdle:
		lines = []string{
			muted.Render("describe your vibe:"),
			accent.Render("❯ ") + accent.Render(v.input.Placeholder),
			"",
			bear + " " + muted.Render("press ") + keySt.Render("v") + muted.Render(" to start"),
			"",
			keySt.Render(":discover") + muted.Render(" start"),
		}

	case vibeInputting:
		lines = []string{
			accent.Render("describe your vibe:"),
			accent.Render("❯ ") + v.input.View(),
			"",
			bear + " " + muted.Render("listening…"),
			"",
			keySt.Render("Enter") + muted.Render(" search") +
				"  " + keySt.Render("esc") + muted.Render(" cancel"),
		}

	case vibeSearching:
		lines = []string{
			muted.Render(`"` + clip(v.lastQ, 0) + `"`),
			"",
			bear + " " + primary.Render("searching…"),
			"",
			muted.Render("adding tracks to your queue…"),
		}

	case vibeDone:
		suffix := "s"
		if v.added == 1 {
			suffix = ""
		}
		doneText := primary.Render(fmt.Sprintf("✓ added %d track%s", v.added, suffix))
		if v.usage != "" {
			u := v.usage
			if w < 48 {
				if idx := strings.Index(u, " ("); idx > 0 {
					u = u[:idx]
				}
			}
			doneText += muted.Render(" · " + clip(u, max(w-24, 10)))
		}
		summaryLine := ""
		if v.explanation != "" && !strings.EqualFold(v.explanation, v.lastQ) {
			summaryLine = muted.Render(clip(v.explanation, 0))
		}
		lines = []string{
			muted.Render(`"` + clip(v.lastQ, 0) + `"`),
			summaryLine,
			bear + " " + doneText,
			"",
			keySt.Render("v") + muted.Render(" new vibe") +
				"  " + keySt.Render("d") + muted.Render(" set metric"),
		}

	case vibeError:
		lines = []string{
			muted.Render(`"` + clip(v.lastQ, 0) + `"`),
			"",
			styles.BearStyle.Render("ʕ-ᴥ-ʔ") + " " + errSt.Render("no results"),
			"",
			keySt.Render("v") + muted.Render(" try again") +
				"  " + keySt.Render("d") + muted.Render(" set metric"),
		}
	}

	if v.state != vibeDiscoveryPicker && h >= len(lines)+2 {
		lines = append([]string{""}, lines...)
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	out := lines[:h:h]
	if canCache {
		v.linesCacheKey = cacheKey
		v.linesCache = out
	}
	return out
}
