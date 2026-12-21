package vibe

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const fakeAppleFMHelperSrc = `package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
)

func main() {
	if slices.Contains(os.Args[1:], "--check") {
		if reason := os.Getenv("VIBE_FAKE_FM_UNAVAILABLE"); reason != "" {
			fmt.Fprintln(os.Stderr, reason)
			os.Exit(2)
		}
		fmt.Println("available")
		return
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(1)
	}
	var req struct {
		System string ` + "`json:\"system\"`" + `
		User   string ` + "`json:\"user\"`" + `
	}
	if err := json.Unmarshal(raw, &req); err != nil || req.System == "" || req.User == "" {
		fmt.Fprintln(os.Stderr, "invalid stdin payload")
		os.Exit(1)
	}
	// Verify user prompt was never passed via argv.
	if len(os.Args) > 1 {
		fmt.Fprintln(os.Stderr, "unexpected argv")
		os.Exit(1)
	}
	fmt.Println(` + "`" + `{"action":"play_now","explanation":"On-device Apple Silicon focus mix","mood":"focused","energy":0.55,"ordered":true,"seed_tracks":[{"artist":"Tycho","title":"Awake"},{"artist":"Bonobo","title":"Kiara"}],"search_queries":["downtempo electronic"],"exclude_artists":["Nickelback"]}` + "`" + `)
}
`

func TestNormalizeAppleFMBackend(t *testing.T) {
	for _, valid := range []string{"apple-fm", "APPLE-FM", "applefm", "foundationmodels", "foundation-models"} {
		if !NormalizeAppleFMBackend(valid) {
			t.Errorf("NormalizeAppleFMBackend(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "ollama", "apple", "claude"} {
		if NormalizeAppleFMBackend(invalid) {
			t.Errorf("NormalizeAppleFMBackend(%q) = true, want false", invalid)
		}
	}
}

func TestAppleFMPlanner_CheckAndPlan(t *testing.T) {
	fakeHelper := buildFakeBinary(t, "fake-apple-fm", fakeAppleFMHelperSrc)

	if err := checkAppleFMHelper(context.Background(), fakeHelper); err != nil {
		t.Fatalf("checkAppleFMHelper(available): %v", err)
	}

	t.Setenv("VIBE_FAKE_FM_UNAVAILABLE", "unavailable: Apple Intelligence is not enabled")
	if err := checkAppleFMHelper(context.Background(), fakeHelper); err == nil || !strings.Contains(err.Error(), "Apple Intelligence is not enabled") {
		t.Fatalf("checkAppleFMHelper(unavailable) = %v, want reason in error", err)
	}
	t.Setenv("VIBE_FAKE_FM_UNAVAILABLE", "")

	planner := &AppleFMPlanner{
		HelperPath: fakeHelper,
		Timeout:    5 * time.Second,
	}
	if planner.Name() != "apple-fm" {
		t.Fatalf("Name() = %q, want apple-fm", planner.Name())
	}

	plan, err := planner.Plan(context.Background(), PlanRequest{
		Prompt:     "late night Apple Silicon coding",
		PlayerIdle: true,
	})
	if err != nil {
		t.Fatalf("AppleFMPlanner.Plan: %v", err)
	}
	if plan.Backend != "apple-fm" {
		t.Errorf("plan.Backend = %q, want apple-fm", plan.Backend)
	}
	if plan.Action != ActionPlayNow || !plan.Ordered || len(plan.SeedTracks) != 2 {
		t.Errorf("unexpected plan: %+v", plan)
	}
	if !plan.Usage.Estimated || plan.Usage.Total() == 0 {
		t.Errorf("expected non-zero estimated token usage, got %+v", plan.Usage)
	}
}

func TestDetectPlanner_AppleFMAndPrivacyAndAutoOrder(t *testing.T) {
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer closedSrv.Close()

	mockProbeOK := func(_ context.Context, _ bool) (string, error) {
		return "/fake/apple-fm", nil
	}
	mockProbeFail := func(_ context.Context, _ bool) (string, error) {
		return "", errors.New("unavailable")
	}

	// Explicit apple-fm works even with DisableCLI=true (vibe_privacy=local-only).
	p := DetectPlanner(context.Background(), DetectOptions{
		Backend:      "apple-fm",
		DisableCLI:   true,
		AppleFMProbe: mockProbeOK,
	})
	fm, ok := p.(*AppleFMPlanner)
	if !ok || fm.HelperPath != "/fake/apple-fm" {
		t.Fatalf("DetectPlanner(apple-fm, DisableCLI=true) = %#v, want *AppleFMPlanner", p)
	}

	// Auto mode selects apple-fm when Ollama and LM Studio are unreachable.
	autoFM := DetectPlanner(context.Background(), DetectOptions{
		Backend:       "auto",
		OllamaBaseURL: closedSrv.URL,
		LMStudioURL:   closedSrv.URL,
		Client:        closedSrv.Client(),
		AppleFMProbe:  mockProbeOK,
	})
	if _, ok := autoFM.(*AppleFMPlanner); !ok {
		t.Fatalf("DetectPlanner(auto, apple-fm available) = %T, want *AppleFMPlanner", autoFM)
	}

	// AvailableBackends lists apple-fm when available and omits it when unavailable.
	avail := AvailableBackends(context.Background(), DetectOptions{
		OllamaBaseURL: closedSrv.URL,
		LMStudioURL:   closedSrv.URL,
		Client:        closedSrv.Client(),
		DisableCLI:    true,
		AppleFMProbe:  mockProbeOK,
	})
	if !slices.Contains(avail, "apple-fm") {
		t.Errorf("AvailableBackends = %v, want apple-fm", avail)
	}

	unavail := AvailableBackends(context.Background(), DetectOptions{
		OllamaBaseURL: closedSrv.URL,
		LMStudioURL:   closedSrv.URL,
		Client:        closedSrv.Client(),
		DisableCLI:    true,
		AppleFMProbe:  mockProbeFail,
	})
	if slices.Contains(unavail, "apple-fm") {
		t.Errorf("AvailableBackends = %v, did not expect apple-fm", unavail)
	}
}
