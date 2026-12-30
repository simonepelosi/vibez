package vibe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/provider"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("body read error") }
func (failingReader) Close() error             { return nil }

type nilPlanPlanner struct{}

func (nilPlanPlanner) Name() string                                             { return "nil-planner" }
func (nilPlanPlanner) Plan(_ context.Context, _ PlanRequest) (*VibePlan, error) { return nil, nil }

type okPlanPlanner struct{}

func (okPlanPlanner) Name() string { return "ok-planner" }
func (okPlanPlanner) Plan(_ context.Context, _ PlanRequest) (*VibePlan, error) {
	return &VibePlan{Action: ActionPlayNow, SearchQueries: []string{"ambient"}, Backend: "ok"}, nil
}

func TestPlanner_TokenUsageSanitizeInferAndHelpers(t *testing.T) {
	// TokenUsage.Total, Format (total-only), normalizeTokenUsage, EstimateTokens, EstimateTokenUsage.
	uSum := TokenUsage{InputTokens: 40, OutputTokens: 10}
	if got := uSum.Total(); got != 50 {
		t.Errorf("TokenUsage.Total() = %d, want 50", got)
	}
	uTotOnly := TokenUsage{TotalTokens: 120}
	if got := uTotOnly.Format(); got != "120 tok" {
		t.Errorf("TokenUsage(total only).Format() = %q, want 120 tok", got)
	}
	norm := normalizeTokenUsage(TokenUsage{InputTokens: 12, OutputTokens: 8})
	if norm.TotalTokens != 20 {
		t.Errorf("normalizeTokenUsage = %+v, want TotalTokens=20", norm)
	}
	if got := EstimateTokens("   "); got != 0 {
		t.Errorf("EstimateTokens(blank) = %d, want 0", got)
	}
	if got := EstimateTokenUsage("", "   "); got.Total() != 0 {
		t.Errorf("EstimateTokenUsage(empty) = %+v, want zero", got)
	}

	// SanitizePlan: nil input, unknown action with playerIdle=false, long explanation truncation,
	// >maxSeedTracks + empty + duplicate seeds, >maxSearchQueries + empty + duplicate queries,
	// empty + duplicate excludes.
	nilSan := SanitizePlan(nil, false)
	if nilSan.Action != ActionQueueAppend {
		t.Errorf("SanitizePlan(nil, false).Action = %q, want queue_append", nilSan.Action)
	}

	seeds := make([]SeedTrack, 0, maxSeedTracks+5)
	seeds = append(seeds,
		SeedTrack{Artist: "", Title: "Missing Artist"},
		SeedTrack{Artist: "Air", Title: "Kelly"},
		SeedTrack{Artist: "air", Title: "KELLY"}, // duplicate
	)
	for i := range maxSeedTracks + 2 {
		seeds = append(seeds, SeedTrack{Artist: fmt.Sprintf("Artist%d", i), Title: fmt.Sprintf("Song%d", i)})
	}
	san := SanitizePlan(&VibePlan{
		Action:         "bogus",
		Explanation:    strings.Repeat("x", maxExplanationRunes+20),
		SeedTracks:     seeds,
		SearchQueries:  []string{"", "q1", "Q1", "q2", "q3", "q4", "q5"},
		ExcludeArtists: []string{"", "Bad Band", "bad band", "Other"},
	}, false)
	if san.Action != ActionQueueAppend {
		t.Errorf("Action = %q, want queue_append", san.Action)
	}
	if !strings.HasSuffix(san.Explanation, "…") {
		t.Errorf("Explanation not truncated: %q", san.Explanation)
	}
	if len(san.SeedTracks) != maxSeedTracks {
		t.Errorf("len(SeedTracks) = %d, want %d", len(san.SeedTracks), maxSeedTracks)
	}
	if len(san.SearchQueries) != maxSearchQueries {
		t.Errorf("len(SearchQueries) = %d, want %d", len(san.SearchQueries), maxSearchQueries)
	}
	if len(san.ExcludeArtists) != 2 {
		t.Errorf("len(ExcludeArtists) = %d, want 2", len(san.ExcludeArtists))
	}

	// inferPromptAction all branches.
	if got := inferPromptAction("play next jazz", false); got != ActionPlayNext {
		t.Errorf("inferPromptAction(play next) = %q", got)
	}
	if got := inferPromptAction("start radio from this", false); got != ActionStartRadio {
		t.Errorf("inferPromptAction(start radio) = %q", got)
	}
	if got := inferPromptAction("add to queue please", true); got != ActionQueueAppend {
		t.Errorf("inferPromptAction(add to queue) = %q", got)
	}

	// KeywordAgent.Plan empty prompt error.
	if _, err := (&KeywordAgent{}).Plan(context.Background(), PlanRequest{Prompt: "\x1b[31m   "}); err == nil {
		t.Error("expected empty vibe prompt error")
	}

	// noRedirectHTTPClient refuses redirects.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer redirSrv.Close()
	c := noRedirectHTTPClient(2 * time.Second)
	resp, err := c.Get(redirSrv.URL)
	if err != nil {
		t.Fatalf("noRedirectHTTPClient.Get: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("noRedirectHTTPClient followed redirect: status=%d, want 302", resp.StatusCode)
	}

	// validateRuntimeURL: url.Parse error and empty hostname.
	if err := validateRuntimeURL("://bad", false); err == nil {
		t.Error("expected url.Parse error")
	}
	if err := validateRuntimeURL("http:///path", false); err == nil {
		t.Error("expected missing host error")
	}

	// buildUserMessage: QueueSummary (>10 + blank), Skipped (>10 + blank), LocalIndex (blank lines + >4096 bytes).
	queueItems := make([]string, 0, 13)
	queueItems = append(queueItems, "  ")
	for i := range 12 {
		queueItems = append(queueItems, fmt.Sprintf("Artist %d — Track %d", i, i))
	}
	skippedItems := make([]string, 0, 13)
	skippedItems = append(skippedItems, "\x1b[0m")
	for i := range 12 {
		skippedItems = append(skippedItems, fmt.Sprintf("Skip %d — Song %d", i, i))
	}
	var bigIndex strings.Builder
	bigIndex.WriteString("\n\n")
	for i := range 200 {
		fmt.Fprintf(&bigIndex, "- Artist %03d — Long Track Title Number %03d [Album %03d]\n", i, i, i)
	}
	msg := buildUserMessage(PlanRequest{
		Prompt:       "chill",
		QueueSummary: queueItems,
		Skipped:      skippedItems,
		LocalIndex:   bigIndex.String(),
	})
	if !strings.Contains(msg, "queued:") || !strings.Contains(msg, "skipped:") || !strings.Contains(msg, "local_library:") {
		t.Errorf("buildUserMessage missing expected sections: %s", msg)
	}

	// extractJSONObject & findMatchingBrace edge cases.
	if got := extractJSONObject("prefix {invalid json} suffix"); got != "{invalid json}" {
		t.Errorf("extractJSONObject(invalid braces) = %q", got)
	}
	if got := extractJSONObject("no braces here"); got != "no braces here" {
		t.Errorf("extractJSONObject(plain) = %q", got)
	}
	if idx, ok := findMatchingBrace("{unclosed", 0); ok || idx != -1 {
		t.Errorf("findMatchingBrace(unclosed) = (%d, %v), want (-1, false)", idx, ok)
	}
}

func TestOllamaAndOpenAICompat_AllErrorAndEdgePaths(t *testing.T) {
	// Defaults: baseURL, client, prefix, Name.
	opDef := &OllamaPlanner{}
	if opDef.baseURL() != defaultOllamaBaseURL {
		t.Errorf("OllamaPlanner.baseURL() = %q", opDef.baseURL())
	}
	if opDef.client() == nil {
		t.Error("OllamaPlanner.client() = nil")
	}

	oaDef := &OpenAICompatPlanner{}
	if oaDef.prefix() != "lmstudio" || oaDef.baseURL() != defaultLMStudioBaseURL || oaDef.Name() != "lmstudio" || oaDef.client() == nil {
		t.Errorf("OpenAICompatPlanner defaults unexpected: prefix=%q url=%q name=%q", oaDef.prefix(), oaDef.baseURL(), oaDef.Name())
	}
	oaLlama := &OpenAICompatPlanner{BackendName: "llama-server"}
	if oaLlama.baseURL() != defaultLlamaCppBaseURL {
		t.Errorf("llamacpp default baseURL = %q, want %q", oaLlama.baseURL(), defaultLlamaCppBaseURL)
	}

	// Cancelled ctx for default-URL probes so they never touch network/ports.
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := probeOllamaWithPolicy(canceledCtx, "", "", nil, false); err == nil {
		t.Error("expected canceled probeOllamaWithPolicy error")
	}
	if _, err := ProbeOpenAICompat(canceledCtx, "", "", nil); err == nil {
		t.Error("expected canceled ProbeOpenAICompat error")
	}

	// Invalid runtime URLs in probe and Plan.
	if _, err := probeOllamaWithPolicy(context.Background(), "http://example.com:11434", "", nil, false); err == nil {
		t.Error("expected invalid URL error in probeOllamaWithPolicy")
	}
	if _, err := probeOpenAICompatWithPolicy(context.Background(), "http://example.com:1234", "", nil, false); err == nil {
		t.Error("expected invalid URL error in probeOpenAICompatWithPolicy")
	}
	if _, err := (&OllamaPlanner{BaseURL: "http://example.com:11434"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected invalid URL error in OllamaPlanner.Plan")
	}
	if _, err := (&OpenAICompatPlanner{BaseURL: "http://example.com:1234"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected invalid URL error in OpenAICompatPlanner.Plan")
	}

	// httpNewRequestWithContext failures across all 4 call sites.
	origNewReq := httpNewRequestWithContext
	t.Cleanup(func() { httpNewRequestWithContext = origNewReq })
	httpNewRequestWithContext = func(context.Context, string, string, io.Reader) (*http.Request, error) {
		return nil, errors.New("req build fail")
	}
	if _, err := probeOllamaWithPolicy(context.Background(), "http://127.0.0.1:11434", "", nil, false); err == nil {
		t.Error("expected NewRequest error in probeOllamaWithPolicy")
	}
	if _, err := (&OllamaPlanner{BaseURL: "http://127.0.0.1:11434", Model: "m"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected NewRequest error in OllamaPlanner.Plan")
	}
	if _, err := probeOpenAICompatWithPolicy(context.Background(), "http://127.0.0.1:1234", "", nil, false); err == nil {
		t.Error("expected NewRequest error in probeOpenAICompatWithPolicy")
	}
	if _, err := (&OpenAICompatPlanner{BaseURL: "http://127.0.0.1:1234", Model: "m"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected NewRequest error in OpenAICompatPlanner.Plan")
	}
	httpNewRequestWithContext = origNewReq

	// jsonMarshal failures in both Plan methods.
	origMarshal := jsonMarshal
	t.Cleanup(func() { jsonMarshal = origMarshal })
	jsonMarshal = func(any) ([]byte, error) { return nil, errors.New("marshal fail") }
	if _, err := (&OllamaPlanner{BaseURL: "http://127.0.0.1:11434", Model: "m"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected jsonMarshal error in OllamaPlanner.Plan")
	}
	if _, err := (&OpenAICompatPlanner{BaseURL: "http://127.0.0.1:1234", Model: "m"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected jsonMarshal error in OpenAICompatPlanner.Plan")
	}
	jsonMarshal = origMarshal

	// Failing body ReadAll client and failing Do client.
	badBodyClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: failingReader{}, Header: make(http.Header)}, nil
		}),
	}
	errDoClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, errors.New("dial refused")
		}),
	}

	if _, err := probeOllamaWithPolicy(context.Background(), "http://127.0.0.1:11434", "", badBodyClient, false); err == nil {
		t.Error("expected ReadAll error in probeOllamaWithPolicy")
	}
	if _, err := (&OllamaPlanner{BaseURL: "http://127.0.0.1:11434", Model: "m", Client: badBodyClient}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected ReadAll error in OllamaPlanner.Plan")
	}
	if _, err := (&OllamaPlanner{BaseURL: "http://127.0.0.1:11434", Model: "m", Client: errDoClient}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected Do error in OllamaPlanner.Plan")
	}
	if _, err := probeOpenAICompatWithPolicy(context.Background(), "http://127.0.0.1:1234", "", badBodyClient, false); err == nil {
		t.Error("expected ReadAll error in probeOpenAICompatWithPolicy")
	}
	if _, err := (&OpenAICompatPlanner{BaseURL: "http://127.0.0.1:1234", Model: "m", Client: badBodyClient}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected ReadAll error in OpenAICompatPlanner.Plan")
	}
	if _, err := (&OpenAICompatPlanner{BaseURL: "http://127.0.0.1:1234", Model: "m", Client: errDoClient}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected Do error in OpenAICompatPlanner.Plan")
	}
	if _, err := (&OpenAICompatPlanner{BaseURL: "http://127.0.0.1:1234", Client: errDoClient}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected probe error in OpenAICompatPlanner.Plan when Model empty")
	}

	// Parameterized mock HTTP server covering all JSON / status / model-selection / empty-plan paths.
	var tagsBody, chatBody, modelsBody, compBody string
	tagsStatus, chatStatus, modelsStatus, compStatus := http.StatusOK, http.StatusOK, http.StatusOK, http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.WriteHeader(tagsStatus)
			_, _ = w.Write([]byte(tagsBody))
		case "/api/chat":
			w.WriteHeader(chatStatus)
			_, _ = w.Write([]byte(chatBody))
		case "/v1/models":
			w.WriteHeader(modelsStatus)
			_, _ = w.Write([]byte(modelsBody))
		case "/v1/chat/completions":
			w.WriteHeader(compStatus)
			_, _ = w.Write([]byte(compBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Ollama probe edge cases: bad JSON, empty models, preferred model prefix match, embed-only fallback.
	tagsBody = "{bad"
	if _, err := ProbeOllama(context.Background(), srv.URL, "", srv.Client()); err == nil {
		t.Error("expected ProbeOllama bad JSON error")
	}
	tagsBody = `{"models":[]}`
	if _, err := ProbeOllama(context.Background(), srv.URL, "", srv.Client()); err == nil {
		t.Error("expected ProbeOllama empty models error")
	}
	tagsBody = `{"models":[{"name":"nomic-embed-text:latest"},{"name":"qwen3:8b"}]}`
	if got, err := ProbeOllama(context.Background(), srv.URL, "qwen3", srv.Client()); err != nil || got != "qwen3:8b" {
		t.Errorf("ProbeOllama(preferred) = (%q, %v), want qwen3:8b", got, err)
	}
	tagsBody = `{"models":[{"name":"nomic-embed-text:latest"}]}`
	if got, err := ProbeOllama(context.Background(), srv.URL, "", srv.Client()); err != nil || got != "nomic-embed-text:latest" {
		t.Errorf("ProbeOllama(embed-only) = (%q, %v), want nomic-embed-text:latest", got, err)
	}

	// Ollama Plan: lazy model detection + status 500 + bad envelope + bad plan + empty plan.
	tagsBody = `{"models":[{"name":"qwen3:8b"}]}`
	chatStatus = http.StatusInternalServerError
	chatBody = "oops"
	if _, err := (&OllamaPlanner{BaseURL: srv.URL, Client: srv.Client()}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected Ollama status 500 error")
	}
	chatStatus = http.StatusOK
	chatBody = "{bad"
	if _, err := (&OllamaPlanner{BaseURL: srv.URL, Model: "qwen3:8b", Client: srv.Client()}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected Ollama decode envelope error")
	}
	chatBody = `{"message":{"content":"not-json"}}`
	if _, err := (&OllamaPlanner{BaseURL: srv.URL, Model: "qwen3:8b", Client: srv.Client()}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected Ollama decode plan error")
	}
	chatBody = `{"message":{"content":"{}"}}`
	if _, err := (&OllamaPlanner{BaseURL: srv.URL, Model: "qwen3:8b", Client: srv.Client()}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected Ollama empty plan error")
	}

	// OpenAICompat probe edge cases: bad JSON, empty data, preferred model, embed skipped, embed-only fallback.
	modelsBody = "{bad"
	if _, err := ProbeOpenAICompat(context.Background(), srv.URL, "", srv.Client()); err == nil {
		t.Error("expected ProbeOpenAICompat bad JSON error")
	}
	modelsBody = `{"data":[]}`
	if _, err := ProbeOpenAICompat(context.Background(), srv.URL, "", srv.Client()); err == nil {
		t.Error("expected ProbeOpenAICompat empty data error")
	}
	modelsBody = `{"data":[{"id":"text-embedding-3"},{"id":"mistral-7b"}]}`
	if got, err := ProbeOpenAICompat(context.Background(), srv.URL, "mistral-7b", srv.Client()); err != nil || got != "mistral-7b" {
		t.Errorf("ProbeOpenAICompat(preferred) = (%q, %v), want mistral-7b", got, err)
	}
	if got, err := ProbeOpenAICompat(context.Background(), srv.URL, "", srv.Client()); err != nil || got != "mistral-7b" {
		t.Errorf("ProbeOpenAICompat(skip embed) = (%q, %v), want mistral-7b", got, err)
	}
	modelsBody = `{"data":[{"id":"text-embedding-3"}]}`
	if got, err := ProbeOpenAICompat(context.Background(), srv.URL, "", srv.Client()); err != nil || got != "text-embedding-3" {
		t.Errorf("ProbeOpenAICompat(embed-only) = (%q, %v), want text-embedding-3", got, err)
	}

	// OpenAICompat Plan: lazy model detection + status 500 + bad choices + bad plan + empty plan.
	modelsBody = `{"data":[{"id":"mistral-7b"}]}`
	compStatus = http.StatusInternalServerError
	compBody = "err"
	if _, err := (&OpenAICompatPlanner{BaseURL: srv.URL, Client: srv.Client()}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected OpenAICompat status 500 error")
	}
	compStatus = http.StatusOK
	compBody = `{"choices":[]}`
	if _, err := (&OpenAICompatPlanner{BaseURL: srv.URL, Model: "mistral-7b", Client: srv.Client()}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected OpenAICompat empty choices error")
	}
	compBody = `{"choices":[{"message":{"content":"not-json"}}]}`
	if _, err := (&OpenAICompatPlanner{BaseURL: srv.URL, Model: "mistral-7b", Client: srv.Client()}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected OpenAICompat decode plan error")
	}
	compBody = `{"choices":[{"message":{"content":"{}"}}]}`
	if _, err := (&OpenAICompatPlanner{BaseURL: srv.URL, Model: "mistral-7b", Client: srv.Client()}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected OpenAICompat empty plan error")
	}
}

func TestDetectPlannerAvailableBackendsAndFallback_AllBranches(t *testing.T) {
	// DetectOptions.appleFMProbe default returns non-nil function (ProbeAppleFM).
	if fn := (DetectOptions{}).appleFMProbe(); fn == nil {
		t.Fatal("DetectOptions{}.appleFMProbe() = nil")
	}

	ollamaOnlySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{{"name": "qwen3"}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ollamaOnlySrv.Close()

	openaiOnlySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "llama3"}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer openaiOnlySrv.Close()

	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer deadSrv.Close()

	noFM := func(context.Context, bool) (string, error) { return "", errAppleFMUnsupported }
	failLookup := func(string) (string, error) { return "", errors.New("missing") }
	okLookup := func(agent string) (string, error) { return "/bin/" + agent, nil }

	// Explicit backends with Endpoint fallback and probe/lookup failures.
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "ollama", Endpoint: ollamaOnlySrv.URL, Client: ollamaOnlySrv.Client()}); p.Name() != "ollama:qwen3" {
		t.Errorf("ollama with Endpoint = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "ollama", Endpoint: deadSrv.URL, Client: deadSrv.Client()}); p.Name() != "keyword" {
		t.Errorf("ollama probe fail = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "openai", Endpoint: openaiOnlySrv.URL, Client: openaiOnlySrv.Client()}); p.Name() != "openai:llama3" {
		t.Errorf("openai with Endpoint = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "lmstudio", Endpoint: deadSrv.URL, Client: deadSrv.Client()}); p.Name() != "keyword" {
		t.Errorf("lmstudio probe fail = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "llamacpp", Endpoint: openaiOnlySrv.URL, Client: openaiOnlySrv.Client()}); p.Name() != "llamacpp:llama3" {
		t.Errorf("llamacpp with Endpoint = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "llamacpp", Endpoint: deadSrv.URL, Client: deadSrv.Client()}); p.Name() != "keyword" {
		t.Errorf("llamacpp probe fail = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "keyword"}); p.Name() != "keyword" {
		t.Errorf("keyword backend = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "apple-fm", AppleFMProbe: noFM}); p.Name() != "keyword" {
		t.Errorf("apple-fm fail = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "gemini-acp", ACPLookup: failLookup}); p.Name() != "keyword" {
		t.Errorf("gemini-acp fail = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "claude", CLILookup: failLookup}); p.Name() != "keyword" {
		t.Errorf("claude fail = %q", p.Name())
	}

	// Auto mode with Endpoint: Ollama match, then OpenAI match.
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "auto", Endpoint: ollamaOnlySrv.URL, Client: ollamaOnlySrv.Client(), AppleFMProbe: noFM}); p.Name() != "ollama:qwen3" {
		t.Errorf("auto Endpoint ollama = %q", p.Name())
	}
	if p := DetectPlanner(context.Background(), DetectOptions{Backend: "auto", Endpoint: openaiOnlySrv.URL, Client: openaiOnlySrv.Client(), AppleFMProbe: noFM}); p.Name() != "local:llama3" {
		t.Errorf("auto Endpoint openai = %q", p.Name())
	}
	// Auto mode without Endpoint: Ollama fails, LM Studio succeeds.
	if p := DetectPlanner(context.Background(), DetectOptions{
		Backend:       "auto",
		OllamaBaseURL: deadSrv.URL,
		LMStudioURL:   openaiOnlySrv.URL,
		Client:        openaiOnlySrv.Client(),
		AppleFMProbe:  noFM,
	}); p.Name() != "lmstudio:llama3" {
		t.Errorf("auto fallback to lmstudio = %q", p.Name())
	}

	// AvailableBackends with ollama, lmstudio, CLI, and ACP all available.
	avail := AvailableBackends(context.Background(), DetectOptions{
		OllamaBaseURL: ollamaOnlySrv.URL,
		LMStudioURL:   openaiOnlySrv.URL,
		Client:        ollamaOnlySrv.Client(),
		AppleFMProbe:  noFM,
		CLILookup:     okLookup,
		ACPLookup:     okLookup,
	})
	for _, want := range []string{"ollama", "lmstudio", "omp", "gemini-acp", "keyword"} {
		if !slices.Contains(avail, want) {
			t.Errorf("AvailableBackends = %v, missing %q", avail, want)
		}
	}

	// PlanWithFallback: primary succeeds, primary returns (nil, nil), fallback fails on empty prompt.
	if plan, err := PlanWithFallback(context.Background(), okPlanPlanner{}, PlanRequest{Prompt: "chill"}); err != nil || plan.Backend != "ok" {
		t.Errorf("PlanWithFallback(ok) = (%+v, %v)", plan, err)
	}
	if plan, err := PlanWithFallback(context.Background(), nilPlanPlanner{}, PlanRequest{Prompt: "chill"}); err != nil || !strings.Contains(plan.FallbackReason, "returned empty plan") {
		t.Errorf("PlanWithFallback(nil plan) = (%+v, %v)", plan, err)
	}
	if _, err := PlanWithFallback(context.Background(), nilPlanPlanner{}, PlanRequest{Prompt: ""}); err == nil {
		t.Error("expected PlanWithFallback error on empty prompt")
	}
}

func TestResolver_AllEdgeCases(t *testing.T) {
	// 1. nil provider.
	if _, err := ResolvePlan(context.Background(), nil, &VibePlan{}, "chill", 5); err == nil {
		t.Fatal("expected error for nil provider")
	}

	// 2. nil plan + maxTracks <= 0 + rawQuery fallback with warnings + unordered shuffle + maxTracks cap + duplicate track.
	prov := &stubSearchProvider{
		results: map[string]*provider.SearchResult{
			"ambient": {
				Warnings: []string{"partial catalog"},
				Tracks: []provider.Track{
					{ID: "1", Artist: "A", Title: "T1"},
					{ID: "1b", Artist: "A", Title: "T1"}, // duplicate skipped
					{ID: "2", Artist: "B", Title: "T2"},
					{ID: "3", Artist: "C", Title: "T3"},
				},
			},
		},
	}
	out, err := ResolvePlan(context.Background(), prov, nil, "ambient", 0)
	if err != nil || len(out.Tracks) != 3 || len(out.Warnings) != 1 {
		t.Fatalf("ResolvePlan(nil plan, maxTracks=0) = (%+v, %v)", out, err)
	}

	// 3. Seed error/nil, seed warnings, query warnings, unordered fallbackPool shuffle, maxTracks break in query loop.
	prov2 := &stubSearchProvider{
		results: map[string]*provider.SearchResult{
			"Good Artist Good Song": {
				Warnings: []string{"seed warn"},
				Tracks:   []provider.Track{{ID: "s1", Artist: "Good Artist", Title: "Good Song"}},
			},
			"q1": {
				Warnings: []string{"query warn"},
				Tracks: []provider.Track{
					{ID: "q1", Artist: "X1", Title: "Y1"},
					{ID: "q2", Artist: "X2", Title: "Y2"},
					{ID: "q3", Artist: "X3", Title: "Y3"},
				},
			},
		},
	}
	errSeedProv := &conditionalErrProvider{
		base:     prov2,
		errQuery: "Fail Artist Fail Song",
	}
	out2, err := ResolvePlan(context.Background(), errSeedProv, &VibePlan{
		Ordered: false,
		SeedTracks: []SeedTrack{
			{Artist: "Fail Artist", Title: "Fail Song"},
			{Artist: "Good Artist", Title: "Good Song"},
			{Artist: " ", Title: " "}, // empty seed skipped in dedupeSeedTracks
		},
		SearchQueries: []string{"q1"},
	}, "fallback", 2)
	if err != nil || len(out2.Tracks) != 2 {
		t.Fatalf("ResolvePlan(maxTracks=2) = (%+v, %v)", out2, err)
	}

	// 4. Raw query fallback hit when seeds & search queries return nothing, including maxTracks break and shuffle.
	rawProv := &stubSearchProvider{
		results: map[string]*provider.SearchResult{
			"raw query": {
				Warnings: []string{"raw warn"},
				Tracks: []provider.Track{
					{ID: "r1", Artist: "R1", Title: "S1"},
					{ID: "r2", Artist: "R2", Title: "S2"},
					{ID: "r3", Artist: "R3", Title: "S3"},
				},
			},
		},
	}
	outRaw, err := ResolvePlan(context.Background(), rawProv, &VibePlan{
		Ordered:       false,
		SearchQueries: []string{"empty query"},
	}, "raw query", 2)
	if err != nil || len(outRaw.Tracks) != 2 || len(outRaw.Warnings) != 1 {
		t.Fatalf("ResolvePlan(raw fallback) = (%+v, %v)", outRaw, err)
	}

	// 5. No results and no reasons -> noResultsError without parentheses.
	emptyProv := &stubSearchProvider{}
	if _, err := ResolvePlan(context.Background(), emptyProv, &VibePlan{}, "nothing", 5); err == nil || strings.Contains(err.Error(), "(") {
		t.Errorf("ResolvePlan(empty no reasons) err = %v, want plain no results error", err)
	}

	// 6. bestSeedMatch: empty candidates, partial title + partial artist match, no match >= 50.
	if got := bestSeedMatch(SeedTrack{Artist: "A", Title: "B"}, nil); got != nil {
		t.Errorf("bestSeedMatch(nil) = %v, want nil", got)
	}
	gotPartial := bestSeedMatch(
		SeedTrack{Artist: "Daft Punk", Title: "Around the World"},
		[]provider.Track{{ID: "p1", Artist: "Daft Punk & Friends", Title: "Around the World Live"}},
	)
	if gotPartial == nil || gotPartial.ID != "p1" {
		t.Errorf("bestSeedMatch(partial) = %+v, want p1", gotPartial)
	}
	if got := bestSeedMatch(
		SeedTrack{Artist: "Artist A", Title: "Song A"},
		[]provider.Track{{ID: "x", Artist: "Completely Different", Title: "Unrelated"}},
	); got != nil {
		t.Errorf("bestSeedMatch(unrelated) = %+v, want nil", got)
	}

	// 7. normalizeSongTitle: unclosed paren, " - ", " feat.", " ft.".
	if got := normalizeSongTitle("Dreams (unclosed"); got != "dreams" {
		t.Errorf("normalizeSongTitle(unclosed) = %q, want dreams", got)
	}
	if got := normalizeSongTitle("Dreams - Radio Edit"); got != "dreams" {
		t.Errorf("normalizeSongTitle(dash) = %q, want dreams", got)
	}
	if got := normalizeSongTitle("Get Lucky feat. Pharrell"); got != "get lucky" {
		t.Errorf("normalizeSongTitle(feat.) = %q, want get lucky", got)
	}
	if got := normalizeSongTitle("Get Lucky ft. Pharrell"); got != "get lucky" {
		t.Errorf("normalizeSongTitle(ft.) = %q, want get lucky", got)
	}

	// 8. BuildLocalLibraryIndex: empty slice, missing artist/title skipped, maxLocalSummaryBytes cap.
	if got := BuildLocalLibraryIndex(nil); got != "" {
		t.Errorf("BuildLocalLibraryIndex(nil) = %q, want empty", got)
	}
	manyTracks := make([]provider.Track, 0, 205)
	manyTracks = append(manyTracks, provider.Track{Artist: "", Title: "No Artist"})
	for i := range 200 {
		manyTracks = append(manyTracks, provider.Track{
			Artist: fmt.Sprintf("Artist %03d", i),
			Title:  fmt.Sprintf("Very Long Song Title %03d", i),
			Album:  fmt.Sprintf("Album %03d", i),
		})
	}
	idx := BuildLocalLibraryIndex(manyTracks)
	if len(idx) == 0 || len(idx) > maxLocalSummaryBytes {
		t.Errorf("BuildLocalLibraryIndex(many) len = %d, want (0, %d]", len(idx), maxLocalSummaryBytes)
	}

	// 9. dedupeNormalizedQueries empty.
	if got := dedupeNormalizedQueries(nil); got != nil {
		t.Errorf("dedupeNormalizedQueries(nil) = %v, want nil", got)
	}
}

type conditionalErrProvider struct {
	base     *stubSearchProvider
	errQuery string
}

func (c *conditionalErrProvider) Name() string { return "cond-err" }
func (c *conditionalErrProvider) Search(ctx context.Context, query string) (*provider.SearchResult, error) {
	if query == c.errQuery {
		return nil, errors.New("seed search failed")
	}
	return c.base.Search(ctx, query)
}
func (c *conditionalErrProvider) GetLibraryTracks(ctx context.Context) ([]provider.Track, error) {
	return c.base.GetLibraryTracks(ctx)
}
func (c *conditionalErrProvider) GetLibraryAlbums(ctx context.Context) ([]provider.Album, error) {
	return c.base.GetLibraryAlbums(ctx)
}
func (c *conditionalErrProvider) GetLibraryPlaylists(ctx context.Context) ([]provider.Playlist, error) {
	return c.base.GetLibraryPlaylists(ctx)
}
func (c *conditionalErrProvider) GetPlaylistTracks(ctx context.Context, id string) ([]provider.Track, error) {
	return c.base.GetPlaylistTracks(ctx, id)
}
func (c *conditionalErrProvider) GetCatalogPlaylistTracks(ctx context.Context, id string) ([]provider.Track, error) {
	return c.base.GetCatalogPlaylistTracks(ctx, id)
}
func (c *conditionalErrProvider) GetAlbumTracks(ctx context.Context, id string) ([]provider.Track, error) {
	return c.base.GetAlbumTracks(ctx, id)
}
func (c *conditionalErrProvider) GetLibraryAlbumTracks(ctx context.Context, id string) ([]provider.Track, error) {
	return c.base.GetLibraryAlbumTracks(ctx, id)
}
func (c *conditionalErrProvider) GetArtistAlbums(ctx context.Context, id string) ([]provider.Album, error) {
	return c.base.GetArtistAlbums(ctx, id)
}
func (c *conditionalErrProvider) CreatePlaylist(ctx context.Context, name string, ids []string) (provider.Playlist, error) {
	return c.base.CreatePlaylist(ctx, name, ids)
}
func (c *conditionalErrProvider) SetSongRating(ctx context.Context, id string, r provider.Rating) error {
	return c.base.SetSongRating(ctx, id, r)
}
func (c *conditionalErrProvider) GetSongRating(ctx context.Context, id string) (provider.Rating, error) {
	return c.base.GetSongRating(ctx, id)
}
func (c *conditionalErrProvider) IsAuthenticated() bool { return true }
func (c *conditionalErrProvider) AddToPlaylist(ctx context.Context, pid, tid string) error {
	return c.base.AddToPlaylist(ctx, pid, tid)
}
func (c *conditionalErrProvider) GetRecommendations(ctx context.Context) ([]provider.RecommendationGroup, error) {
	return c.base.GetRecommendations(ctx)
}
func (c *conditionalErrProvider) GetStationTracks(ctx context.Context, id string) ([]provider.Track, error) {
	return c.base.GetStationTracks(ctx, id)
}
