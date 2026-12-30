# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

---

## [Unreleased]

## [2.8.1] — 2026-12-30

### Fixed
- **Repeated plays of the same song were only scrobbled once to Last.fm (#359)** — `Scrobbler.Update` now tracks `player.State.PlayID` alongside track title and artist (matching the Apple Music play activity reporter and desktop notifications), so consecutive replays and `repeat-one` loops send a fresh Now Playing update, scrobble each play that crosses the threshold independently, and no longer accumulate partial listens across separate plays while still ignoring pauses (thanks to `@ianswope`).

## [2.8.0] — 2026-12-30

### Added
- **Full-screen Now Playing view (`:art full`, #356, refs #353)** — fills the terminal window with the Now Playing card, rendering a large static cover alongside track metadata, progress bar, and transport controls without changing the saved `:art` config setting. Press `esc` (or click the Home tab / run `:art full` or `:art`) to leave; opening panels, search, the command palette, Vibe input, or the Discovery metric picker temporarily restores the normal layout and returns to full screen when closed, while keyboard and mouse handlers ignore the hidden Queue/Vibe cards while full screen is active (thanks to `@ianswope`).

### Changed
- **Readable PR benchmark summary comments (#357)** — replaced the raw multi-table `benchstat` text dump in PR comments with compact Markdown tables generated from `benchstat -format csv` (`.github/scripts/format_benchstat.py`), highlighting only notable changes up front and collapsing full per-package tables and raw `benchstat` output into `<details>` sections.

## [2.7.2] — 2026-12-30

### Fixed
- **macOS local player reset volume to 100% on track changes (#346)** — applies the player's current volume and mute state to each new CoreAudio audio queue before starting playback so saved startup volume takes effect on the first track and muting persists across tracks (thanks to `@ianswope`).
- **Shuffle ignored in local mode on Linux and macOS (#347)** — replaced the separate Linux and macOS local player queues with the shared shuffle-aware queue used on Windows so toggling shuffle randomizes track order (thanks to `@ianswope`).
- **TUI froze while queueing Discovery, radio, and Vibe tracks (#348)** — passes the track metadata the TUI already has directly to the player instead of passing IDs alone and triggering synchronous network lookups inside Bubble Tea's `Update` loop (thanks to `@ianswope`).
- **Local player shuffle and repeat changes were not broadcast on Linux and macOS (#350)** — `SetShuffle` and `SetRepeat` now emit an immediate state update (carrying the live playback position on Linux) so the TUI and listeners reflect mode toggles even while stopped or paused (thanks to `@ianswope`).
- **Tracks queued right after "play now" could be wiped (#351)** — passes the TUI's existing track metadata for catalog tracks (while keeping ID-only catalog resolution for library songs) and clones queue slices passed to async commands so subsequent queue edits are not lost or aliased (thanks to `@ianswope`).
- **Seeking while paused did not update the position on Linux local playback (#352)** — `Seek` now broadcasts the updated playback position immediately while paused so the progress bar reflects the seek and repeated arrow-key seeks advance cumulatively (thanks to `@ianswope`).
- **Slow track or playlist lookups could overwrite newer queue changes (#355)** — tracks queue replacements and clears with a monotonic generation counter (`player.ErrQueueChanged`) across `LoadQueue`, `SetPlaylist`, `SetQueueTracks`, `ClearQueue`/`RestoreQueue`, and `addTracks` so newer actions win over late lookups, computes MCP `play_next` insertion positions atomically via `InsertNext` after lookup, avoids redundant track lookups for MCP catalog playlists, and suppresses superseded `ErrQueueChanged` errors in the TUI (thanks to `@ianswope`).
- **Local MP3 duration could read as `0:00` (#349)** — `readMP3Duration` now seeks back to the beginning of the file (`Seek(0, io.SeekStart)`) after probing file size so MP3 headers and Xing/VBRI/CBR durations are parsed accurately (verified by `@ianswope`).

### Changed
- **Full test coverage, isolated tests, and CI coverage & benchmark gates (#349)** — expanded unit test coverage across all Go packages and the Cloudflare Worker token broker to 100% with isolated seams (avoiding real browser launches, OS notifications, audio output, or user config mutations during tests), added CI coverage gates (`>= 99.5%` on Linux/macOS/Windows Go suites and `100%` on the Worker), and added automated before/after `benchstat` PR benchmark summaries (thanks to `@ianswope` for review).

## [2.7.1] — 2026-12-29

### Fixed
- **Unavailable tracks could be dropped or double-skipped in the TUI (#340)** — `waitForState` no longer coalesces away state updates carrying a skipped track ID, error, or log line, and the `CONTENT_RESTRICTED` handler only calls `Next()` when the player hasn't already advanced past the unavailable track, ensuring restricted songs are removed from the queue and blacklisted for Discovery/radio without skipping a playable track or stopping at the end of the queue (thanks to `@ianswope`).
- **Moving queued tracks down with `J` desynced the player queue (#341)** — removed the off-by-one decrement for downward moves in `MoveInQueue` across the browserless, Linux, and macOS players so the player queue matches the TUI index (matching Windows; thanks to `@ianswope`).
- **Crash when removing the currently playing track with Discovery or radio active (#342)** — the Discovery and radio auto-refill checks now wait until a track is actually playing instead of dereferencing a `nil` current track after removal (thanks to `@ianswope`).
- **Linux local player reported 0% volume and ignored startup volume (#343)** — tracks and reports actual GStreamer volume changes on Linux starting from 100% (rather than reporting 0% and snapping volume-up to 5% or unmute to 0%), initializes the macOS local player at 100%, and reads the player's initial volume at TUI startup when no volume is saved in config (thanks to `@ianswope`).

## [2.7.0] — 2026-12-29

### Added
- **Signed and notarized macOS release binaries (#339, closes #241)** — official `darwin/amd64` and `darwin/arm64` release builds are now code-signed with a Developer ID Application certificate, Hardened Runtime (`com.apple.security.cs.disable-library-validation` so Google's Widevine CDM loads cleanly), and notarized with Apple via `xcrun notarytool` before packaging and provenance attestation. Documented `codesign --verify --strict --check-notarization -R=notarized --verbose=2 ./vibez` verification in `README.md` (thanks to `@ianswope` for real-hardware macOS 27.3 verification and catching the `spctl` CLI check).

### Performance
- **Lower steady-state TUI CPU and allocations (#328, #329, #336)** — throttles `glowTick` from 10 Hz to 1 Hz while the terminal window is unfocused (90% fewer wakeups/renders while keeping side-by-side / second-monitor animations alive and snapping back to 10 Hz on refocus), quantizes hero card & progress-bar cache keys by displayed second and filled cells (-55.7% `View()` ns/op and -68.8% allocs on 250 ms position ticks), and shifts `debugLog` in-place to prevent backing-array churn and stale string retention.
- **Faster player fan-out, Widevine decryption, and GStreamer EQ (#330, #334, #335)** — deduplicates `Broadcast.Send` per-subscriber slice allocations (-85% allocs/op) with adaptive browserless position polling (`500ms` default, `250ms` while the Lyrics panel is open), reuses a lock-free scratch buffer inside Widevine `Host11Impl::Allocate` (0 per-frame C++ allocs/zero-fills, -40% ns/op on 1 KB AAC frames), and adds a lock-free flat-EQ bypass (`-95.5%` probe CPU), cached audio caps, and compact active-band DSP loop (`-46.6%` with 3 active bands) in GStreamer.
- **Faster, leaner local FLAC scanning and hybrid matching (#331, #332)** — parses FLAC `STREAMINFO` duration and `VORBIS_COMMENT` metadata in a single forward pass while seeking straight past embedded `PICTURE` payloads (`10×` faster and `348×` less RAM on FLAC files with embedded artwork), and replaces duplicated `provider.Track` maps in `local.Matcher` with compact indexed `[]matchEntry` chains (`-67.9%` index RAM, `-64.5%` ISRC lookup latency).
- **Lower Apple Music memory footprint & faster cover art loading (#333, #337, #338)** — actively evicts expired Apple library caches via independent per-cache TTL timers, compacts paginated fetches in-place, interns repeated artist/album/artwork/genre strings (`-24.6%` fetch bytes), requests `256×256` artwork directly from Apple's CDN (turning `art.Downsample` into a zero-copy no-op), and caps session-lifetime `ratings`, `skipped`, and `equivIDs` maps at 4,096 entries (thanks to `@ianswope` for reviewing and stress-testing the entire series).

## [2.6.1] — 2026-12-28

### Fixed
- **Clearing the queue and quitting immediately could re-save the old queue (#326)** — `SaveQueue` now skips writing when the TUI's queue is already empty, preventing a fast `c` + `ctrl+c` (or IPC clear + quit) from closing the player before its asynchronous `ClearQueue` runs and persisting the cleared queue back to disk (thanks to `@ianswope`).

## [2.6.0] — 2026-12-28

### Added
- **Session queue persistence & `:restore` command (#322, closes #321)** — saves the active Apple Music queue, current track, playback position, shuffle, and repeat settings to a private `0600` timestamped file under `sessions/` next to `config.json` when vibez exits (including on `SIGTERM` and `SIGHUP` when closing the terminal). Run `:restore` to bring the last session's queue back paused where you left off without starting playback until you press `space`; closing with an empty queue preserves the saved session, while clearing the queue (`c` or IPC) or running `:logout` removes it (thanks to `@ianswope`).

### Fixed
- **MPRIS `Position` frozen during playback on Linux (#324, closes #323)** — updates the MPRIS `Position` property on every flush instead of only on track, status, or seek changes so clients polling `Position` (such as `playerctl position`) stay in sync without emitting extra D-Bus signals (thanks to `@chechil99` for reporting and `@ianswope` for the fix).
- **GStreamer local-file resume starting from `0:00` (#322)** — retries an immediate `Seek` after `PlayURI` once the GStreamer pipeline finishes opening the file (up to 1s), ensuring resumed hybrid local files seek cleanly to their saved timestamp on Linux (thanks to `@ianswope`).

## [2.5.1] — 2026-12-26

### Fixed
- **Selecting Track 1 in a Library playlist under shuffle played a random song instead (#319, closes #318)** — pressing `Enter` on any track inside a Library playlist, album, artist, or Songs list now always starts playback on that explicitly chosen track (`FromTop: false`), keeping earlier tracks in the shuffled queue when selecting Track `N` with shuffle enabled while preserving sequential playback from Track `N` onwards with shuffle off (thanks to `@jbilac` for reporting and `@ianswope` for review).

### Added
- **Direct whole-collection playback (`P`) in Library (#319)** — press `P` on any Library playlist, album, or artist (or inside a track list) to play the entire collection as a unit, preserving the random-first-track behavior under shuffle from #299 while scoping the `P play all` status-bar hint away from the top-level section picker.

## [2.5.0] — 2026-12-22

### Added
- **Discovery v2 multi-source recommendation engine (`internal/discovery`, #316)** — replaces the static artist-pool fallback with real similarity blending across Apple Music catalog relationships (`GetSongArtistID`, `GetSimilarArtists`, `GetArtistTopSongs`, 1st/2nd-hop expansion, Track Stations, and Discovery Station/Feed), Last.fm's public read-only similarity & tag graph (`track.getSimilar`, `artist.getSimilar`, `track.getTopTags`, `tag.getTopTracks`; disable with `"discovery_lastfm": false`, never called in `--local` or `--demo`), optional fast on-device AI rescue (`apple-fm`/`ollama`/`lmstudio`/`llamacpp`), bounded `SessionCache`, consensus scoring, independent sub-timeouts so slow external sources never starve fallback queries, and offline `--local` library scoring by artist, genre, era, variety, and recency.
- **Discovery lookahead queue, adaptive drift & live `f`/`x` feedback (#316)** — auto-mode discovery now preserves the existing queue until results arrive (dropping only the snapshotted old tail while keeping tracks manually queued mid-search), uses `QueueIndex()` for duplicate entries, buffers 4 tracks ahead (`AutoRefillThreshold = 2`), cancels and debounces rapid `+`/`-` adjustments, backs off retries on outages and resets on the next track, adds adaptive seed drift (`D` / `:discover drift`) and `:discover refresh`, surfaces source/count/drift telemetry in the panel, enforces artist diversity and strict title+artist matching with whole-word edition-only deduplication and cover/karaoke filtering, lifts `x` dislike bans on undo (even while stopped), handles multi-artist collaborations without banning `"Unknown Artist"`, and reverts drifted seeds on dislike (thanks to `@ianswope` for the thorough review).

## [2.4.0] — 2026-12-21

### Added
- **macOS Apple FoundationModels planner & warm ACP session pool for Vibe Mode (#312, refs #215)** — adds the `apple-fm` on-device Vibe planner on macOS 26+ Apple Silicon via an embedded Swift `FoundationModels` helper compiled on demand into a private cache (strictly local, auto-detected in `"auto"` mode after local HTTP runtimes with zero-latency fallback), plus an opt-in warm idle-reaped ACP (Agent Client Protocol) JSON-RPC session pool (`"vibe_acp": true`) supporting `gemini`, `opencode`, and sandboxed `codex-acp` (with isolated `config.toml` disabling MCP/tools/web search, `session/close` cleanup, bounded worker recycling, and non-blocking pool shutdown; thanks to `@ianswope` for review).
- **MCP server (`vibez mcp`) & opt-in local control IPC (#313, closes #215)** — adds a Model Context Protocol stdio server (`vibez mcp`) backed by an opt-in authenticated local control transport (`--mcp-ipc` or `"mcp_ipc": true`) using a `0600` Unix domain socket with `SO_PEERCRED`/`LOCAL_PEERCRED` verification (Linux/macOS) or a per-user SDDL Windows named pipe with server SID check plus a 256-bit per-session bearer token. Exposes 7 tools (`vibez_get_state`, `vibez_search`, `vibez_list_playlists`, `vibez_get_playlist_tracks`, `vibez_play_tracks`, `vibez_queue_tracks`, `vibez_control`) across Apple Music, `--local`, and `--demo` modes with live TUI queue sync and catalog `pl.*` playlist resolution (thanks to `@ianswope` for review).
- **Standalone opt-in desktop track-change notifications (#314)** — adds `--notifications` / `"desktop_notifications": true` for debounced, sanitized OS toast notifications on track transitions, independent of MPRIS/SMTC media widgets: Linux D-Bus `org.freedesktop.Notifications` with `replaces_id` deduplication and `GetCapabilities` `body-markup` escaping, macOS native `osascript` notifications with safe argv passing, and Windows Toast notifications via the registered Windows PowerShell AUMID with XML-escaped `ToastGeneric` payloads (thanks to `@ianswope` for review).

## [2.3.10] — 2026-12-21

### Fixed
- **Apple Music plays missing from the Recently Played shelf (#308, refs #298)** — play activity events now include the source album, playlist, or station (`container-type`, `container-ids`, and `feature-name`, matching MusicKit JS v3) tracked per queue entry across search, feed, library playlists, station radio refills, and duplicate/moved queue items, while skipping internal `vibez:` IDs such as favorites (thanks to `@ianswope`).
- **Consecutive plays of the same track reported as one session (#310)** — tracks a monotonic `PlayID` in player state so repeating or re-playing the same song starts a new `PLAY_START`/`PLAY_END` session instead of merging into the previous one (thanks to `@ianswope`).
- **Unavailable tracks looping under repeat or shuffle (#309)** — tracks failed IDs for the duration of an automatic skip chain so `repeat-one` moves past unavailable songs, `repeat-all` wraps at most once to find a playable track and stops if none are playable, mid-chain shuffle resets don't revisit earlier failures, and fresh manual plays still start clean with the repeat setting preserved (thanks to `@ianswope`).

## [2.3.9] — 2026-12-17

### Added
- **Plays reported to Apple Music (#298)** — since `v2.0.0` nothing reported plays, so Recently Played, Replay and the recommendations never heard about anything played in vibez. A new reporter sends the same play activity events MusicKit JS did (`PLAY_START` when a song starts, `PLAY_END` with the position and reason when it pauses, ends or is replaced, and on exit) to Apple's play activity service, using the existing developer and user tokens, and never follows a redirect. A song cut short by another is reported as a different item being selected, not as a skip. Turn it off with `"listening_history": false`.

## [2.3.8] — 2026-12-17

### Fixed
- **Withdrawn library songs silently skipped on playback (#303, #304)** — when Apple re-issues a release under new catalog IDs, library entries keep the old `playParams.catalogId` and fail `webPlayback` with `failureType 3076`. `vibez` now resolves the current playable catalog equivalent via `/v1/catalog/{sf}/songs?filter[equivalents]={old}` (guarded by `±5s` duration matching, preferring matching `ContentRating` and closest duration), retries once, caches working replacements for the session (cleared on re-login), and backfills metadata for tracks queued by library ID alone. `webPlayback` unavailability errors now also surface sanitized `failureType` and `customerMessage` details in debug logs (fixes #297, thanks to `@squirrelchew` for the report and `@ianswope` for the investigation and fix).
- **Shuffle mode repeating tracks and never ending a pass (#300)** — tracks which songs have played in the current shuffle pass so each track plays once per pass without repeating or re-picking the current track; stops at the end of the queue when repeat is off, and opens a fresh pass under repeat-all without replaying the last track first (thanks to `@ianswope`).
- **Starting a collection with shuffle on always playing track 1 first (#299)** — when opening a playlist, album, search result, or feed item from the top with shuffle enabled, moves a random track to the front of the queue before handing it to the player while leaving explicit mid-list selections and radio stations untouched (fixes #296, thanks to `@ThatAlphaPigeon` for the report and `@ianswope` for the fix).

### Security
- **Go 1.26.12 minimum toolchain (#301)** — requires Go `1.26.12` to fix reachable `net/http` standard-library CVEs (`GO-2026-7052`, `GO-2026-7051`, `GO-2026-7049`; thanks to `@ianswope`).

### Documentation
- **Release download verification guide (#302)** — adds `checksums.txt` (`sha256sum` / `shasum` / `Get-FileHash`) and GitHub build provenance attestation (`gh attestation verify`) instructions to `README.md` (refs #241, thanks to `@ianswope`).

## [2.3.7] — 2026-12-07

### Fixed
- **Click that focuses the terminal window also activating the UI element under the cursor (#294)** — enables terminal focus reporting (`View.ReportFocus`) and tracks `tea.FocusMsg` / `tea.BlurMsg`, so `handleMouse` drops a left click that arrives while the terminal is blurred or within 150 ms of regaining focus (wheel and keys are untouched, and terminals that don't report focus keep the previous behavior). A click dropped before its trailing `FocusMsg` no longer opens a second grace window that would swallow the next click, and keys/pastes clear any pending focus-click state if a `FocusMsg` goes missing (fixes #264, thanks to `@squirrelchew` for the report and for testing on GNOME Terminal, and `@ianswope` for the fix).

## [2.3.6] — 2026-12-03

### Fixed
- **Linux release binaries requiring `x86-64-v3` (AVX2) and `GLIBC_2.38` since `v2.0.7` (#291)** — pins the Linux release and dev-build runners to `ubuntu-24.04` with explicit `GOAMD64=v1` / `-march=x86-64` flags and adds a post-build ELF `.note.gnu.property` guard (`scripts/check-linux-isa.sh`), restoring compatibility on pre-Haswell x86-64 CPUs (e.g. ThinkPad X220/T420) as well as Debian 12 and Ubuntu 22.04 (fixes #290, thanks to `@gescoach935` for the hardware clue and `@ianswope` for verifying release assets).
- **Lyrics randomly failing to load on some songs (#292)** — switches LRCLIB search fallback to the lightweight `/api/v2/search` + `/api/get/{id}` flow (with a 4 MiB legacy `/api/search` fallback) so large YAML `lyricsfile` payloads no longer truncate at 1 MiB, prefers `hasWordSync` candidates on duration ties, identifies `vibez` in `User-Agent`, honors `429`/`503` `Retry-After` headers without firing extra search requests on transient failures, and distinguishes genuine `ErrNotFound` from temporary errors in the TUI so reopening the lyrics panel (`y`) retries automatically (fixes #289, thanks to `@amir7912k` for reporting and `@ianswope` for live API verification and `hasWordSync` feedback).

## [2.3.5] — 2026-11-27

### Fixed
- **iCloud-uploaded `.m4a` tracks restarting every ~35–40 s (#287)** — stops `streamRawUpload`'s `stallTimer` immediately after upstream response headers and after each `Read`, re-arming it right before the next `Read`, so downstream backpressure (`w.Write` / `Flush` waiting on GStreamer or loopback TCP buffers) and paused playback no longer cancel healthy upstream downloads (fixes #286, thanks to `@Doghouse-Mike` for the root-cause report and `@ianswope` for review).

## [2.3.4] — 2026-11-24

### Added
- **Optional `reduced_motion` config setting (#284)** — setting `"reduced_motion": true` in `config.json` disables continuous 10 Hz glow ticks during steady playback to lower CPU wakeups and battery drain while keeping loading and search spinners active.

### Performance
- **TUI render caching, zero idle wakeups, HLS buffer pooling, and local scan string interning (#284)** — replaces per-frame `currentLayoutThemeSig()` property lookups with a monotonic `styles.ThemeGen()` counter, splits top-bar caching into static tabs vs. animated brand, caches pre-padded rows for the Hero card, Queue/Vibe split panels, and Status dock, replaces `strings.Split` height clamping with zero-alloc `clampLines`, switches the 1s error-expiry poll to an on-demand deadline-tracked `errTick` (0 idle wakeups/s; thanks to `@ianswope` for review feedback on shorter-banner replacement), pools MP4 sample-parsing scratch, raw/AAC segment buffers, and `cdm.DecryptScratch` in `StreamServer`, and interns repeated `Artist`/`Album`/`Genres`/`LocalFormat` strings during local library scans (`BenchmarkModelView`: `40.5 µs` / `79 allocs` → `8.6 µs` / `2 allocs`; `DecryptSegmentBatchInto`: `6.3 µs` / `20 B/op`).

## [2.3.3] — 2026-11-23

### Fixed
- **Album art downloads failing since `v2.2.2` due to HTTP/2 ALPN mismatch (#281)** — sets `ForceAttemptHTTP2 = true` in `netguard.NewSafeRoundTripper` (whenever `base == nil` or `base.TLSNextProto == nil`) and in `art.NewSafeHTTPClient`, preventing `Transport.Clone()` from advertising ALPN `"h2"` while Go's HTTP/1.x parser rejects Apple's `*.mzstatic.com` HTTP/2 `SETTINGS` frames (fixes #276, thanks to `@jiangtaoc`).
- **GStreamer callback teardown & E2E destroy check (#280)** — drops buffered callbacks immediately once `Destroy()` closes `p.stop` in `gst.Player.callbackLoop` and fixes the `destroyed` flag ordering in `TestNativeSinkNonFiniteControlsAndRapidDestroy`.

## [2.3.2] — 2026-11-23

### Fixed
- **Widevine CDM auto-download CRX3 ID & Library nil-provider panic (#278)** — fixes byte 9 of `widevineCRXID` (`0x33` → `0xd9`, matching `oimompecagnajdejgnnjijobebaeigek`) so automatic Widevine CDM downloads pass CRX3 signature verification again when no local browser CDM is installed, and guards `LibraryModel`'s track/playlist loaders against a `nil` provider when the audio engine fails to start (fixes #277, thanks to `@rhydlewis`).

## [2.3.1] — 2026-11-21

### Fixed
- **`:rescan` UI freeze across platforms (#274)** — moves initial `HybridStatusMsg` and `[hybrid] scanning <dir>…` emissions inside the background scan goroutine in `hybridCoordinator.triggerScan` (and handles unset-`music_dir` status updates inline inside `Model.executeCommand`) so invoking `:rescan` from Bubble Tea's `Update` loop never calls `Program.Send` synchronously on the unbuffered event channel (fixes #270 freeze reported on `v2.3.0`, thanks to `@squirrelchew`).

## [2.3.0] — 2026-11-21

### Added
- **Apple Music personal & Discovery stations in Feed (#266)** — surfaces Apple Music `stations` recommendations alongside albums and playlists (with early `/me/recommendations` pagination stop once stations are found and `/me/stations/next-tracks/...` continuous queue refill), adds the personal-station fallback with `[feed]` diagnostics, and stops active radio refills cleanly when playing a non-station Feed item (#265; thanks to `@squirrelchew` and `@ianswope`).
- **TUI hybrid status indicator, 30s progress logs, and `:rescan` (#272)** — surfaces live `--hybrid` state in the `Now Playing` header (`hybrid: scanning…`, `hybrid: <N> tracks`, `hybrid: rescanning (<N>)`, `hybrid: no dir`, `hybrid: scan failed`), emits `[hybrid] scanning <dir>…` on startup, missing-`music_dir` warnings, and 30-second walk/tag `%` completion heartbeats (`ScanProgress` / `NewMatcherProgress`), and adds `:rescan` to rebuild the local lossless matcher in the background without resetting the active queue, radio, or playback position (#270).

### Fixed
- **Mid-stream error recovery & stale prefetch refresh (#269)** — stops the sink and clears staged next-track URIs on active stream/sink failures, performs bounded recovery and manual `Play()` resume at the saved playback position via `?start_seg=N` (or `Seek` for local `--hybrid` files), refreshes paused/prefetched streams older than 15 minutes (`Play()`, `Next()`, `handleStreamStart`), cleans up failed staged prefetches, and raises GStreamer socket `SO_RCVTIMEO` (`30s` connect/headers, `45s` `fdsrc` stream) so `StreamServer` diagnostics surface cleanly (#263).

### Documentation
- **Hybrid playback setup & command reference (#271, #272)** — clarifies DRM-free lossless format requirements (vs. FairPlay `.movpkg`/`.frag` caches), tag-based matching, per-run `--hybrid` vs. persistent `config.json` setup, `:rescan`, Now Playing status labels, and `:debug-logs` progress output in `README.md` (#270).

## [2.2.3] — 2026-11-19

### Fixed
- **Interactive `:login` / `:auth` deadlock and banner ordering (#262, #267)** — registers interactive login attempts synchronously while moving browser auth and `Program.Send` off Bubble Tea's `Update` loop into a queued `tea.Cmd` (cancelling queued logins if `:logout` runs first; fixes #260, thanks to `@hiKareeem`), and suppresses the `"Session expired..."` banner on explicit `:login`/`:auth` and stale `SessionExpiredMsg` deliveries after `:logout`.

## [2.2.2] — 2026-11-17

### Security
- **Centralized SSRF, proxy-aware transport, and transition-prefix hardening (#254)** — introduces `internal/netguard` across album-art fetches, Widevine/playback license clients, Discord RPC, MPRIS, and Windows SMTC to enforce public `https://` redirect checks, zone/loopback/private/CGNAT dial controls via `NewSafeRoundTripper` (while honoring explicitly configured `HTTP_PROXY`/`HTTPS_PROXY`/SOCKS proxies and resolved TUN fake-IP `198.18.0.0/15` + public-embedded DNS64 `64:ff9b::/96`), and literal-URL blocking.
- **Widevine CDM path validation, macOS AudioQueue lifetime, and C++ FFI bounds (#255)** — validates Widevine CDM directories, ownership/non-world-writable permissions, and non-symlink regular binaries (`cdm/path_check*`), surfaces startup progress/docs notices when `VIBEZ_CDM_PATH` overrides (such as symlinks) are skipped, hardens macOS `AudioQueue`/CoreAudio callbacks, and adds bounds checks across the C++ CDM bridge and Windows/Darwin sinks.
- **GStreamer plugin sandboxing, local path verification, and broadcast safety (#256)** — sandboxes GStreamer plugin scanning/loading, strengthens regular-file verification across Linux/macOS/Windows (`openVerifiedRegularDiskHandle` inspecting Windows reparse tags so only `IO_REPARSE_TAG_SYMLINK` / `IO_REPARSE_TAG_MOUNT_POINT` are blocked while allowing non-symlink reparse points such as OneDrive cloud placeholders), and serializes CoreAudio/`player.Broadcast` access.
- **Provider parsing bounds, synchronized config state, and Apple/Last.fm hardening (#257)** — preflights OGG/Vorbis picture block sizes before allocation (`provider/local`), protects `Config` mutable preferences with `stateMu sync.RWMutex` across `config`, `cmd`, and `internal/tui`, and hardens Apple provider catalog/playback parsing alongside Last.fm parameter/error bounds.
- **Vibe CLI sandboxes and release/installer/worker supply-chain controls (#259)** — isolates Vibe CLI agent invocations in hermetic temporary directories with scrubbed environments, drops removed Copilot CLI flags (`--no-remote`, `--no-remote-export`), and tightens workflow pin/attestation rules, Flatpak manifest permissions, Makefile build flags, installer checks, and token broker worker validation.

### Fixed
- **TUI `:logout`/`:login` state teardown, listener continuity, and concurrent auth coordination (#258)** — completes queue/panel/cache teardown on `:logout`, fences stale pre-logout async search/feed/lyrics/vibe responses without wedging active radio refills across background `SessionRestoredMsg`, preserves `waitForState` listening across logout/login cycles, and coordinates concurrent startup vs. interactive `:login` via `reauthCoordinator`.

## [2.2.1] — 2026-11-16

### Security
- **Playback pipeline, native audio sinks, and GStreamer hardening (#247)** — restricts GStreamer URIs to `https://` and loopback (`127.0.0.1` / `::1`), bounds `vibez_aac_parse_chain` adapter growth, synchronizes `GST_PAD_STREAM_LOCK` and CGO callback teardown across Linux GStreamer, macOS Core Audio, and Windows Media Foundation/`waveOut`, rejects relative/device/symlink/directory paths in `verifyRegularAudioPath` (`FILE_TYPE_DISK` on Windows), hardens `player.Broadcast` against leaked subscribers, and sanitizes `NaN`/`Inf` audio and EQ inputs.
- **Widevine CDM, C++ bridge, streamer, and ISO BMFF/CENC parser hardening (#248)** — enforces absolute non-world-writable regular paths and ELF/Mach-O/PE magic checks for CDM binaries, validates CRX3 publisher proofs (`widevineCRXID`), manifest redirect allowlists, and streaming SHA-512 checksums, drains/retires `Host11Impl` callbacks safely on teardown, eliminates `trackStream` LRU/warmup data races, bounds non-seekable `.m4a` upload streaming (`streamRawUpload`), and replaces raw pattern scans with structural MP4 box walking.
- **Local provider, scan cache, duration/ISRC matching, and terminal sanitization (#249)** — wraps `dhowden/tag` parsing with panic recovery, a 32 MiB read limit, and FLAC metadata validation, hardens the incremental scan cache with full 256-bit SHA-256 keys, path/permission/format verification, and metadata sanitization, enforces unique tag agreement in ISRC matching, caps recursive MP4 box walking, scrubs invalid UTF-8 and combining-mark DoS after ANSI stripping, and sanitizes scan notices.
- **Desktop IPC (MPRIS, Windows SMTC, Discord) hardening (#250)** — restricts MPRIS/SMTC artwork URLs to public `https://` endpoints (blocking SSRF), prevents integer overflow/underflow on seek events and volume control, serializes MPRIS property updates and hardens SMTC `GetMessageW`/WinRT teardown, verifies Discord named pipe owner and server process user SIDs on Windows, and fails closed on non-Windows platforms without peer credential checks.
- **Apple provider, self-updater, installer asset integrity, and CI rulesets (#251)** — prevents out-of-bounds pagination slice allocation in `initPaginatedPage` when `meta.total` is underreported, unifies strict HTTPS/no-userinfo/no-traversal URL checks in the updater, installs `.desktop` and `logo.png` directly from the SHA-256-verified release archive in `scripts/install.sh` instead of fetching from `main`, and aligns `.github/rulesets` required status checks.
- **Credentials concurrency, session logout teardown, license SSRF, TUI bounds, and Vibe CLI hardening (#252)** — protects Apple/Last.fm config tokens with `tokenMu sync.RWMutex` and lock-safe persistence, adds `LoginWithContext` cancellation and full `:logout` teardown/reauth suppression, restricts FairPlay/Widevine license URLs to `*.apple.com` and strips sensitive headers across redirects, enforces `VibePrivacy == "local-only"` in both backend detection and `:vibe <backend>`, moves `gemini`/`copilot` prompts onto `stdin` with string-aware JSON extraction, and guards TUI narrow-width rendering against negative slice/repeat bounds.

### Fixed
- **Windows Media Foundation initialization & gapless fallback (#247)** — keeps `MFStartup` initialized once per process (`ensureMfStartup`) to prevent `mfplat.dll` teardown races across sequential playback sessions and shares the `fallbackWaveOutPCM16` path across initial and gapless audio device reopens.

## [2.2.0] — 2026-11-15

### Added
- **Modern card-based TUI redesign with zero-jitter layout (#243)** — replaces the legacy boxed layout with a dedicated card renderer (`internal/tui/layout.go`) featuring a unified 3-zone top bar (`ʕ·ᴥ·ʔ ♪ vibez`, centered color-coded clickable navigation tabs for `Home`, `l Library`, `q Queue`, `y Lyrics`, `F Feed`, `e EQ`, `/ Search`, and `? About`, plus live volume/memory telemetry), a rounded Hero Now Playing card, responsive split/full bottom cards, and unified theme styling across `default`, `dracula`, `gruvbox`, and `nord`.
- **Keyboard-first Hero controls & single-cell geometric AI badges (#243)** — removes pointer clutter from the Hero transport bar with a geometrically centered `⏸  Playing` / `▶  Paused ` badge and breathing spacing row, warm amber-gold (`ColorAccentWarm`) shortcut keys, and crisp 1-column BMP geometric symbols for Vibe backends (`π omp`, `✳ claude`, `✦ gemini`, `⎔ codex`, `❖ copilot`, `◉ ollama`/`llamacpp`, `◈ lmstudio`, `⌘ apple-fm`, `⟡ opencode`, `◇ llm`, `⌕ keyword`).
- **Apple Music auth overhaul, modern login page & `:login` / `:logout` (#244)** — makes startup session verification non-blocking when cached tokens and storefront exist (avoiding slow or failing launches on flaky networks), adds clear expired developer vs. user token diagnostics (`vibez auth status`), introduces `:login` and `:logout` TUI commands with automatic `500ms → 120s` re-auth backoff and library reload, and revamps `web/login.html` with CSP/popup-blocker guidance, `navigator.userActivation` awareness, `?state=` URL/referrer scrubbing, automatic closing of the Apple Music popup via `win.close()`, and a manual `media-user-token` paste fallback for SSH/headless setups.
- **Vibe Mode per-request LLM token usage telemetry (#245)** — tracks exact token counts from Ollama (`prompt_eval_count` / `eval_count`), OpenAI-compatible APIs (`usage.*`), and structured CLI outputs, with a deterministic `~N tok (in↑ out↓)` estimate fallback for text-only CLI agents (0 for `keyword`), displayed inline in the Vibe card (`✓ added N tracks · 384 tok (290↑ 94↓)`, compacting cleanly on narrow widths) and in `[vibe]` `:debug-logs`.
- **Go benchmark suite & CI security gates** — adds Go benchmarks (`BenchmarkModelView`, `BenchmarkRenderHalfBlocks`, `BenchmarkRenderDithered`, `BenchmarkEQView`, `BenchmarkRenderProgressBar`, `BenchmarkMakeADTSHeader`) and CI workflows for `govulncheck`, `-race` tests, `actionlint`, and fuzz smoke tests.

### Changed
- **2× faster TUI rendering & end-to-end runtime performance overhaul** — eliminates per-cell style allocations and redundant layout recalculations, caches Hero/card borders/top bar/EQ/lyrics views, downsamples artwork covers to 256 px with LRU caching, 2×2 dither sampling, and async prefetch, gates idle animation tickers, caps Go heap spikes with a default 48 MiB `GOMEMLIMIT`, pools HTTP transports across Apple Music/license/Vibe/Last.fm, parallelizes `--local` / `--hybrid` metadata scanning with incremental caching, adds 1-segment HLS lookahead prefetch and C++ CDM batch decrypt scratch reuse, switches GStreamer to event-driven bus timed pop + loopback `vibezhttpsrc` audio-only flags, and uses MPRIS signals.
- **Toolchain & dependency security baseline** — updates minimum Go version to Go 1.26.11 and isolates `HOME`/`XDG_CONFIG_HOME` in TUI tests (`TestMain`) so test runs never touch user config.

### Fixed
- **Security audit hardening** — upgrades ANSI/BiDi terminal sanitization, enforces HTTPS/no-redirect SSRF guards on Apple Music and external requests, hardens Discord IPC peer checks, XDG/atomic asset writes, CGo CDM / native sink / GStreamer error sanitization, Windows FLAC ID3v2 bounds, and hermetic Vibe CLI sandboxing (explicit opt-in and omitting unset `--model` on `omp`).
- **Self-updater reliability & music-dir symlink handling** — synchronizes helper startup and retries Windows file-sharing violations during self-update, and preserves configured `music_dir` prefixes unless the root itself is a symlink.

## [2.1.0] — 2026-11-14

### Added
- **Hybrid local lossless playback in Apple Music queues (`--hybrid` / `hybrid_playback`)** — indexes lossless files (`.flac`, ALAC `.m4a`, `.wav`, `.aiff`/`.aif`) from `music_dir`, extracts ISRCs from Apple Music catalog responses and local file tags (with an unambiguous fallback on normalized artist + album + title + track number + ±2s duration tolerance), and transparently routes matched tracks in Apple Music queues to local lossless playback across Linux (GStreamer), macOS (Core Audio `ExtAudioFile` 32-bit float), and Windows (Media Foundation 32-bit float) while preserving catalog IDs, artwork, lyrics, Last.fm scrobbling, Discord RPC, and the active Now Playing format badge. Closes #217, refs #185.
- **32-bit float PCM pipeline and WAV playback on Windows** — upgrades the Windows local Media Foundation + `waveOut` sink (`sink_windows.cpp`) from hardcoded 16-bit integer PCM to negotiate 32-bit IEEE float (`MFAudioFormat_Float`) first, then native integer PCM (`16`/`24`/`32`-bit), then 16-bit PCM fallback at the file's native sample rate through the 10-band biquad equalizer, and adds `.wav` support to `--local` on Windows. Refs #185.
- **Hermetic `omp` and local CLI agent adapters + `:vibe` selector for Vibe Mode** — supports invoking installed CLI agents (**🥧 `omp`** in `~/.bun/bin` or `PATH` using its configured default model unless overridden, plus `claude`, `gemini`, `codex`, `copilot`, `opencode`, and `llm`) via explicit opt-in (`:vibe <backend>` or `"vibe_backend": "<cli>"`) in an isolated `0700` temporary directory with tools, extensions, hooks/MCP, and session persistence disabled, while keeping `"auto"` strictly on local HTTP runtimes (`Ollama`, `LM Studio`, custom `vibe_endpoint`) + `KeywordAgent`. Refs #215.

### Changed
- **Dependencies** — updates Go module dependencies (`bubbletea/v2` `v2.1.1`, `bubbles/v2` `v2.2.1`, `lipgloss/v2` `v2.1.0`, `x/sys` `v0.50.0`, `godbus/dbus/v5` `v5.2.4`, `go-winio` `v0.6.4`, and indirect modules). Refs #224.
- **Community chat** — adds a Matrix chat badge (`#vibez-player:matrix.org`) to `README.md`.

### Fixed
- **GStreamer `playbin` preference and `avdemux_aiff` pad-race fix** — prefers `playbin` (with `playbin3` fallback) on Linux to prevent `uridecodebin3`/`decodebin3` `GST_FLOW_FLUSHING` multiqueue stalls and gapless transition races, and emits unsupported-AIFF errors deterministically on `avdemux_aiff` `no-more-pads`.
- **"Suggest Less" feedback and auto-skip** — pressing `x` (and `f`) now displays an immediate confirmation in the status bar across both standard and `:art` views (`✓ ⊘ Suggest Less`, `✓ ♥ Favorited`), and automatically advances to the next track (`p.Next()`) once Apple Music persists a `RatingDisliked` rating for the currently playing track. Refs #216.
- **Vibe local LLM planner timeout, prompt budget, and fallback telemetry** — raises `vibe.DefaultPlanTimeout` from 10s to 30s (with customizable `"vibe_timeout"` in `config.json`), keeps `runVibeSearch` aligned at `planTimeout + 15s`, compacts the planner system prompt (`up to 6` `seed_tracks`, `1 to 2` `search_queries`, `3-6 word` explanation) to reduce local token generation latency, and logs planner progress (`[vibe] planning ...`), active backend, and fallback reasons (`[vibe] fallback to keyword (...)`) in `:debug-logs`. Refs #215.

## [2.0.8] — 2026-11-12

### Added
- **On-device local LLM planner, catalog grounding resolver, and immediate playback for Vibe Mode** — introduces `vibe.Planner`, `vibe.VibePlan`, and `vibe.ResolvePlan` with automatic detection of local on-device HTTP runtimes (`Ollama` on `127.0.0.1:11434`, `LM Studio` on `127.0.0.1:1234`, `llama.cpp` on `127.0.0.1:8080`, or a custom `vibe_endpoint` in `config.json`), provider emoji badges (`🦙 Ollama`, `🧪 LM Studio`, `⚡ llama.cpp`, `🤖 Local AI`, `🔑 Keyword`), and zero-latency fallback to `KeywordAgent`. Grounds `(Artist, Title)` seed tracks against the active provider in parallel (filtering out unwanted karaoke/tribute covers and excluded artists), passes a compact local library index in `--local` mode, and starts playback immediately via `SetQueue` when the player is idle or when `action == "play_now"`. Refs #215, #220.
- **Jump between search result sections** — in Search (`/`), `ctrl+↓` / `ctrl+↑` (or `shift+↓` / `shift+↑`) move the cursor to the first item of the next / previous section (Tracks, Albums, Artists, Playlists), wrapping around, and scroll that section's header to the top. Reaching Albums no longer means scrolling past every track; the single-list layout and the Enter-plays-top-result flow are unchanged. Refs #203, #219.
- **"Suggest Less" on the current track** — press `x` to tell Apple Music to recommend the playing track less (the web player's *Suggest Less*, rating `-1`), or press it again to clear it. The now-playing indicator is now three-state (`♡` none, `♥` loved, `⊘` suggest less) and reflects the rating stored on Apple Music, so a disliked track no longer reads as merely "not loved". `provider.Provider` replaces `LoveSong(bool)` with `SetSongRating(provider.Rating)`, and `GetSongRating` returns a `provider.Rating`. Closes #216, refs #218.

## [2.0.7] — 2026-11-07

### Added
- **WAV and AIFF playback on Linux** — adds `.wav`, `.aiff`, and `.aif` support to `--local` on Linux via GStreamer (`wavparse` in `gst-plugins-good`, `aiffparse` in `gst-plugins-bad`, and 16-bit AIFF fallback via `gst-libav`'s `avdemux_aiff` with helpful missing-plugin hints). Refs #209.

### Fixed
- **Browserless shutdown UAF prevention, ghost-playback cancellation, and stream/CDM boundary hardening** — synchronizes `pollPosition`, `playTrack`, `scheduleNextPrefetch`, and `StreamServer` workers via `sync.WaitGroup` and lifecycle contexts (while keeping async segment-0 warm-up alive across `PrepareTrack`) so `Close()` drains all goroutines before destroying the native sink (`SinkHandle` `std::shared_ptr` on macOS) and Widevine CDM, cancels in-flight track loads via monotonic `playGen` on `ClearQueue`/`RemoveFromQueue` and fast-path `Next()`, handles load timeout without permanent loading hang, clamps `SetVolume` against `NaN`, bypasses 64 MiB segment cap for non-seekable M4A uploads, uses constant-time loopback token comparison, and bounds upstream HTTP timeouts, body sizes, and CGo/CDM slices. Closes #213, refs #214.
- **Vibe Agent word-boundary matching, negation handling, and input sanitization** — replaces raw substring matching in `KeywordAgent.Parse` with clause-aware token, multi-word phrase, and conservative plural/derivational stem scoring (so `"workout"` no longer matches `"work"` while `"late nights"`, `"relaxation"`, and `"danceable"` retain their moods), handles negations without leaking across clauses, fixes `ToSearchQuery` returning literal `"unknown"` and `morning` vs `party` collisions in `ToSearchQueries`, clones rule slices, and sanitizes ANSI/control/BiDi characters and Unicode spaces within bounded input limits. Closes #212, refs #208.
- **UTF-8 multi-byte input, bracketed paste, and terminal/BiDi input sanitization** — accepts multi-byte UTF-8 and `AltGr`/`Option` printable text across Search (`/`), Command (`:`), and Vibe (`v`) inputs, fixes rune-safe backspace and `Ctrl+W`/`Ctrl+U` editing in Command mode, handles bracketed paste (`tea.PasteMsg`), normalizes non-ASCII Unicode spaces (`U+00A0`, `U+3000`) while preserving `ZWNJ`/`ZWJ` (`U+200C`/`U+200D`), and strips ANSI escape sequences, C0/C1 controls, invalid UTF-8, and Unicode BiDi spoofing characters within bounded paste/input limits. Closes #211, refs #207.
- **Apple Music pagination caps, `429`/`5xx` retries, and credential boundary hardening** — steps parallel pagination offsets by `len(firstPage.Data)` instead of hardcoded `100` (preventing 25-item endpoints like `/v1/me/library/playlists` from dropping up to 75% of items), paginates `GetPlaylistTracks` 404 fallback `next` cursors, retries `429` (rewinding `req.GetBody`, including `LoveSong` `PUT` requests) and idempotent `502`/`503`/`504` responses with bounded `Retry-After` / exponential backoff, synchronizes and validates `storefront()` caching, and enforces same-origin `CheckRedirect` and `resolveURL` origin checks so `Music-User-Token` and `Authorization` never leave the Apple Music host. Closes #210, refs #206.
- **Preserve search query, results, and selection across reopening** — pressing `Enter` to play a track, album, or playlist or `Esc` to close search now keeps the current query, result list, scroll offset, selected item, and open artist view intact when reopening search with `/`, placing the input cursor at the end of the query (with a `Ctrl+U clear` hint in the search status bar to start fresh) and dropping stale out-of-order search responses. Closes #204, refs #203.

## [2.0.6] — 2026-10-27

### Added
- **iCloud-uploaded library track playback** — requests unencrypted library assets via `{"universalLibraryId": id, "isLibrary": true}` on `MZPlay.woa/wa/webPlayback` when a library song (`i.XXXX`) has no catalog equivalent, sniffs `.mp3` (with ID3v2 skip and Xing/Info/VBRI/CBR duration calculation) and `.m4a` formats, and streams 256 KiB byte-range segments through `StreamServer` with segment-0 warming, retry, and `start_seg` seeking. Closes #196, refs #199.
- **Catalog audio variants and active format badge in Now Playing** — requests `extend=audioVariants` on Apple Music catalog song endpoints (with automatic fallback on HTTP 400 and preservation across paginated `next` links) and displays the active output format alongside catalog capabilities (e.g. `AAC 256 (catalog: Hi-Res, Atmos)` for streaming, or `FLAC` / `WAV` / `MP3` for `--local` files). Refs #185, #200.
- **32-bit float PCM pipeline and WAV/AIFF playback on macOS** — upgrades both the macOS browserless Core Audio sink (`sink_darwin.cpp`) and local player (`player_darwin.go`) from 16-bit integer to 32-bit float (`kAudioFormatFlagsNativeFloatPacked`) at the file's native sample rate (up to 192 kHz) with duration-scaled buffers, and adds `.wav`, `.aiff`, and `.aif` support to `--local` on macOS. Refs #185, #201.

### Fixed
- **Square album art on terminals that report `0x0` pixel geometry at startup** — re-measures the terminal cell height/width aspect ratio (`artCellAsp`) on every `tea.WindowSizeMsg` so terminals launched alongside `vibez` (such as `foot`) update from the 2.0 fallback once the window is configured. Refs #202.
- **Scope AAC encoder priming trim to `.aac` streams** — applies the 2112-sample priming trim only to `.aac` URIs across Linux, macOS, and Windows sinks so uploaded `.mp3`/`.m4a` tracks and `--local` files keep their initial 48 ms intact. Refs #199.

## [2.0.5] — 2026-10-26

### Fixed
- **Rank `vibezaacparse` above GStreamer `aacparse` for ADTS streams** — prevents `aacparse`'s initial lost-sync mode from dropping early 23 ms frames when `souphttpsrc` reads end mid-header, while restricting `vibezaacparse` sink caps to `stream-format=adts` so local `.m4a` files (`stream-format=raw` from `qtdemux`) continue to play through `aacparse`/`avdec_aac`. Refs #195.
- **Embed Last.fm API credentials in release builds** — passes `LASTFM_API_KEY` and `LASTFM_API_SECRET` through `.github/workflows/release.yml` and `.goreleaser.yml` `-ldflags` across Linux, macOS, and Windows release archives so `vibez auth lastfm login` works out of the box on prebuilt releases. Closes #198.
- **Diagnostic logging for skipped / unmatched library tracks** — logs `[resolve]` and the underlying error in `[skip]` when a library track (`i.XXXX`, such as an iCloud uploaded track) has no Apple Music catalog equivalent. Refs #196, #197.

## [2.0.4] — 2026-10-23

### Added
- **Windows System Media Transport Controls (SMTC) integration** — publishes browserless playback metadata, artwork, status, and timeline to Windows SMTC via a hidden `WS_EX_TOOLWINDOW` on a dedicated STA thread (`ISystemMediaTransportControlsInterop::GetForWindow`), enabling hardware media keys, the Windows volume flyout, and desktop widgets such as YASB. Refs #194.
- **Native gapless track transitions and AAC priming trim on macOS and Windows** — implements `SetNextURI`, `OnStreamStart`, and 2112-sample AAC encoder priming trim across the macOS Core Audio (`AudioFileStream` + `AudioConverter` + `AudioQueue`) and Windows Media Foundation (`IMFSourceReader` + `waveOut`) sinks without closing or recreating the audio output device. Refs #191.
- **First-segment prefetching and automatic HLS segment retry** — asynchronously warms and caches decrypted HLS segment 0 during `PrepareTrack` for instant playback/seek-to-start, and retries transient CDN network/read errors and HTTP `408`/`429`/`5xx` segment responses with exponential backoff. Refs #189, #190.

### Fixed
- **Explicit GStreamer audio sink fallback without `autoaudiosink` and stricter ADTS sync** — falls back to `pipewiresink` → `pulsesink` → `alsasink` when `autoaudiosink` (`libgstautodetect` in `gst-plugins-good`) is not installed, and validates consecutive ADTS frame headers while resetting parser state across stream-start/segment events in `vibezaacparse`. Closes #188, refs #192.
- **Queue auto-advance at end of stream on Windows** — records the final `waveOut` device playback position before closing the device handle on EOS so `OnEOS` does not mistake natural track completion for a premature `0:00` EOS. Refs #193.

## [2.0.3] — 2026-10-22

### Fixed
- **Embedded GStreamer ADTS parser (`vibezaacparse`), HTTP loopback source (`vibezhttpsrc`), and 10-band biquad EQ on Linux** — registers built-in GStreamer fallback elements and DSP when `gstreamer1.0-plugins-good` (`gst-plugins-good` on Arch) is not installed, resolving `gst: Internal data stream error.` during AAC streaming and preserving the 10-band equalizer without external good-plugins dependencies. Closes #188.
- **Replay and Radio/Discovery auto-advance after queue completion** — reaching the end of the queue with `RepeatModeOff` now stops the sink, resets playback position to `0:00`, restarts from the beginning of the queue when pressing `Play`, and automatically starts the first newly appended track when Radio or Discovery refills an ended queue.

## [2.0.2] — 2026-10-22

### Fixed
- **Widevine `cenc` decryption failure (`decryption failed with status 4`) on full-sample encrypted streams** — `cdm_context_decrypt` assigned `input.subsamples` to a stack-local `cdm::SubsampleEntry` declared inside the `else` branch when `num_subsamples == 0`, leaving a dangling stack pointer at the `cdm11->Decrypt()` call site. Hoisted `default_subsample` to function scope so it outlives the `Decrypt()` call.

## [2.0.1] — 2026-10-22

### Fixed
- **Zero-silence gapless joins on Linux (GStreamer)** — trims the 2112 AAC encoder priming samples (~48 ms) from whole-track streams via a downstream segment pad probe on the audio filter and pulls subsequent gapless streams back by the accumulated trim offset, eliminating the ~50 ms priming gap across track transitions. Refs #180, #187.

## [2.0.0] — 2026-10-22

### Added
- **Gapless track transitions on the native browserless engine** — pre-prepares (`webPlayback` + Widevine license + HLS manifest) the next queue item in the background and stages it onto GStreamer `playbin3`/`playbin` via `about-to-finish` + `stream-start` URI handoff, achieving ~50 ms seamless joins without cycling pipeline state.
- **Cross-platform native audio sink E2E test suite** — exercises real loopback ADTS AAC streaming, 10-band equalizer DSP, volume control, position tracking, and EOS delivery on Linux (GStreamer), macOS (Core Audio), and Windows (Media Foundation).

### Changed
- **Browserless engine is now the sole playback engine across all platforms (BREAKING)** — made the native in-process Widevine CDM player the default and only Apple Music playback backend on Linux (GStreamer), macOS (Core Audio `AudioFileStream` + `AudioConverter` + `AudioQueue`), and Windows (Media Foundation `IMFSourceReader` + `waveOut`), with a 10-band equalizer on all three platforms.
- **Direct Apple Music sign-in without MusicKit JS** — `vibez login` now opens `https://authorize.music.apple.com/woa` directly and completes the JSON-RPC `postMessage` handshake without loading `musickit.js` from Apple's CDN.
- **Native Windows `--local` playback** — replaced the Chrome/Playwright local player on Windows with a native Media Foundation + `waveOut` sink and 10-band peaking biquad equalizer.

### Removed
- **Removed all browser, WebView, Playwright, and Node.js dependencies** — deleted `internal/player/cdp`, `internal/player/webkit`, `internal/player/web`, `internal/player/local/web`, `playwright-go`, `webview_go`, and `libwebkit2gtk-4.1-dev`. Runtime RAM usage drops from ~250 MB to ~15 MB across all platforms with zero external browser helper processes.

## [1.1.2] — 2026-10-21

### Added
- **Automatic Widevine CDM downloader mirroring Firefox** — Vibez now automatically fetches and extracts the official Google Widevine CDM component package directly from Google's CDN if no compatible browser is found on the system. Scans Firefox user profiles on both macOS and Linux for existing CDM installations. Eliminates any requirement to have Google Chrome or any browser installed on the system.
- **Browserless Apple Music playback on macOS via native Widevine CDM and Core Audio** — extends the browserless audio engine to macOS (Darwin). Uses `libwidevinecdm.dylib` from installed macOS browsers (Google Chrome, Brave, Microsoft Edge, Arc, Firefox) or user cache, combined with native Core Audio (`AudioFileStream` + `AudioQueue`) playback without requiring GStreamer or any external audio packages. Delivers identical low memory footprint (~15 MB) and sub-second startup on macOS.
- **Browserless Apple Music playback on Linux via in-process Widevine CDM and GStreamer** — completely eliminates the dependency on Google Chrome, Chromium, Playwright, and Node.js for Apple Music streaming on Linux. Apple's MZPlay web playback and DRM license APIs are queried directly via pure Go HTTP, while Widevine `cenc` decryption is executed in-process through a lightweight CGo bridge wrapping Chromium's `Host_11` CDM interface against `libwidevinecdm.so`. Decrypted audio frames are packaged into standard ADTS AAC format and progressively streamed to a local GStreamer pipeline. Reduces runtime RAM usage from ~250 MB to ~15 MB (a 94% reduction), cuts DRM startup latency from ~2.5s to < 500 ms, and leaves zero external browser helper processes running. Enabled via `--browserless` or `VIBEZ_BROWSERLESS=1`, automatically discovering existing system CDM installations (Chrome, Chromium, Brave, Firefox, Flatpak, or `~/.cache/vibez/cdm/`). Refs #138.
- **Extended catalog metadata badges and dynamic artwork color palette** — tracks from Apple Music now parse `contentRating`, `isAppleDigitalMaster`, `releaseDate`, and per-artwork color palettes (`bgColor`, `textColor1..4`). Now Playing displays explicit (`🅴`), release year (`(YYYY)`), and Apple Digital Master (`✦ Master`) badges, and dynamically tints the Now Playing accent colors and progress bar gradient to match the playing track's artwork palette.
- **Enhanced lyrics lookup, word-level highlighting, and line seeking** — the LRCLIB client now falls back to `/api/search` with normalized track/artist titles (stripping `(feat. …)`, `[Remastered …]`, and edition suffixes) when exact `/api/get` returns 404, parses inline `<mm:ss.xx>` word timestamps for progressive karaoke highlighting on the active line, and supports pressing `Enter` on a scrolled lyric line to seek playback directly to its timestamp.

### Changed
- **Release builds fetch their developer token from a token broker** — releases no longer embed a long-lived Apple developer token. They fetch a short-lived one at startup from a Cloudflare Worker (`worker/`), cache it in the user cache directory, and fall back to a cached token that has not yet expired when offline. The release workflow no longer needs the MusicKit signing key, and the key can be rotated without a release. Source builds (`make build`, `make build-with-token`) and a configured `apple_developer_token` work as before. Refs #167, #170.

### Fixed
- **Windows release quarantined by Microsoft Defender** — release binaries are no longer built with `garble`, whose output Defender flags as `Trojan:Win32/Gracing.I`. With no embedded token to obfuscate, release builds are plain Go builds on every platform. Closes #167.
- **MusicKit `CONTENT_EQUIVALENT` playback failure on non-US accounts** — when launching with a saved session token and a configured non-US storefront (`configOpts.storefrontId`), skipping `music.authorize()` left MusicKit's internal `storekit.storefrontCountryCode` at its default `"us"`, causing `assertUserStorefront()` inside `setQueue()` to reject every catalog and library track with `CONTENT_EQUIVALENT`. The player page now awaits `music.me()` (`/v1/me/account`) before signalling ready so `storefrontCountryCode` and `storefrontId` stay synchronized.
- **Apple Music login failing with `Error: Unauthorized` after 2FA approval** — the sign-in and player pages set `Referrer-Policy: no-referrer` in v1.1.1, which stripped `document.referrer` when MusicKit opened `https://authorize.music.apple.com`. With an empty `document.referrer`, the Apple authorization popup never stored the caller's origin in `sessionStorage` and could not post the Music User Token back after clicking "Allow", closing with `Error: Unauthorized`. Switched both pages to `Referrer-Policy: strict-origin`, which still keeps `/login?state=…` and the per-session player path out of `Referer` while sending the origin needed by MusicKit's popup handshake. Closes #182.

### Security
- **Configuration persistence** — synchronized config saves and switched to atomic temporary-file replacement with strict file permissions.
- **Template & bridge encoding** — added string encoding for MusicKit HTML template parameters and browser bridge token updates.
- **Bounded network & archive I/O** — added timeouts and response size limits to driver downloads, archive extraction, and lyrics API responses.

## [1.1.1] — 2026-10-11

### Security
- **Security hardening & access controls** — strengthened local service endpoints and internal playback communication with stricter loopback binding, host validation, and in-memory credential handling. Refs #169.
- **Process isolation** — re-enabled process sandboxing for browser-backed playback on Linux where supported. Refs #169.
- **Update verification** — enforced strict checksum validation and integrity checks during auto-updates. Refs #169.
- **Input sanitization & API safeguards** — sanitized external metadata and lyrics for terminal rendering, confined API navigation targets, and added bounded limits for network responses. Refs #169.
- **CI pipeline hardening** — isolated build workflows and credential handling for continuous integration runs. Refs #169.

## [1.1.0] — 2026-10-10

### Added
- **Native Windows support** — full native Windows amd64 support without cgo. Includes installed Google Chrome discovery, headless MusicKit/CDP playback, Windows URL association opening, per-user configuration and cache paths (`%APPDATA%` / `%LOCALAPPDATA%`), Discord Rich Presence over Windows named pipes (`\\.\pipe\discord-ipc-*`), and atomic self-updating with rollback. Closes #147, refs #148.
- **Windows local file playback** — local music directory playback on Windows through a secured loopback HTTP server and Chrome audio engine, supporting MP3, FLAC, M4A/AAC, and OGG formats, full equalizer controls, seeking, volume, and repeat/shuffle modes. Refs #148.

### Changed
- **Dithered album art** — the `:art` view now renders album covers as crisp dithered pixel art using Unicode sextants (`U+1FB00`) and Atkinson error diffusion with a 16-color palette on terminals that support sextants (kitty, Ghostty, WezTerm, Alacritty, foot), gracefully falling back to half-blocks on Apple Terminal. Closes #146.

### Fixed
- **Linux auto-update** — auto-updating on Linux was previously failing silently because the writability check opened the running executable with `O_WRONLY`, which the Linux kernel rejects with `ETXTBSY` ("Text file busy"). The updater now validates write permissions and probes the install directory, enabling reliable in-place self-updates across all platforms. Refs #160.
- **MusicKit concurrent play requests** — avoided duplicate `m.play()` calls and race conditions during rapid queue changes and resumes by debouncing playback requests via `_ensurePlaying` and ignoring extraneous resume calls while queue builds are in-flight. Refs #153.
- **Apple search test data race** — resolved a data race in `TestSearch_QueryEncoded` by synchronizing concurrent request logging across goroutines with a mutex. Refs #159.
- Saved volume and equalizer settings are restored for players supplied at TUI startup, including local mode, not only engines initialized asynchronously.
- Windows local and CDP player shutdown releases broadcast subscribers; the TUI stops consuming a closed state stream instead of spinning.
- Local-player shutdown on Linux and macOS is idempotent, preventing a panic when TUI quit is followed by deferred cleanup.
- Installed Chrome sessions on Windows and macOS enable Chromium's sandbox.
- Windows local startup reports browser setup progress without repeating the local-player error prefix.
- Native Go test runs execute the local JavaScript engine suite; Windows-specific Go sources are linted in CI.

### Verification
- Windows CLI/TUI, local codec playback, equalization, Widevine capability, MusicKit invalid-token handling, and running-executable replacement have been exercised. Apple sign-in and full-track Apple Music streaming still require verification with an authorized developer token; no lossless Apple Music support is claimed.

### Thanks
- Thanks to @hiKareeem for implementing native Windows support (#148).
- Thanks to @chriopter for creating the dithered sextant album art renderer (#146).
- Thanks to @ianswope for uncovering and fixing the Linux auto-update ETXTBSY bug (#160), fixing the Apple search test race (#159), and rigorous cross-platform reviews.
- Thanks to @Wang-Yang-source for fixing concurrent MusicKit play race conditions during queue changes (#153).

## [1.0.0] — 2026-09-29

### Added
- **Discord Rich Presence (RPC)** — vibez now displays your currently playing track, artist, album, album art, and listening time on Discord. Connects seamlessly to the local Discord desktop client on Linux and macOS; enabled by default and can be disabled via `--no-discord` or `"discord_rpc": false` in config. Custom client ID can be specified in config via `"discord_client_id"`. Closes #60, refs #145.

### Thanks
- Thanks to @ianswope for reviewing and testing Discord RPC across platforms, verifying IPC timeouts, and adding fuzz tests for the browserless MP4 parser.

## [0.9.2] — 2026-09-25

### Fixed
- **Switching local tracks on macOS could panic if the outgoing track reached its end** — `playTrack` deleted the player's cgo handle while the previous track's `AudioQueue` was still running on a CoreAudio thread and could invoke `vibezOnEOS` with it, crashing the process with a panic on deleted handle access. Each C audio state (`audioRef`) now owns its own cgo handle, deleted in `release()` only after `vibez_destroy` has fully stopped and disposed of the queue. `vibezOnEOS` also ignores stale EOS events from swapped-out queues so they cannot prematurely advance a new track. Closes #143, refs #144.
- **Local mode gave no sign when a file's format was unsupported on that platform** — `scan()` dropped every file whose extension was missing from the platform's `supportedExts` map and counted nothing, so a macOS user whose library is OGG got a TUI headed `Local mode · playing from ~/Music` with nothing in it. That is what a mistyped path, an empty directory and an unreadable file all look like too, and only the format case has a remedy the user can act on. The scan now counts what it left out and why, and the provider renders it as one line: `no playable tracks in /home/user/Music: macOS plays .flac, .m4a, .mp3; skipped 412 files (410 .ogg, 2 .jpg)`. It reaches the debug log on every local launch and the status bar when the library came back empty, with the playable set ahead of the detail because a status bar truncates from the right. The now-playing box renders that line through `statusLine` rather than its own copy of it, so a message long enough to explain itself is truncated to the width instead of overflowing the box. Closes #134, refs #141.

### Thanks
- Thanks to @OvOhao for reporting the CoreAudio callback handle lifecycle issue (#143).
- Thanks to @ianswope for fixing the Darwin audio state handle lifecycle (#144), implementing empty library format diagnostics (#141), and enabling CI on non-main pull requests (#142).

## [0.9.1] — 2026-09-15

### Fixed
- **Release binaries terminated abruptly without error traces** — `scripts/garble-go` passed `-tiny` to `garble`, which strips the Go runtime panic printer and causes sudden, silent process exits (exit code 2) without error logs or traceback. GoReleaser now builds with `garble -literals` (matching `make release`), preserving string obfuscation for embedded developer tokens while restoring standard runtime error reporting and binary stability. Refs #88, #136.
- **A Playwright driver that failed to start said nothing about why** — `driverStderr()` returned `io.Discard`, so the driver's stderr went nowhere. The driver now writes to a bounded 64 KiB buffer that is still a plain `io.Writer`, and its tail is attached to the error when startup or install fails. Every Playwright entry point in the package builds its options through one constructor, so a call site that misses `Stdout`, `Stderr` or `Logger` fails a test rather than silently handing the driver a terminal. Refs #103, #135.
- **Desktop logo resized to 512x512 for packaging compatibility** — `assets/logo.png` is now exactly 512x512 pixels, matching standard XDG hicolor icon directory dimensions and preventing packaging linter warnings in Flatpak and AUR. Refs #53, #137.


## [0.9.0] — 2026-09-14

### Added
- **Local tracks playback without an Apple Music account (`--local`, `--music-dir`)** — play audio files directly from your filesystem (MP3, FLAC, M4A on all platforms; OGG on Linux via GStreamer). Tracks are scanned recursively, metadata (title, artist, album, genre) is parsed using ID3/tag readers, and tracks are surfaced in the Library and Discovery panels (grouped by genre). Audio playback uses CoreAudio via CGO on macOS and GStreamer on Linux. Works completely offline with no Apple developer credentials, DRM, or browser needed. Closes #61, refs #62.

### Fixed
- **MPRIS metadata could crash vibez or corrupt a reply mid-track-change** — godbus's `prop.Export` keeps one allocation per property and merges every update into it with `dbus.Store`, which for the `a{sv}` Metadata property is an in-place `storeMapIntoMap` rather than a replacement. It then handed that live map to the encoder both from `emitChange` and, less visibly, from `Get` and `GetAll`, which release the lock before the reply is encoded in the connection's output goroutine. Any MPRIS client polling `GetAll` during a track change therefore read the map while `flush` wrote it, with no `PropertiesChanged` involved. Go detects that on its own and aborts the process with `fatal error: concurrent map read and map write`, which no `recover` can catch. Both interfaces now use a Properties implementation in the package: `GetAll` builds a fresh map per call, Metadata is replaced wholesale instead of merged, and nothing is written after it escapes. `flush` also emits one batched `PropertiesChanged` rather than the 6 to 8 a single track change used to produce, and `Position` is no longer announced there, matching the spec's `EmitsChangedSignal=false` and the existing `Seeked` signal. Closes #110, refs #133.

### Thanks
- Thanks to @GurKalra for implementing local tracks playback.
- Thanks to @ianswope for benchmarking and testing the CoreAudio backend and implementing the race-free MPRIS Properties export.

## [0.8.0] — 2026-09-14

### Added
- **Native MusicKit queue advancement for seamless transitions** — catalog queues are now built once with `setQueue({items:[...]})` and MusicKit advances the queue natively rather than rebuilding it track-by-track. Mid-session insertions go through `playNext`/`playLater`, and `next`/`prev` delegate to `skipToNextItem`/`skipToPreviousItem`. Resolving library descriptors allows mixed queues, dropping the track transition gap from ~700 ms to ~20 ms. Refs #96, #124.
- **`VIBEZ_CHROME_PATH` support on Linux amd64** — users can now point `VIBEZ_CHROME_PATH` (or `CHROME_PATH`) to a system browser binary on x86_64, using a persistent profile and local Widevine CDM lookup without downloading Chrome. Tailored error diagnostics guide users on arch-specific Widevine requirements. Refs #53, #129.
- **Desktop file and icon bundled in release archives** — GoReleaser archives now include `flatpak/io.github.simonepelosi.vibez.desktop` and `assets/logo.png` to streamline third-party distribution packaging (such as the Arch Linux AUR). Refs #53, #127.

### Fixed
- **Discovery mode and vibe search returned 0 tracks** — catalog song search moved from the 401-prone `amp-api.music.apple.com` to the official `api.music.apple.com/v1/catalog/{storefront}/search` endpoint. Playability filtering now checks `PlayParams != nil && Kind == "song"`, matching album and playlist tracks, while partial search failures surface as warnings instead of silently producing empty results. Closes #93, refs #132.
- **Explicit tracks failed to play across international storefronts** — MusicKit's implicit client-side restriction on clean browser profiles caused explicit tracks to be stripped with `CONTENT_RESTRICTED`. Vibez now clears MusicKit's restriction flag on initialization so explicit catalog items play consistently. Refs #125, #130, #131.
- **Duplicate now-playing indicators in the queue panel** — the queue marker now tracks the playing track by playback ID rather than comparing title strings, preventing duplicate `▶` markers when an album or title appears multiple times. Refs #122, #123.
- **Desktop entry ID mismatch for MPRIS** — the embedded desktop file is now installed under `io.github.simonepelosi.vibez.desktop` to match the MPRIS `DesktopEntry` property. Existing entries from system packages or install scripts are left untouched. Refs #53, #128.
- **Debug log entries dropped during fast startup** — the debug logger now delivers every log entry rather than dropping messages that exceed the initial channel capacity, preventing lost diagnostics during startup and playback transitions. Refs #126.

### Thanks
- Thanks to @ianswope for native MusicKit queue advancement, catalog search migration, amd64 browser override, release packaging assets, MPRIS desktop entry alignment, explicit playback fixes, and queue marker fixes.

## [0.7.0] — 2026-08-29

### Changed
- **macOS release binaries are now built on a macOS runner with CGo enabled** — `.goreleaser.yml` built the darwin artefacts with `CGO_ENABLED=0` on the Linux release runner, so a native macOS backend would compile in CI and work for anyone running `make build`, then silently fall back to its no-cgo stub in every published binary. Darwin now builds on `macos-latest` with `CGO_ENABLED=1`, and those archives are attached to the same release as the Linux ones. Nothing changes for the current feature set — every cgo package in the tree is `//go:build linux` — but the macOS local-tracks player in #62 cannot ship without it. Refs #117.
- **A rejected developer token now acts on the update instead of only naming it** — the startup update check looks at most once every 24 hours, so a build whose embedded token had just expired could print `Developer token rejected - update vibez to continue` on the same run that skipped the check which would have fixed it. That path now asks GitHub immediately, installs and restarts when a newer release exists, and otherwise says which case it is: nothing newer published yet, `--no-update` in force, or an install that cannot replace itself. The WebKit fallback path, which ran no update check at all, gets the same handling. Refs #108, #113.

### Thanks

- Thanks to @ianswope for enabling CGo on macOS release builds, developer token expiration recovery, and token TTL extensions.

## [0.6.1] — 2026-08-21

### Fixed
- **User token destroyed when developer token rejected** — `ValidateToken` probed `/v1/me/storefront` and treated any 401 response as proof the user session was invalid, destroying `AppleUserToken` from `config.json`. `CheckTokens` now runs a tiebreaker probe against `/v1/storefronts` to attribute the failure. When Apple rejects the developer token, the user token is preserved and a clear status warning tells the user to update `vibez`. Refs #108, #113, #114.
- **Discovery mode returned nothing when amp-api rejected the token** — catalog song search goes through `amp-api.music.apple.com`, an undocumented web-player endpoint that can reject a developer/user token pair the supported endpoints accept. The songs leg then came back empty while the library and album/playlist legs succeeded, leaving discovery with nothing to refill from. That leg now retries against Apple's supported `/catalog/{storefront}/search` endpoint. The fallback response carries no `extendedAssetUrls`, so the stream-availability filter is applied only to amp-api results, and playback stays the final authority on storefront availability. Refs #93, #118.

### Thanks

- Thanks to @ianswope for attributing developer token rejections and adding the catalog search fallback.


## [0.6.0] — 2026-08-20

### Added
- **Album-art view (`:art`)** — toggle the now-playing panel between the progress bar and the album cover rendered as coloured Unicode half-blocks, centred above the track name, album, and elapsed time. Covers are downloaded per track (bounded, dimension-checked) and down-sampled with area averaging so they stay smooth at terminal size; the cover is sized square using the terminal's measured cell aspect ratio and re-renders are cached per size. Falls back to the bar view when the track has no artwork or the terminal has fewer than 256 colours, and the choice persists across restarts. Closes #33.
- **Linux/arm64 (aarch64) full-track playback** — the Chrome/CDP backend now runs on arm64 Linux, where Google publishes no Chrome build. vibez discovers a system Chromium and a system-registered Widevine CDM instead of downloading a browser, warms up the CDM once (Chromium registers it via a component-updater hint file that needs a persistent profile at `~/.cache/vibez/chromium-arm64`), and falls back to the WebKit 30 s preview backend when a browser or CDM is missing. Requires building from source (`make build`) plus a system Chromium + Widevine CDM (e.g. `pacman -S chromium widevine`). Addresses #11.

### Changed
- **Radio refills pull a larger batch** — Apple's `next-tracks` endpoint returns only ~2 tracks per call, so `GetStationTracks` now pages several times (deduped, up to a target of 10) to give the queue more runway between refills.

### Fixed
- **MPRIS metadata leaked from one track to the next** — godbus merges each property update into the map it already holds rather than replacing it (`prop.Export` allocates the storage once at registration; `dbus.Store` → `storeMapIntoMap` does in-place `SetMapIndex` unless the destination is nil), so any key left out of an update silently kept its previous value. A track with no artwork advertised the *previous* track's `mpris:artUrl`, and because a nil track wrote only `mpris:trackid`, stopping playback left the previous title, artist, album, and length exported — visible in playerctl, waybar, and the GNOME/KDE media widgets. `flush` now writes the full key set on every update, with zero values where a field is absent. Removing keys outright rather than blanking them needs the property-export change tracked in #110.
- **`install.sh` refused to run on macOS** — the installer died with `vibez currently supports Linux only (got: darwin)`, and Apple Silicon hit a second, Linux-specific arm64 rejection right behind it, even though every release publishes `vibez_darwin_arm64.tar.gz` and `vibez_darwin_amd64.tar.gz`. macOS users had no binary install path at all: the one-liner refused them and building from source needs Apple Developer credentials. The platform check now accepts darwin on both architectures, the XDG desktop-entry and icon step is skipped outside Linux, and a macOS install ends by looking for Google Chrome in the same order `internal/player/cdp/browser_darwin.go` searches — `VIBEZ_CHROME_PATH`, `CHROME_PATH`, `/Applications`, `~/Applications` — warning with the `brew install --cask google-chrome` hint when it is missing. Refs #11.
- **Checksum verification aborted every macOS install** — macOS ships its own `/sbin/sha256sum` (`sha256sum (Darwin) 1.0`), which wins the `command -v sha256sum` branch but understands only `[-bctwz]`, so the GNU-style `--check --status` pipeline failed and reported `Checksum mismatch — the download may be corrupted` on a perfectly good archive. The installer now reads the expected digest out of `checksums.txt` by exact filename and compares it against a digest taken with the bare `sha256sum`/`shasum -a 256` invocation, which prints the same format on GNU coreutils, BSD and `shasum`. A missing checksum line is also a hard failure now instead of printing `✓ Checksum OK` regardless.
- **Quitting left the shell with no echo or ctrl+c** — `playwright.Run` piped the node driver's stdin and stdout but passed its stderr through to the terminal, so the driver held a live TTY for the whole session. Node snapshots that terminal's termios when it sets up the stream — after BubbleTea has switched to raw mode — and restores the snapshot when it exits, which happens during shutdown *after* BubbleTea has restored cooked mode, silently undoing it. The driver's stderr now goes to `io.Discard`, along with an explicit Playwright logger so that setting it does not also repoint Go's standard logger. Refs #88.
- **Playwright driver upgrades failed against an older cache** — Remove Vibez's cached Playwright driver before installing a different bundled version. This prevents upgrades from failing with `driver exists but version not ...`; the separately cached Chrome installation is preserved. Refs #89.
- **Search failures were reported as empty results** — `Search` queries the library, catalog songs, and catalog albums/playlists in parallel and only returned an error when all three failed, so one dead backend silently produced a thinner result set instead of a failure. Discovery refills then discarded the error entirely, leaving `[vibe] search error: no results` as the only clue. Partial failures are now carried on `SearchResult.Warnings`, logged as `[search] partial results: …`, and named in the "no results" message, so an unreachable backend is distinguishable from a query that genuinely matched nothing. Refs #93.
- **Radio mode failed to start from a library song** — a per-song station can only be seeded by a catalog song ID; seeding with a library ID (`i.XXXX`) returns HTTP 500. `GetStationTracks` now resolves a library seed to its catalog ID (via the song's `playParams.catalogId`) before starting the station, and reports a clear error when a library song has no catalog equivalent. Radio seeded from a playlist already worked because those tracks carry catalog IDs.

### Thanks

- Thanks to @ianswope for contributing the album-art view (`:art`), Linux/arm64 CDP playback, macOS install script support, MPRIS fixes, and build targets.
- Thanks to @elijah-rou for hardening MPRIS track identity updates.

## [0.5.0] — 2026-07-10

### Added

- **Radio mode (`R`)** — press `R` on the currently playing track, a selected queue track, or a selected search result to start an Apple Music radio station seeded from it. Starting radio drops anything already queued after the seed track so its picks play next, and the queue auto-refills as it runs low; a `📻 radio` badge shows in the now-playing status bar while active. Press `R` again to stop. Closes #32.

### Fixed
- **Radio mode had no effect mid-album/playlist** — enabling radio while an album or playlist was already queued did nothing until the very last queued track played, since refills only triggered once the current track became the last item in the queue. Radio now drops the rest of the queued album/playlist as soon as it starts, so its picks actually play next.
- **Dropped album/playlist tracks came right back on refill** — the tracks dropped when radio started were only removed from the queue, not blacklisted, so the very next refill's dedup (which only checks what's still queued) let the station API hand them straight back — since station results are often from the same album/playlist context as the seed. Radio now blacklists dropped tracks so they can't be re-added.
- **Playwright driver installation (404 error)** — Upgraded `playwright-go` dependency to `v0.6100.0` and migrated the module import path to `github.com/mxschmitt/playwright-go`. This resolves `404 Not Found` errors when fetching the driver because Microsoft deprecated pre-packaged driver zips on the old CDN, switching to npm and Node.js-based assembly. Closes #84.

### Thanks

- Thanks to @ianswope for implementing radio mode seeded from any track.
- Thanks to @useterm for upgrading playwright-go to v0.6100.0 to resolve the driver CDN 404 error.

## [0.4.1] — 2026-07-08

### Fixed
- **Catalog playlist and album queueing (401 error)** — Route track fetching requests for catalog playlists and catalog albums through the standard API URL host rather than `amp-api.music.apple.com`. This resolves the `401 Unauthorized` regression introduced in v0.4.0. Closes #81.


## [0.4.0] — 2026-07-07

### Added
- **Parallel pagination page fetching** — Fetch collection pages in parallel rather than sequentially, achieving up to a 10x-30x speedup when loading large playlists and library views.

### Changed
- **Navigation keys in panels** — Allow `"left"` and `"right"` arrow keys to navigate pages/cursors in the active panels (e.g., library lists, search cursor) rather than globally triggering seeking. Use the `"b"` key (along with `"esc"` and `"backspace"`) to go back in lists.

### Fixed
- **Queue resolution limits** — Batch track resolution requests in parallel blocks of 100 to support playing large lists/queues (like library Songs and large Favorites list) without hitting Apple Music's 300 IDs batch query limit.
- **Playwright driver upgrade validation** — Ensure the Playwright driver in the local cache is always verified and updated when the dependency version changes, even if Chrome is already cached/installed.
- **Double path duplication in pagination** — Trim duplicate `/v1` prefix from relative endpoint paths during pagination to prevent double `/v1/v1/` routing errors (which caused pagination loops to stop early at exactly 100 tracks).
- **Graceful timeout/cancellation handling** — Return already-accumulated tracks when a pagination query times out or is cancelled, and display a clean `"request timed out"` error message instead of raw HTTP logs.
- **Localized Favorites suppression** — Suppress synthetic Favorites playlist generation when localized favorites playlists (e.g. Italian `"Brani preferiti"`, `"Preferiti"`, French `"Morceaux préférés"`, Spanish `"Canciones favoritas"`, Portuguese `"Músicas favoritas"`, or custom `"Favorite/Starred Songs"`, etc.) are already present in the library. Closes #74.
- **MPRIS `Seeked` signal:** Emit `org.mpris.MediaPlayer2.Player.Seeked` when the playback position jumps within a track, so external MPRIS clients (media panels, presence daemons) resync immediately after a seek instead of drifting on a stale, extrapolated position.

## [0.3.1] — 2026-07-07

### Fixed
- **Playwright driver installation on Linux** — Upgraded `playwright-go` dependency to `v0.6000.0` to resolve `404 Not Found` errors when fetching the Linux x86_64 driver binary. Closes #75.

## [0.3.0] — 2026-07-02

### Added
- **Optional PR input for Dev Build action** — The Dev Build workflow can now be triggered from any branch (e.g. `main`) without specifying a PR number, enabling quick ad-hoc builds of the latest development version.
- **Play Next feature (`Shift+Tab`)** — press `Shift+Tab` on albums, artists, recommendations, or tracks to insert them to play immediately after the currently playing song. Closes #63.
- **Queue view reordering improvements** — support `Shift+Up/Down` (and `Ctrl+Up/Down`) to move songs up and down in the queue panel. The track selection cursor now automatically follows the moved track.
- **Documentation for keyboard shortcuts** — documented `Tab` (add to queue), `Shift+Tab` (play next), and `Shift+Up/Down` (move in queue) shortcuts in the README and inline TUI help hints.

### Fixed
- **Headless Widevine DRM support** — Launch Playwright Chrome in headless mode (`Headless: true`) with the `"--headless=new"` command-line parameter, and ignore Playwright's default `"--disable-component-update"` flag. This enables Google Chrome to run in its native headless mode and correctly load the Widevine CDM, resolving `CONTENT_UNSUPPORTED` / `"no DRM"` errors during headless background streaming on macOS and Linux.
- **Expired token initialization handling** — Catch expired user token errors thrown during player initialization (both Chrome/CDP and WebKit backends) and trigger the terminal re-authentication flow, preventing the app from hanging on a broken token.
- **macOS Apple Music playback** — Enable Google Chrome component updates on macOS by removing the `--disable-component-update` launch flag, allowing Chrome to correctly load and initialize the Widevine Content Decryption Module (CDM) for DRM playback. Closes #54.
- **Empty library 404 error handling** — Handle `404 Not Found` API errors gracefully when fetching tracks or playlists from an empty Apple Music library (or when opening Favorites), returning empty collections instead of failing.
- **Equalizer key conflicts** — Intercept equalizer-specific key presses (arrow keys, `h`/`j`/`k`/`l`, `0`, `r`) when the equalizer panel is open, resolving a conflict where arrow keys would seek playback and `r` would toggle repeat mode. Closes #64.

---

## [0.2.1] — 2026-05-29

### Added
- **Top-level library nav (`L`)** — press capital `L` from anywhere to jump
  directly to the library sections menu (Songs, Albums, Artists, Playlists).
- **Queue hotkey (`Tab`)** — press `Tab` on albums, artists, or tracks inside
  the library to append them to the queue without leaving the panel.
- **Dev build workflow** — maintainers can trigger a dev build from any open PR
  via the Actions tab. A comment with the download link is posted on the PR.

### Fixed
- **Compositor stutter on GNOME/Wayland** — the CDP player's JS bridge fired
  state updates every 200ms unconditionally, causing ~30 D-Bus signals/sec that
  flooded Mutter's main loop. State notifications are now deduplicated in JS and
  MPRIS emissions are debounced (100ms window, only on status/track changes).
- **Demo player queue removal** — removing the final track from the queue now
  correctly stops playback instead of leaving a dangling state.

---

## [0.2.0] — 2026-05-22

### Added
- **WSL2 audio workaround flag** — set `"wsl": true` in `~/.config/vibez/config.json`
  to enable Chrome audio tuning for WSL2 environments. When enabled, Chrome launches
  with `--audio-buffer-size=4096` (absorbs Hyper-V scheduler jitter) and
  `AudioServiceOutOfProcess` is added to `--disable-features` (prevents distortion
  caused by PulseAudio and Windows running at mismatched sample rates). Disabled by
  default so native Linux users are unaffected.
- **Configurable Apple Music audio quality** — set `audio_quality` in
  `config.json` or use `:quality <high|standard|256|64>` in the TUI to switch
  between MusicKit's supported AAC streaming tiers. Unsupported values such as
  lossless, Hi-Res, 320 kbps, or ALAC are rejected with a clear message because
  MusicKit JS/web playback only exposes 64 kbps and 256 kbps AAC.
- **Library sections** — the library panel now opens to Songs, Albums, Artists,
  and Playlists. Songs play directly from the selected track onward, Albums and
  Artists are grouped from saved library songs, and Playlists keep the existing
  playlist drill-down and playback flow.

- **10-band parametric equalizer** — press `e` to open the equalizer panel. Each of the 10
  ISO bands (32 Hz, 64 Hz, 125 Hz, 250 Hz, 500 Hz, 1 kHz, 2 kHz, 4 kHz, 8 kHz, 16 kHz)
  exposes independent frequency, Q factor, and gain (±12 dB, in 0.5 dB steps). Changes apply
  live via the Web Audio API (`BiquadFilterNode` chain). Use `←`/`→` to navigate bands,
  `↑`/`↓` to adjust gain, `0` to reset the current band, `r` to reset all bands, and `e`
  to close the panel. The EQ curve is persisted to `eq_bands` in `config.json` and restored
  automatically on the next launch. Closes #41.
- **macOS Chrome/CDP playback support** — improved playback support on macOS for the
  Chrome/CDP backend.

### Fixed

- **Apple Music playlist browsing** — the library playlist view now includes a
  read-only Favorites entry, supports back navigation from playlist tracks, and
  shows playlist track-loading errors instead of silently rendering an empty view.
  Playlist IDs are safely encoded so names/IDs containing spaces or slashes load
  correctly. Vibez now also falls back to `?include=tracks` when Apple returns
  404 for library playlist track relationship requests.
- **Library error handling** — library loading errors are now surfaced in the UI
  instead of silently leaving the user on the section list.
- **Apple auth guidance** — 401 Apple Music API errors now include actionable
  guidance for refreshing login state and local developer tokens.

### Thanks

- Thanks to @elijah-rou for library sections, configurable Apple Music audio
  quality, and playlist browsing improvements.
- Thanks to @EzraCerpac for macOS playback support.
- Thanks to @Wiibleyde for the WSL2 audio improvements.

---

## [0.1.0] — 2026-05-08

### Added
- **Persistent volume** — the playback volume is now saved to `~/.config/vibez/config.json`
  whenever the user changes it (arrow keys, `+`/`-`, or `:vol`). On the next launch vibez
  restores the saved level automatically. Muting (`m` / `:mute`) is intentionally not
  persisted so vibez never starts silent. Closes #39.

### Added
- **Auto-update** — on startup vibez checks GitHub for a newer release (once per 24 h).
  Progress is shown on the TUI loading screen alongside the Chrome download / auth steps.
  If an update is available the binary is downloaded, its SHA-256 checksum is verified
  against the published `checksums.txt`, the binary is atomically replaced, the TUI quits
  cleanly, and the process re-execs the new binary transparently.
  Pass `--no-update` to skip the check. Closes #26.
- **Expired-auth detection** — before starting the audio engine, vibez probes
  `/v1/me/storefront` with the stored user token. A 401/403 response clears the
  cached token and triggers a fresh login, preventing a silent failure loop after
  the Apple Music session expires. Closes #10.
- **Streaming quality in header** — the current MusicKit bitrate (e.g. `256 kbps`) is
  displayed next to the volume indicator in the TUI box header. MusicKit is also
  explicitly configured to request the highest available quality (256 kbps AAC).
  Closes #29.
- **Add track to playlist** — press `p` on any queue item to open a playlist picker
  and add that track to an existing Apple Music library playlist. The same action is
  available from search results with `ctrl+p`. Closes #34.

### Fixed
- **MPRIS app icon** — the `DesktopEntry` property was set to `"vibez"` instead of
  `"io.github.simonepelosi.vibez"`, causing desktop environments to fall back to a
  generic icon in media notifications and the media panel. The install script now also
  installs the `.desktop` file and app icon to the correct XDG locations. Closes #31.

---

## [0.0.9] — 2026-04-30

### Added
- **Custom themes** — set `"theme"` in `~/.config/vibez/config.json` to switch palette.
  Four built-in themes ship out of the box: `default` (Tokyo Night / Catppuccin Mocha),
  `dracula`, `gruvbox`, and `nord`. Custom palettes can be created as JSON files in
  `~/.config/vibez/themes/<name>.json`; any missing or invalid color fields fall back to
  the default theme automatically. All 20+ color roles are themeable: core palette,
  semantic accents, bear mascot, progress-bar gradient, glow animation, and mode chips.
  Closes #14.

### Fixed
- **TUI freezes ~500 ms on every track change** — `_stopAndWait` used
  `stable = {none, stopped}` as its exit condition. After natural auto-advance
  MusicKit enters state 9/10 (completed), which is never in that set, so every
  transition hit the full 500 ms timeout before `setQueue` was called. During
  this window no state events reached Go and the position poll was gated on
  `isPlaying`, so the TUI appeared frozen even though audio played immediately.
  `_stopAndWait` now only blocks when the player is mid-seek (seekFwd=6 /
  seekBwd=7) — the only states that cause spurious `CONTENT_EQUIVALENT` errors —
  and resolves instantly for all other states. The fallback timeout was reduced
  from 500 ms to 200 ms. The `setInterval` position poll was changed from
  "every 1 s while playing" to unconditional every 200 ms so transition states
  reach Go without delay. Closes #23.
- **Title glow and bear animation speed up on each track change** — a redundant
  `glowTick()` was spawned every time playback started, stacking on top of the
  one already running from `Init()`. After N track changes the glow step counter
  advanced N times per tick, making both effects progressively faster. Removed the
  duplicate spawn; the single ticker started at init is sufficient. The ticker
  interval was also reduced from 500 ms to 100 ms for a smoother animation rate.
  Playback controls (`n`, `p`, `space`, play-from-queue, play-from-library) now
  immediately set a loading state so the spinner appears without waiting for the
  player to report back. `waitForState` now drains any burst of rapid state
  transitions (pause → buffer → play) into a single event-loop update, preventing
  the animation ticker from being starved during track changes.
  Closes #15.
- **Lyrics fetched eagerly on every track change** — lyrics are now loaded lazily:
  only when the lyrics panel (`y`) is opened. If the panel is already visible when
  the track changes the fetch happens immediately as before. Failed fetches are
  logged to the debug log and the panel shows "You cannot sing this song :(" instead
  of a raw error string.
- **Missing loading indicators on collection actions** — selecting an album or
  playlist from search results / the feed now immediately shows the player spinner
  while tracks are being fetched. The search API call now carries a 15 s timeout
  (previously unbounded).
- **Library panel (`l`) not activating** — reopening the library panel after the
  music engine was ready replaced the internal model pointer instead of updating it
  in-place, causing the active-panel check to always fail silently. The panel state
  is now updated in-place so the pointer identity is preserved.
- **Library panel rendering blank** — the `WindowSizeMsg` sized the original inner
  model before the engine was ready; when the engine started a new model was created
  with zero dimensions. The panel now re-applies the current window dimensions after
  the engine is ready, and also re-sizes lazily on every render (consistent with the
  queue panel).
- **Apple Music API 400 on track loading** — all four track-fetching endpoints sent
  `limit=300`, which exceeds the Apple Music API maximum of 100. Corrected to
  `limit=100` across `GetPlaylistTracks`, `GetAlbumTracks`, `GetLibraryAlbumTracks`,
  and `GetCatalogPlaylistTracks`.

### Changed
- **Upgraded to Bubbletea / Lip Gloss / Bubbles v2** — migrated from
  `github.com/charmbracelet/*` to `charm.land/*/v2`. The new Cursed Renderer uses
  ncurses-style cell diffing for significantly faster and flicker-free screen
  updates. `View()` is now declarative (`tea.View` struct); alt-screen is declared
  there instead of via program options.
- **Migrated to Go 1.26** — updated minimum Go version in `go.mod` and all CI/CD
  workflows. Bumped direct dependencies: `godbus/dbus/v5` v5.1.0 → v5.2.2,
  `spf13/cobra` v1.8.0 → v1.10.2. Garble bumped to v0.16.0 (first release with
  Go 1.26 support). Closes #22.
- **Library view simplified to Playlists only** — the Albums and Tracks tabs have
  been removed. The library panel now shows only the user's playlists, keeping the
  interface focused and reducing unnecessary API calls.
- **Library and drill-down errors go to debug log** — playlist load errors and
  track-fetch errors are no longer shown as inline messages in the library panel;
  they are written to the debug-logs view (`d` key) so the UI stays clean.

---

## [0.0.8] — 2026-04-18

### Added
- **Last.fm scrobbling** — optionally connect your Last.fm account with
  `vibez auth lastfm login` and vibez will scrobble your plays automatically.
  Now Playing updates are sent when a track starts; a scrobble is submitted
  once you've listened to at least half the track (or 4 minutes, whichever
  comes first). Tracks under 30 seconds are ignored, pauses don't count.
- **Seek** — press `←` / `→` to jump backward or forward 10 seconds in the
  current track. Use `:seek <seconds>` to jump to an absolute position.
  Closes #9.

- **Search: albums and playlists** — the search popup (`/`) now returns all three
  result types in a unified scrollable list, grouped into **Tracks**, **Albums**,
  and **Playlists** sections. Each section only appears when the provider returns
  results for it.
  - Album rows show `[album]` tag, artist name, and track count (when available).
  - Playlist rows show `[playlist]` tag and track count (when available).
  - Press **`Enter`** on an album or playlist to fetch its tracks and play them
    immediately (replaces the current queue), identical behaviour to tracks.
  - Press **`Tab`** on an album or playlist to fetch its tracks and append them
    to the queue without interrupting playback.
  - Library playlists (`p.` IDs) are fetched via the library endpoint;
    catalog playlists use the catalog endpoint — the correct path is resolved
    automatically.
  - Library albums (`l.` IDs) are fetched via `/me/library/albums/{id}/tracks`;
    catalog albums (numeric IDs) use the catalog endpoint. This fixes the 404
    *"No related resources"* error that occurred when playing albums returned
    from the user's library by the search.
  - The footer hint line is context-sensitive: it reads *"play track / album /
    playlist"* and *"add track / album / playlist to queue"* depending on what
    is currently highlighted.
  - Navigation (`↑` / `↓` / `PgUp` / `PgDn`) moves through all sections
    continuously, skipping non-selectable section headers automatically.
  - Section headers are colour-coded: **Tracks** in blue, **Albums** in purple,
    **Playlists** in green, making each section immediately distinguishable at
    a glance.
- **Provider: `GetLibraryAlbumTracks`** — new method on the `Provider` interface
  for fetching tracks of a library album by its library ID. Supports pagination
  (follows `next` cursors) like the other library track endpoints.

### Fixed
- **Search: 404 on library album playback** — selecting an album whose ID starts
  with `l.` (i.e. present in the user's library) no longer hits the catalog
  endpoint and returns a 404. `fetchSearchCollectionCmd` now routes `l.` IDs to
  `GetLibraryAlbumTracks` and numeric IDs to `GetAlbumTracks`.
- **Albums and playlists now sourced from the correct API endpoint** — the
  catalog search was previously sent entirely to `amp-api.music.apple.com`, a
  web-player endpoint that reliably returns songs with `extendedAssetUrls` but
  does not return albums or playlists. As a result albums were silently sourced
  from the *library* search (`l.` IDs), which only contains tracks the user has
  explicitly added — a potentially incomplete subset of the full release.
  The search is now split into three concurrent requests:
  - **Library songs + playlists** — `api.music.apple.com/v1/me/library/search`
    (unchanged; library songs play guaranteed and user playlists are fully owned).
  - **Catalog songs** — `amp-api.music.apple.com` with `extend=extendedAssetUrls`
    so purchase-only / region-locked tracks can be filtered before reaching the
    queue (unchanged behaviour).
  - **Catalog albums + playlists** — new request to the standard
    `api.music.apple.com/v1/catalog/{sf}/search?types=albums,playlists` endpoint,
    which reliably returns full-catalogue albums with correct numeric IDs.
  Library albums are intentionally excluded from all search results: selecting an
  album in the search popup now always fetches every track on the release.
- **`GetAlbumTracks` now paginates** — previously only the first page was fetched,
  silently truncating albums whose track list spans multiple API pages. The
  function now follows `page.Next` cursors like the playlist fetchers. Page limit
  raised to 300 (API maximum) across all four track-fetching helpers to minimise
  round-trips for long releases.

---

## [0.0.7] — 2026-04-07

### Changed
- **Progress bar: static gradient zigzag** — replaced the flat `━●─` bar with a
  `╱╱╲╲` zigzag wave that spans the full width. The elapsed portion is coloured with
  a per-character blue → lavender → rose-pink gradient; the remaining portion uses
  the same zigzag in muted grey so the waveform reads as one continuous line. The
  pattern is static (no scrolling).
- **Slower bear & title glow animation** — the glow tick interval increased from
  200 ms to 500 ms, giving the bear mascot and the now-playing title a more relaxed
  breathing cadence.

---

## [0.0.6] — 2026-04-07

### Added
- **Scrollable mini-queue** — the queue panel on the main screen (left split) now
  scrolls with `j`/`k` (or arrow keys). Previously tracks beyond the visible area
  were silently clipped with no way to reach them.
- **Auto-scroll to current track** — when the playing track changes the mini-queue
  view automatically scrolls to centre the new track in the visible area.
- **Queue index and count** — each row in the mini-queue now shows its 1-based
  position (right-aligned to the digit width of the total, e.g. ` 3.`/`12.`). The
  panel header shows the total number of queued tracks (e.g. `Queue  12 tracks`).

### Fixed
- **Shuffle: actual queue reordering** — `s` now shuffles vibez's own `_q` array
  instead of setting MusicKit's internal `shuffleMode` flag. Because vibez calls
  `setQueue({songs:[id]})` one track at a time, MusicKit's native shuffle had nothing
  to operate on. The fix implements a Fisher-Yates shuffle over all tracks after the
  current index so playback is not interrupted.
  - Toggling shuffle **off** restores the original track order and resyncs the current
    position so next/prev history stays coherent.
  - Loading a new queue or playlist clears the shuffle snapshot so a fresh queue
    always starts in natural order.
- **Shuffle UI toggle** — the `⇄` control in the player was immediately reverting to
  its muted (inactive) style after being activated. The state poll emits
  `shuffleMode: m.shuffleMode`, so the MusicKit property now stays in sync with the
  toggle to keep the indicator correctly lit.

### Changed
- **CI: Flatpak jobs removed** — the `flatpak-prep` and `flatpak` pipeline jobs are
  disabled for now (deployment not active). The release workflow is a single lean job.

---

## [0.0.5] — 2026-04-07

### Added
- **Lyrics panel (`y`)** — press `y` to open a full-width lyrics panel for the
  currently playing track. Lyrics are fetched automatically from
  [LRCLIB](https://lrclib.net), a free community-maintained database that requires
  no API key or account.
  - **Synced lyrics**: when timing data is available the current line is highlighted
    and the view auto-scrolls to keep it centred as the song progresses.
  - **Plain lyrics** fallback for tracks where timing data is unavailable.
  - Instrumental tracks are recognised and displayed as such.
  - Manual scroll with `j`/`k`; jump to top/bottom with `g`/`G`.
  - Fetching is non-blocking and stale results (e.g. from a quickly skipped track)
    are silently discarded.
- **Recommendations feed panel (`F`)** — press `F` to open a full-width feed panel
  showing personalised album and playlist recommendations from Apple Music.
  - Recommendations are grouped by curated category (e.g. *Recommended Albums*,
    *New Releases for You*) and loaded on first open.
  - Navigate with `j`/`k`; press `r` to refresh the feed at any time.
  - Press **`Enter`** on a highlighted item to play it immediately (replaces the
    current queue); press **`Tab`** to append its tracks to the queue instead.
  - Both albums and catalog playlists are supported.
- **Volume commands** — new command-palette entries for fine-grained volume control:
  - `:vol <0-100>` — set volume to an absolute level.
  - `:vol +n` / `:vol -n` — raise or lower volume by *n* percent.
  - `:vol` — show the current volume level in the status bar.
  - `:mute` — mute audio (run again to restore the previous volume). The header
    shows `🔇 muted` in place of the volume percentage while muted.

### Changed
- **Discovery mode: two-step activation flow** — discovery is now configured and
  started separately, giving finer control over what gets queued:
  - Press **`d`** to open a metric picker in the Vibe panel. Use **`↑`/`↓`** (or
    `k`/`j`) to choose a similarity level — *same artist*, *similar artists*, *same
    genre*, *exploring*, or *pure discovery* — then **`Enter`** to confirm. The
    selected metric is stored and persists until changed; pressing `d` or `esc`
    cancels without changing the current setting.
  - Use the command palette (**`:`**) to actually start discovery:
    - `:discover <n>` — one-shot mode: queues exactly *n* songs based on the selected
      metric, then stops. Useful for a quick burst of new tracks.
    - `:discover auto` — continuous mode: keeps refilling the queue with one song
      whenever the last queued track starts playing (the previous default behaviour).
  - The Vibe panel now shows the active mode (*n songs* or *auto*) alongside the
    similarity bar when discovery is running.
  - The `+`/`-` keys still adjust the similarity level while discovery is active.

### Fixed
- **Discovery: library tracks queued with library ID** — `PlaybackID` now returns
  the library ID (`i.XXXXX`) for tracks the user owns, instead of the catalog ID.
  The catalog copy of a track may be CONTENT_RESTRICTED (e.g. due to regional
  restrictions or explicit-content settings) even when the user already has the
  track in their library; using the library ID avoids the restriction entirely.

### Improved
- **Debug log coverage** — the debug-log view now surfaces many previously silent
  operations:
  - JS: track changes (`nowPlayingItemDidChange`), `setQueue`/`setPlaylist` resolved
    counts, queue `remove`/`move`/`clear`, seek target, volume %, repeat mode
    (off/one/all), and shuffle on/off.
  - Go (CDP): storefront detected from MusicKit is now logged as `[storefront] <id>`.
  - Go (model): `[search] "query"…` on debounce fire and `[search] N track(s), M
    album(s), P playlist(s)` on result; `[player] playing` / `[player] paused` on
    playback state transitions.

---

## [0.0.3] — 2026-04-09

### Fixed
- **Discovery: unavailable / CONTENT_RESTRICTED tracks** — when Apple Music marks a
  discovery track as unavailable or restricted, vibez now:
  - receives a `goSkipped` notification from the JavaScript layer and records the
    track ID in a per-session blacklist so it is never proposed again;
  - purges the entire current queue of any blacklisted entries (not just the one that
    just triggered the notification);
  - filters blacklisted and already-queued IDs out of incoming search results before
    they are added to the queue (handles races where a track is blacklisted while a
    search is in flight, and prevents duplicate proposals);
  - immediately re-arms discovery so a fresh replacement is fetched without
    interrupting playback.
- **Discovery: stricter streamability filter** — the catalog search now only keeps
  tracks where `extendedAssetUrls.plus` is present. This field specifically indicates
  that a song can be streamed with an Apple Music subscription; the other URL fields
  (`hlsMediaPlaylist`, `enhancedHls`, `lightTunnel`) can be present for purchase-only
  tracks that would still fail at playback time.
- **Discovery: deduplication against the current queue** — discovery searches now
  snapshot the full queue at call time and exclude any track (by ID or artist/title)
  that is already queued, preventing the same song from being proposed twice.
- **Discovery: circuit breaker** — if discovery cannot find a fresh playable candidate
  after 5 consecutive retries it stops re-arming itself and logs a notice, preventing
  an infinite loop in edge cases where the search consistently returns blocked content.
- **Discovery trigger timing** — the background search now fires as soon as the last
  item in the queue starts playing, instead of 30 seconds before the end of any track.
  This gives discovery the maximum possible time to find a replacement before the queue
  runs dry. Trigger timing will be fully configurable in a future release.
- **Command-mode tab crash** — pressing `tab` after navigating the suggestion list and
  then narrowing the query no longer panics with `index out of range`.

---

## [0.0.2] — 2026-04-02

### Added
- Automatic session re-authentication: when the Apple Music token expires vibez
  opens the browser silently and injects the fresh token into the running player —
  no manual `vibez auth login` step required.
- Persistent TUI banner when a session is expired
  (`"Session expired — opening browser to re-authenticate…"`).
- MIT `LICENSE` file.
- CI test pipeline (`ci.yml`) — runs `go build`, `go vet`, `go test` on every
  push and pull request to `main`.
- `.desktop` file and 512 × 512 icon bundled into the Flatpak so vibez appears
  in application launchers with `Terminal=true`.
- Animated glow title in the README — three-layer SVG that mirrors the TUI's
  breathing lavender glow animation.
- **Install script** (`scripts/install.sh`): one-liner installer à la rustup —
  detects the platform, downloads the latest release from GitHub, verifies the
  SHA-256 checksum, installs to `~/.local/bin/` (overridable via
  `VIBEZ_INSTALL_DIR`), patches the shell profile (bash/zsh/fish) if the
  install dir is not yet in `$PATH`, and skips the download entirely if the
  installed version is already up to date.
- Unit tests for `extractDeb`: synthetic `.deb` fixtures built in-process
  (Go `archive/tar` + `compress/gzip` + hand-written ar writer), covering
  basic extraction, control.tar skipping, multi-file payloads, invalid magic,
  and missing `data.tar.*`.

### Changed
- README redesigned: centered logo, shields.io badges (CI, release, Go version,
  license), concise feature list, cleaner section layout.
- CI badge now tracks the `ci.yml` test workflow instead of `release.yml`.
- GoReleaser version pinned to `~> v2` (silences deprecation warning).
- **Search quality**: catalog search now goes through `amp-api.music.apple.com`
  (same endpoint used by the Apple Music web player and Cider), which returns
  `extendedAssetUrls` in results. Songs without streaming URLs — purchase-only
  or region-locked tracks — are filtered out before they can appear in the list.
- **Search debounce**: the API call now fires only after 400 ms of typing
  inactivity. Intermediate keystrokes are discarded via a generation counter,
  so rapid typing no longer triggers multiple parallel searches.
- **Flatpak Chrome extraction**: replaced `dpkg-deb` (unavailable in the
  GNOME Platform sandbox) with a pure-Go `ar(1)` parser + system `tar`.
  Chrome no longer re-downloads on every launch inside Flatpak.

---

## [0.0.1] — 2025-04-02

First public pre-release of vibez.

### Added

#### Playback
- Full Apple Music track streaming via headless Chrome + Widevine DRM (no
  external player needed).
- WebKit + GStreamer fallback when Chrome is unavailable (30-second preview
  URLs from the Apple Music catalog).
- Auto-detection of the best available audio engine at startup.
- MPRIS D-Bus server — desktop media keys, notifications and system players
  (e.g. KDE Connect) work out of the box.
- Repeat (off / all / one) and shuffle modes.
- Volume control (`+` / `-`).
- Chrome single-process mode enabled by default to minimise memory usage.

#### TUI
- Full-screen Bubble Tea TUI with alt-screen support.
- Animated bear mascot: sleeps when idle, dances when music plays.
- Pulsing braille spinner during loading and buffering.
- Real-time search panel (`/`) — searches the Apple Music catalog; results
  stream in as you type.
- Queue panel (`q`) — shows upcoming tracks; add with `tab`, skip with `n`/`p`.
- Library panel (`l`) — browse personal playlists, albums and tracks with tab
  navigation.
- Now Playing bar: track, artist, album, progress bar, position / duration.
- Two-line status bar with mode indicator and command palette.
- Command palette (`:`) — `:save <name>` saves the current queue as a playlist.
- Vibe panel with mood/energy display.
- Discovery: automatically queues a related song ~30 s before the current
  track ends.
- Favorites (`f`) — love / unlove the current track.
- Color-tuned palette with lipgloss styles.
- Loading screen with live progress (Chrome download %, auth status, engine
  init).
- Demo mode (`--demo`) for UI development without an Apple account.

#### Auth & Configuration
- `vibez auth login` — opens the system browser for Apple Music OAuth; token
  saved to `~/.config/vibez/config.json`.
- `vibez auth status` / `vibez auth logout` subcommands.
- Auto-detection of the Apple Music storefront from the user account.
- Apple Developer Token embedded at build time (obfuscated with garble in
  release builds).
- `scripts/gen-devtoken` — helper to generate a signed MusicKit JWT from a
  `.p8` private key.

#### Distribution
- Flatpak bundle (amd64) published to GitHub Releases.
- GoReleaser pipeline: garble-obfuscated binary, `tar.gz` + checksums.
- GitHub Actions release workflow: build → Flatpak prep → Flatpak bundle.

### Fixed
- Unplayable and region-restricted catalog tracks silently skipped (multi-layer
  `CONTENT_RESTRICTED` / `NOT_FOUND` / `CONTENT_EQUIVALENT` handling).
- Spurious auto-advance on manual `next` / `previous`.
- Queue panel overlay and key conflicts resolved.
- Playlist save reliability improvements.
- `ERR_CERT_VERIFIER_CHANGED` breaking MusicKit.js CDN load in Chrome.
- Bear mascot returning to idle state on `n` (next) keypress.
- MPRIS already triggers desktop-environment notifications — removed duplicate
  custom notification.

---

[Unreleased]: https://github.com/simonepelosi/vibez/compare/v2.2.3...HEAD
[2.2.3]: https://github.com/simonepelosi/vibez/compare/v2.2.2...v2.2.3
[2.2.2]: https://github.com/simonepelosi/vibez/compare/v2.2.1...v2.2.2
[2.2.1]: https://github.com/simonepelosi/vibez/compare/v2.2.0...v2.2.1
[2.2.0]: https://github.com/simonepelosi/vibez/compare/v2.1.0...v2.2.0
[2.1.0]: https://github.com/simonepelosi/vibez/compare/v2.0.8...v2.1.0
[2.0.8]: https://github.com/simonepelosi/vibez/compare/v2.0.7...v2.0.8
[2.0.7]: https://github.com/simonepelosi/vibez/compare/v2.0.6...v2.0.7
[2.0.6]: https://github.com/simonepelosi/vibez/compare/v2.0.5...v2.0.6
[2.0.5]: https://github.com/simonepelosi/vibez/compare/v2.0.4...v2.0.5
[2.0.4]: https://github.com/simonepelosi/vibez/compare/v2.0.3...v2.0.4
[2.0.3]: https://github.com/simonepelosi/vibez/compare/v2.0.2...v2.0.3
[2.0.2]: https://github.com/simonepelosi/vibez/compare/v2.0.1...v2.0.2
[2.0.1]: https://github.com/simonepelosi/vibez/compare/v2.0.0...v2.0.1
[2.0.0]: https://github.com/simonepelosi/vibez/compare/v1.1.2...v2.0.0
[1.1.2]: https://github.com/simonepelosi/vibez/compare/v1.1.1...v1.1.2
[1.1.1]: https://github.com/simonepelosi/vibez/compare/v1.1.0...v1.1.1
[1.1.0]: https://github.com/simonepelosi/vibez/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/simonepelosi/vibez/compare/v0.9.2...v1.0.0
[0.9.2]: https://github.com/simonepelosi/vibez/compare/v0.9.1...v0.9.2
[0.9.1]: https://github.com/simonepelosi/vibez/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/simonepelosi/vibez/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/simonepelosi/vibez/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/simonepelosi/vibez/compare/v0.6.1...v0.7.0
[0.6.1]: https://github.com/simonepelosi/vibez/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/simonepelosi/vibez/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/simonepelosi/vibez/compare/v0.4.1...v0.5.0

[0.4.1]: https://github.com/simonepelosi/vibez/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/simonepelosi/vibez/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/simonepelosi/vibez/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/simonepelosi/vibez/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/simonepelosi/vibez/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/simonepelosi/vibez/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/simonepelosi/vibez/compare/v0.0.9...v0.1.0
[0.0.9]: https://github.com/simonepelosi/vibez/compare/v0.0.8...v0.0.9
[0.0.8]: https://github.com/simonepelosi/vibez/compare/v0.0.7...v0.0.8
[0.0.7]: https://github.com/simonepelosi/vibez/compare/v0.0.6...v0.0.7
[0.0.6]: https://github.com/simonepelosi/vibez/compare/v0.0.5...v0.0.6
[0.0.5]: https://github.com/simonepelosi/vibez/compare/v0.0.4...v0.0.5
[0.0.4]: https://github.com/simonepelosi/vibez/compare/v0.0.3...v0.0.4
[0.0.3]: https://github.com/simonepelosi/vibez/compare/v0.0.2...v0.0.3
[0.0.2]: https://github.com/simonepelosi/vibez/compare/v0.0.1...v0.0.2
[0.0.1]: https://github.com/simonepelosi/vibez/releases/tag/v0.0.1
