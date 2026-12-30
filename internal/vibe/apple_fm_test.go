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

const fakeAppleFMModesSrc = `package main

import (
	"fmt"
	"os"
	"slices"
)

func main() {
	mode := os.Getenv("VIBE_FAKE_FM_MODE")
	if slices.Contains(os.Args[1:], "--check") {
		switch mode {
		case "check_silent_fail":
			os.Exit(2)
		case "check_unexpected":
			fmt.Println("maybe")
			return
		default:
			fmt.Println("available")
			return
		}
	}
	switch mode {
	case "plan_fail_empty":
		fmt.Fprintln(os.Stderr, "helper crashed")
		os.Exit(2)
	case "plan_bad_json_fail":
		fmt.Println("not-json")
		fmt.Fprintln(os.Stderr, "boom")
		os.Exit(2)
	case "plan_bad_json_ok":
		fmt.Println("not-json")
	case "plan_empty":
		fmt.Println("{}")
	default:
		fmt.Println(` + "`" + `{"action":"play_now","explanation":"ok","mood":"chill","energy":0.4,"ordered":false,"seed_tracks":[],"search_queries":["ambient"]}` + "`" + `)
	}
}
`

func TestAppleFM_ProbeAndPlanErrorPaths(t *testing.T) {
	fakeHelper := buildFakeBinary(t, "fake-apple-fm-modes", fakeAppleFMModesSrc)

	// checkAppleFMHelper edge cases.
	if err := checkAppleFMHelper(context.Background(), ""); err == nil {
		t.Fatal("expected error for empty helper path")
	}

	t.Setenv("VIBE_FAKE_FM_MODE", "check_silent_fail")
	if err := checkAppleFMHelper(context.Background(), fakeHelper); err == nil || !strings.Contains(err.Error(), "apple-fm check failed") {
		t.Fatalf("checkAppleFMHelper(silent fail) = %v, want check failed", err)
	}

	t.Setenv("VIBE_FAKE_FM_MODE", "check_unexpected")
	if err := checkAppleFMHelper(context.Background(), fakeHelper); err == nil || !strings.Contains(err.Error(), "unexpected check response") {
		t.Fatalf("checkAppleFMHelper(unexpected) = %v, want unexpected check response", err)
	}
	t.Setenv("VIBE_FAKE_FM_MODE", "")

	// ProbeAppleFM: resolve fails, check fails, and both succeed.
	origResolve := resolveAppleFMHelperFn
	t.Cleanup(func() { resolveAppleFMHelperFn = origResolve })

	resolveAppleFMHelperFn = func(context.Context, bool) (string, error) {
		return "", errors.New("no framework")
	}
	if _, err := ProbeAppleFM(context.Background(), false); err == nil {
		t.Fatal("expected ProbeAppleFM error when resolve fails")
	}

	resolveAppleFMHelperFn = func(context.Context, bool) (string, error) {
		return fakeHelper, nil
	}
	t.Setenv("VIBE_FAKE_FM_MODE", "check_unexpected")
	if _, err := ProbeAppleFM(context.Background(), false); err == nil {
		t.Fatal("expected ProbeAppleFM error when check fails")
	}
	t.Setenv("VIBE_FAKE_FM_MODE", "")
	gotPath, err := ProbeAppleFM(context.Background(), true)
	if err != nil || gotPath != fakeHelper {
		t.Fatalf("ProbeAppleFM() = (%q, %v), want (%q, nil)", gotPath, err, fakeHelper)
	}

	// Plan with empty HelperPath: resolve error, then resolve success.
	resolveAppleFMHelperFn = func(context.Context, bool) (string, error) {
		return "", errors.New("resolve failed")
	}
	if _, err := (&AppleFMPlanner{}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Fatal("expected Plan error when resolveAppleFMHelperFn fails")
	}

	resolveAppleFMHelperFn = func(context.Context, bool) (string, error) {
		return fakeHelper, nil
	}
	plan, err := (&AppleFMPlanner{}).Plan(context.Background(), PlanRequest{Prompt: "chill", PlayerIdle: true})
	if err != nil || len(plan.SearchQueries) != 1 {
		t.Fatalf("Plan(lazy resolve) = (%+v, %v), want 1 query", plan, err)
	}

	// osMkdirTemp failure.
	origMkdirTemp := osMkdirTemp
	t.Cleanup(func() { osMkdirTemp = origMkdirTemp })
	osMkdirTemp = func(string, string) (string, error) {
		return "", errors.New("mkdir temp failed")
	}
	if _, err := (&AppleFMPlanner{HelperPath: fakeHelper}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Fatal("expected Plan error when osMkdirTemp fails")
	}
	osMkdirTemp = origMkdirTemp

	// jsonMarshal failure.
	origMarshal := jsonMarshal
	t.Cleanup(func() { jsonMarshal = origMarshal })
	jsonMarshal = func(any) ([]byte, error) {
		return nil, errors.New("marshal failed")
	}
	if _, err := (&AppleFMPlanner{HelperPath: fakeHelper}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Fatal("expected Plan error when jsonMarshal fails")
	}
	jsonMarshal = origMarshal

	// Helper exit/output error modes.
	p := &AppleFMPlanner{HelperPath: fakeHelper, Timeout: 5 * time.Second}
	for _, tc := range []struct {
		mode    string
		wantSub string
	}{
		{"plan_fail_empty", "apple-fm failed"},
		{"plan_bad_json_fail", "apple-fm error"},
		{"plan_bad_json_ok", "apple-fm decode plan"},
		{"plan_empty", "empty plan"},
	} {
		t.Setenv("VIBE_FAKE_FM_MODE", tc.mode)
		_, err := p.Plan(context.Background(), PlanRequest{Prompt: "chill"})
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("Plan(mode=%s) err = %v, want substring %q", tc.mode, err, tc.wantSub)
		}
	}
}
