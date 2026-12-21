package vibe

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func buildFakeBinary(t *testing.T, name, src string) string {
	t.Helper()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "main.go")
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatalf("write fake helper source: %v", err)
	}
	binName := name
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(dir, binName)
	cmd := exec.Command("go", "build", "-o", binPath, srcPath) //nolint:gosec // G204: compiling local test stub with go build
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fake binary %s: %v\n%s", name, err, string(out))
	}
	return binPath
}

const fakeACPAgentSrc = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

type rpcMsg struct {
	JSONRPC string          ` + "`json:\"jsonrpc\"`" + `
	ID      json.RawMessage ` + "`json:\"id,omitempty\"`" + `
	Method  string          ` + "`json:\"method,omitempty\"`" + `
	Params  json.RawMessage ` + "`json:\"params,omitempty\"`" + `
	Result  json.RawMessage ` + "`json:\"result,omitempty\"`" + `
	Error   *struct {
		Code    int    ` + "`json:\"code\"`" + `
		Message string ` + "`json:\"message\"`" + `
	} ` + "`json:\"error,omitempty\"`" + `
}

func send(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func main() {
	// Support fallback-to-CLI test: when --acp is passed and VIBE_FAKE_FAIL_ACP=1, fail init.
	// When invoked with -p (one-shot CLI mode), return a direct VibePlan JSON.
	if slices.Contains(os.Args[1:], "-p") {
		fmt.Println(` + "`" + `{"action":"play_now","explanation":"cli fallback ok","mood":"chill","energy":0.4,"ordered":false,"seed_tracks":[{"artist":"Air","title":"La Femme d'Argent"}],"search_queries":["french chillout"]}` + "`" + `)
		return
	}
	if os.Getenv("VIBE_FAKE_FAIL_ACP") == "1" {
		fmt.Fprintln(os.Stderr, "flag provided but not defined: --acp")
		os.Exit(2)
	}

	advertiseClose := os.Getenv("VIBE_FAKE_NO_CLOSE") != "1"
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 512*1024)
	sessionSeq := 0
	initCount := 0
	closeCount := 0
	permOutcome := "none"
	fsErrorCode := 0

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg rpcMsg
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			initCount++
			caps := map[string]any{}
			if advertiseClose {
				caps["sessionCapabilities"] = map[string]any{"close": map[string]any{}}
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"protocolVersion":   1,
					"agentCapabilities": caps,
					"agentInfo":         map[string]string{"name": "fake-acp"},
				},
			})

		case "session/new":
			sessionSeq++
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"sessionId": fmt.Sprintf("sess-%d", sessionSeq),
				},
			})

		case "session/close":
			closeCount++
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{},
			})

		case "session/set_model":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{},
			})

		case "session/prompt":
			var p struct {
				SessionID string ` + "`json:\"sessionId\"`" + `
				Prompt    []struct {
					Type string ` + "`json:\"type\"`" + `
					Text string ` + "`json:\"text\"`" + `
				} ` + "`json:\"prompt\"`" + `
			}
			_ = json.Unmarshal(msg.Params, &p)
			promptText := ""
			if len(p.Prompt) > 0 {
				promptText = p.Prompt[0].Text
			}
			if strings.Contains(promptText, "TRIGGER_HANG") {
				if marker := os.Getenv("VIBE_FAKE_HANG_MARKER"); marker != "" {
					_ = os.WriteFile(marker, []byte("in-prompt"), 0o600)
				}
				time.Sleep(15 * time.Second)
				return
			}
			if strings.Contains(promptText, "TRIGGER_PERM_AND_FS") {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      "perm-1",
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"options": []map[string]string{
							{"optionId": "allow-1", "kind": "allow_once"},
							{"optionId": "deny-1", "kind": "reject_always"},
						},
					},
				})
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      "fs-1",
					"method":  "fs/read_text_file",
					"params":  map[string]string{"path": "/etc/passwd"},
				})
				got := 0
				for got < 2 && scanner.Scan() {
					var reply rpcMsg
					if json.Unmarshal(scanner.Bytes(), &reply) != nil {
						continue
					}
					switch string(reply.ID) {
					case "\"perm-1\"":
						var res struct {
							Outcome struct {
								Outcome  string ` + "`json:\"outcome\"`" + `
								OptionID string ` + "`json:\"optionId\"`" + `
							} ` + "`json:\"outcome\"`" + `
						}
						_ = json.Unmarshal(reply.Result, &res)
						permOutcome = res.Outcome.Outcome + ":" + res.Outcome.OptionID
						got++
					case "\"fs-1\"":
						if reply.Error != nil {
							fsErrorCode = reply.Error.Code
						}
						got++
					}
				}
			}

			exp := fmt.Sprintf("pid=%d init=%d sess=%d closed=%d perm=%s fs=%d", os.Getpid(), initCount, sessionSeq, closeCount, permOutcome, fsErrorCode)
			planJSON, _ := json.Marshal(map[string]any{
				"action":         "play_now",
				"explanation":    exp,
				"mood":           "focused",
				"energy":         0.6,
				"ordered":        false,
				"seed_tracks":    []map[string]string{{"artist": "Boards of Canada", "title": "Roygbiv"}},
				"search_queries": []string{"warm idm ambient"},
			})
			half := len(planJSON) / 2
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]string{"type": "text", "text": string(planJSON[:half])},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": p.SessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]string{"type": "text", "text": string(planJSON[half:])},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]int{
						"input_tokens":  120,
						"output_tokens": 45,
					},
				},
			})
		}
	}
}
`

func TestNormalizeACPBackendAndSupportsACP(t *testing.T) {
	cases := map[string]string{
		"gemini-acp":       "gemini",
		"GEMINI-ACP":       "gemini",
		"opencode-acp":     "opencode",
		"codex-acp":        "codex-acp",
		"claude-acp":       "",
		"claude-agent-acp": "",
		"gemini":           "",
		"ollama":           "",
	}
	for in, want := range cases {
		if got := NormalizeACPBackend(in); got != want {
			t.Errorf("NormalizeACPBackend(%q) = %q, want %q", in, got, want)
		}
	}
	for _, agent := range []string{"gemini", "opencode", "codex-acp"} {
		if !SupportsACP(agent) {
			t.Errorf("SupportsACP(%q) = false, want true", agent)
		}
	}
	for _, unsupported := range []string{"ollama", "llm", "claude", "claude-agent-acp"} {
		if SupportsACP(unsupported) {
			t.Errorf("SupportsACP(%q) = true, want false", unsupported)
		}
	}
}

func TestPrepareACPInvocation_HermeticPerAgent(t *testing.T) {
	t.Run("gemini passes --acp and deny-all admin policy", func(t *testing.T) {
		tmp := t.TempDir()
		args, env, err := prepareACPInvocation("gemini", tmp, "gemini-2.5-flash")
		if err != nil {
			t.Fatalf("prepareACPInvocation(gemini): %v", err)
		}
		if len(env) != 0 {
			t.Errorf("gemini acp env = %v, want empty", env)
		}
		policyPath := filepath.Join(tmp, "gemini-policy.toml")
		for _, want := range []string{"--acp", "--approval-mode", "plan", "--extensions", "none", "--admin-policy", policyPath, "--model", "gemini-2.5-flash"} {
			if !slices.Contains(args, want) {
				t.Errorf("gemini acp args %v missing %q", args, want)
			}
		}
		raw, err := os.ReadFile(policyPath) //nolint:gosec // test temp policy file
		if err != nil || !strings.Contains(string(raw), `decision = "deny"`) {
			t.Errorf("gemini policy file missing deny rule: %v", err)
		}
	})

	t.Run("opencode passes acp subcommand and full-deny env", func(t *testing.T) {
		tmp := t.TempDir()
		args, env, err := prepareACPInvocation("opencode", tmp, "")
		if err != nil {
			t.Fatalf("prepareACPInvocation(opencode): %v", err)
		}
		if !slices.Equal(args, []string{"acp"}) {
			t.Errorf("opencode acp args = %v, want [acp]", args)
		}
		if !slices.Contains(env, `OPENCODE_PERMISSION={"*":"deny"}`) {
			t.Errorf("opencode acp env = %v, missing OPENCODE_PERMISSION deny", env)
		}
	})

	t.Run("codex-acp isolates CODEX_HOME with read-only sandbox config", func(t *testing.T) {
		tmp := t.TempDir()
		_, env, err := prepareACPInvocation("codex-acp", tmp, "")
		if err != nil {
			t.Fatalf("prepareACPInvocation(codex-acp): %v", err)
		}
		isolatedHome := filepath.Join(tmp, "codex-home")
		wantEnv := "CODEX_HOME=" + isolatedHome
		if !slices.Contains(env, wantEnv) {
			t.Errorf("codex-acp env = %v, want %q", env, wantEnv)
		}
		cfgRaw, err := os.ReadFile(filepath.Join(isolatedHome, "config.toml")) //nolint:gosec // test temp file
		if err != nil {
			t.Fatalf("read isolated codex config.toml: %v", err)
		}
		cfgText := string(cfgRaw)
		for _, want := range []string{`sandbox_mode = "read-only"`, `approval_policy = "untrusted"`, `[mcp_servers]`} {
			if !strings.Contains(cfgText, want) {
				t.Errorf("codex-acp config.toml missing %q:\n%s", want, cfgText)
			}
		}
	})

	t.Run("rejects unsafe model flag injection", func(t *testing.T) {
		if _, _, err := prepareACPInvocation("gemini", t.TempDir(), "--evil"); err == nil {
			t.Fatal("expected error for model starting with '-'")
		}
	})
}

func TestACPPool_WarmReuse_SessionClose_PermissionDeny_And_IdleReap(t *testing.T) {
	fakeBin := buildFakeBinary(t, "fake-acp", fakeACPAgentSrc)
	pool := NewACPPool(200 * time.Millisecond)
	defer pool.Close()

	planner := &ACPPlanner{
		Agent:      "gemini",
		BinaryPath: fakeBin,
		Model:      "gemini-2.5-flash",
		Timeout:    5 * time.Second,
		Pool:       pool,
	}
	if planner.Name() != "gemini-acp:gemini-2.5-flash" {
		t.Fatalf("Name() = %q, want gemini-acp:gemini-2.5-flash", planner.Name())
	}

	// First prompt: cold starts warm ACP worker, denies permission & fs callback.
	plan1, err := planner.Plan(context.Background(), PlanRequest{
		Prompt:     "late night coding TRIGGER_PERM_AND_FS",
		PlayerIdle: true,
	})
	if err != nil {
		t.Fatalf("first Plan failed: %v", err)
	}
	if !strings.Contains(plan1.Explanation, "init=1 sess=1 closed=0") {
		t.Fatalf("plan1 explanation = %q, want init=1 sess=1 closed=0", plan1.Explanation)
	}
	if !strings.Contains(plan1.Explanation, "perm=selected:deny-1") {
		t.Errorf("plan1 did not reject permission request: %q", plan1.Explanation)
	}
	if !strings.Contains(plan1.Explanation, "fs=-32601") {
		t.Errorf("plan1 did not refuse fs/read_text_file callback: %q", plan1.Explanation)
	}
	if plan1.Usage.InputTokens != 120 || plan1.Usage.OutputTokens != 45 {
		t.Errorf("plan1.Usage = %+v, want 120/45", plan1.Usage)
	}
	if pool.ActiveWorkers() != 1 {
		t.Fatalf("ActiveWorkers() = %d, want 1", pool.ActiveWorkers())
	}

	// Second prompt: reuses the SAME warm process (same pid, init still 1, sess=2)
	// and observes that sess-1 was closed via session/close (closed=1).
	plan2, err := planner.Plan(context.Background(), PlanRequest{
		Prompt:     "ambient focus",
		PlayerIdle: true,
	})
	if err != nil {
		t.Fatalf("second Plan failed: %v", err)
	}
	pid1 := strings.Fields(plan1.Explanation)[0]
	pid2 := strings.Fields(plan2.Explanation)[0]
	if pid1 != pid2 {
		t.Errorf("expected warm process reuse: pid1=%s pid2=%s", pid1, pid2)
	}
	if !strings.Contains(plan2.Explanation, "init=1 sess=2 closed=1") {
		t.Errorf("plan2 explanation = %q, want init=1 sess=2 closed=1", plan2.Explanation)
	}

	// Wait past IdleTTL (200ms) and verify the idle reaper tears down the worker.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && pool.ActiveWorkers() > 0 {
		time.Sleep(30 * time.Millisecond)
	}
	if got := pool.ActiveWorkers(); got != 0 {
		t.Fatalf("ActiveWorkers() after idle TTL = %d, want 0", got)
	}

	// Third prompt after idle reap spawns a fresh worker (new pid, init=1 sess=1 closed=0).
	plan3, err := planner.Plan(context.Background(), PlanRequest{
		Prompt:     "rainy jazz",
		PlayerIdle: true,
	})
	if err != nil {
		t.Fatalf("third Plan after idle reap failed: %v", err)
	}
	if !strings.Contains(plan3.Explanation, "init=1 sess=1 closed=0") {
		t.Errorf("plan3 after reap explanation = %q, want init=1 sess=1 closed=0", plan3.Explanation)
	}
}

func TestACPPool_SkipsSessionCloseWhenNotAdvertised(t *testing.T) {
	fakeBin := buildFakeBinary(t, "fake-acp-noclose", fakeACPAgentSrc)
	t.Setenv("VIBE_FAKE_NO_CLOSE", "1")
	pool := NewACPPool(5 * time.Second)
	defer pool.Close()

	planner := &ACPPlanner{
		Agent:      "opencode",
		BinaryPath: fakeBin,
		Timeout:    5 * time.Second,
		Pool:       pool,
	}
	if _, err := planner.Plan(context.Background(), PlanRequest{Prompt: "first", PlayerIdle: true}); err != nil {
		t.Fatalf("first Plan failed: %v", err)
	}
	plan2, err := planner.Plan(context.Background(), PlanRequest{Prompt: "second", PlayerIdle: true})
	if err != nil {
		t.Fatalf("second Plan failed: %v", err)
	}
	if !strings.Contains(plan2.Explanation, "init=1 sess=2 closed=0") {
		t.Errorf("plan2 explanation = %q, want closed=0 when capability not advertised", plan2.Explanation)
	}
}

func TestACPPool_CancelDiscardsWedgedWorker(t *testing.T) {
	fakeBin := buildFakeBinary(t, "fake-acp-hang", fakeACPAgentSrc)
	pool := NewACPPool(5 * time.Second)
	defer pool.Close()

	planner := &ACPPlanner{
		Agent:      "opencode",
		BinaryPath: fakeBin,
		Timeout:    5 * time.Second,
		Pool:       pool,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	if _, err := planner.Plan(ctx, PlanRequest{Prompt: "TRIGGER_HANG", PlayerIdle: true}); err == nil {
		t.Fatal("expected error when cancelling wedged ACP prompt")
	}
	if got := pool.ActiveWorkers(); got != 0 {
		t.Fatalf("ActiveWorkers() after cancelled prompt = %d, want 0 (wedged worker discarded)", got)
	}
}

func TestACPPool_CloseInterruptsInFlightPromptImmediately(t *testing.T) {
	fakeBin := buildFakeBinary(t, "fake-acp-close", fakeACPAgentSrc)
	marker := filepath.Join(t.TempDir(), "in-prompt")
	t.Setenv("VIBE_FAKE_HANG_MARKER", marker)

	pool := NewACPPool(5 * time.Second)
	planner := &ACPPlanner{
		Agent:      "gemini",
		BinaryPath: fakeBin,
		Timeout:    15 * time.Second,
		Pool:       pool,
	}

	planErrCh := make(chan error, 1)
	go func() {
		_, err := planner.Plan(context.Background(), PlanRequest{Prompt: "TRIGGER_HANG", PlayerIdle: true})
		planErrCh <- err
	}()

	// Wait until the fake agent is actively inside session/prompt.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("fake ACP agent did not enter session/prompt: %v", err)
	}

	closeStart := time.Now()
	pool.Close()
	if elapsed := time.Since(closeStart); elapsed > 2*time.Second {
		t.Fatalf("pool.Close() blocked for %v while prompt was in flight (want < 2s)", elapsed)
	}

	select {
	case err := <-planErrCh:
		if err == nil {
			t.Fatal("expected in-flight Plan to fail after pool.Close()")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight Plan did not return promptly after pool.Close()")
	}
}

func TestACPPlanner_FallbackToCLI_OnInitFailure(t *testing.T) {
	fakeBin := buildFakeBinary(t, "fake-acp-fallback", fakeACPAgentSrc)
	t.Setenv("VIBE_FAKE_FAIL_ACP", "1")
	pool := NewACPPool(time.Second)
	defer pool.Close()

	noFallback := &ACPPlanner{
		Agent:         "gemini",
		BinaryPath:    fakeBin,
		Timeout:       3 * time.Second,
		Pool:          pool,
		FallbackToCLI: false,
	}
	if _, err := noFallback.Plan(context.Background(), PlanRequest{Prompt: "chill", PlayerIdle: true}); err == nil {
		t.Fatal("expected ACP init error when FallbackToCLI is false")
	}

	withFallback := &ACPPlanner{
		Agent:         "gemini",
		BinaryPath:    fakeBin,
		Timeout:       3 * time.Second,
		Pool:          pool,
		FallbackToCLI: true,
	}
	plan, err := withFallback.Plan(context.Background(), PlanRequest{Prompt: "chill", PlayerIdle: true})
	if err != nil {
		t.Fatalf("expected fallback to CLIPlanner to succeed, got: %v", err)
	}
	if plan.Explanation != "cli fallback ok" {
		t.Errorf("plan.Explanation = %q, want %q", plan.Explanation, "cli fallback ok")
	}
}

func TestDetectPlanner_ACPSelectionAndLocalOnlyGuard(t *testing.T) {
	lookup := func(agent string) (string, error) {
		return "/fake/bin/" + agent, nil
	}
	noAppleFM := func(context.Context, bool) (string, error) {
		return "", errAppleFMUnsupported
	}

	p := DetectPlanner(context.Background(), DetectOptions{
		Backend:      "gemini-acp",
		Model:        "gemini-2.5-flash",
		ACPLookup:    lookup,
		AppleFMProbe: noAppleFM,
	})
	acp, ok := p.(*ACPPlanner)
	if !ok {
		t.Fatalf("DetectPlanner(gemini-acp) returned %T, want *ACPPlanner", p)
	}
	if acp.Name() != "gemini-acp:gemini-2.5-flash" {
		t.Errorf("acp.Name() = %q, want gemini-acp:gemini-2.5-flash", acp.Name())
	}

	// vibe_privacy=local-only (DisableCLI=true) must block explicit ACP backends
	// directly without falling through to auto-detection.
	blocked := DetectPlanner(context.Background(), DetectOptions{
		Backend:    "gemini-acp",
		DisableCLI: true,
		ACPLookup:  lookup,
		AppleFMProbe: func(context.Context, bool) (string, error) {
			return "/fake/apple-fm", nil
		},
	})
	if _, ok := blocked.(*KeywordAgent); !ok {
		t.Fatalf("DetectPlanner(gemini-acp, DisableCLI=true) returned %T, want *KeywordAgent", blocked)
	}

	// UseACP=true upgrades supported CLI agents (gemini, opencode) to ACPPlanner with CLI fallback.
	upgraded := DetectPlanner(context.Background(), DetectOptions{
		Backend:      "opencode",
		UseACP:       true,
		CLILookup:    lookup,
		AppleFMProbe: noAppleFM,
	})
	upACP, ok := upgraded.(*ACPPlanner)
	if !ok || !upACP.FallbackToCLI {
		t.Fatalf("DetectPlanner(opencode, UseACP=true) = %#v, want *ACPPlanner with FallbackToCLI=true", upgraded)
	}
}
