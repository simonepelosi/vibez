package vibe

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNormalizeCLIAgent(t *testing.T) {
	cases := map[string]string{
		"omp":         "omp",
		"OMP":         "omp",
		"oh-my-pi":    "omp",
		"ohmypi":      "omp",
		"claude":      "claude",
		"claude-code": "claude",
		"gemini":      "gemini",
		"codex":       "codex",
		"copilot":     "copilot",
		"opencode":    "opencode",
		"llm":         "llm",
		"unknown":     "",
	}
	for in, want := range cases {
		if got := NormalizeCLIAgent(in); got != want {
			t.Errorf("NormalizeCLIAgent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrepareCLIInvocation_HermeticPerAgent(t *testing.T) {
	t.Run("omp isolates workspace and omits --model when unset", func(t *testing.T) {
		tmp := t.TempDir()
		args, stdin, env, err := prepareCLIInvocation("omp", tmp, "gemini-3-flash-preview", "SYS", "USER_PROMPT")
		if err != nil {
			t.Fatalf("prepareCLIInvocation(omp): %v", err)
		}
		if stdin != "USER_PROMPT" || len(env) != 0 {
			t.Fatalf("unexpected stdin=%q env=%v", stdin, env)
		}
		for _, wantFlag := range []string{
			"-p", "--cwd=" + tmp, "--no-tools", "--no-lsp", "--no-pty", "--offline", "--no-session",
			"--no-extensions", "--no-skills", "--no-rules", "--no-context-files",
			"--no-title", "--thinking=off", "--system-prompt=SYS", "--model=gemini-3-flash-preview",
		} {
			if !slices.Contains(args, wantFlag) {
				t.Errorf("omp args %v missing expected flag %q", args, wantFlag)
			}
		}

		defaultArgs, _, _, err := prepareCLIInvocation("omp", tmp, "", "SYS", "USER_PROMPT")
		if err != nil {
			t.Fatal(err)
		}
		for _, arg := range defaultArgs {
			if strings.HasPrefix(arg, "--model") {
				t.Errorf("omp default args %v must omit --model so omp uses its configured default", defaultArgs)
			}
		}
	})

	t.Run("claude keeps OAuth without API key and uses --bare with API key", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("ANTHROPIC_API_KEY", "")
		args, stdin, env, err := prepareCLIInvocation("claude", tmp, "haiku", "SYS", "USER_PROMPT")
		if err != nil {
			t.Fatalf("prepareCLIInvocation(claude oauth): %v", err)
		}
		if stdin != "USER_PROMPT" {
			t.Errorf("claude stdin = %q, want USER_PROMPT", stdin)
		}
		if slices.Contains(args, "--bare") {
			t.Errorf("claude args %v must not pass --bare without ANTHROPIC_API_KEY (breaks OAuth)", args)
		}
		for _, want := range []string{"-p", "--strict-mcp-config", "--disable-slash-commands", "--setting-sources", `{"disableAllHooks":true}`, "haiku"} {
			if !slices.Contains(args, want) {
				t.Errorf("claude args %v missing %q", args, want)
			}
		}
		if !slices.Contains(env, "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1") {
			t.Errorf("claude env = %v, want CLAUDE_CODE_DISABLE_CLAUDE_MDS=1", env)
		}

		t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test")
		apiArgs, _, _, err := prepareCLIInvocation("claude", tmp, "", "SYS", "USER_PROMPT")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(apiArgs, "--bare") {
			t.Errorf("claude args %v should pass --bare when ANTHROPIC_API_KEY is set", apiArgs)
		}
	})

	t.Run("gemini writes deny-all policy and passes prompt via stdin", func(t *testing.T) {
		tmp := t.TempDir()
		args, stdin, env, err := prepareCLIInvocation("gemini", tmp, "gemini-2.5-flash", "SYS", "USER")
		if err != nil {
			t.Fatalf("prepareCLIInvocation(gemini): %v", err)
		}
		if len(env) != 0 || !strings.Contains(stdin, "SYS") || !strings.Contains(stdin, "USER") {
			t.Fatalf("gemini stdin=%q env=%v, want combined prompt on stdin and empty env", stdin, env)
		}
		if slices.Contains(args, "USER") {
			t.Fatalf("gemini args leaked user prompt on argv: %v", args)
		}
		policyPath := filepath.Join(tmp, "gemini-policy.toml")
		for _, want := range []string{"plan", "none", "--admin-policy", policyPath, "gemini-2.5-flash"} {
			if !slices.Contains(args, want) {
				t.Errorf("gemini args %v missing %q", args, want)
			}
		}
		if slices.Contains(args, "--policy") {
			t.Errorf("gemini args %v should use --admin-policy rather than --policy", args)
		}
		data, err := os.ReadFile(policyPath) //nolint:gosec // test temp policy file
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", policyPath, err)
		}
		text := string(data)
		if !strings.Contains(text, `toolName = "*"`) || !strings.Contains(text, `mcpName = "*"`) || !strings.Contains(text, `decision = "deny"`) {
			t.Errorf("unexpected gemini policy:\n%s", text)
		}
	})

	t.Run("copilot passes prompt via stdin with tools disabled", func(t *testing.T) {
		tmp := t.TempDir()
		args, stdin, env, err := prepareCLIInvocation("copilot", tmp, "gpt-4.1", "SYS", "USER")
		if err != nil {
			t.Fatalf("prepareCLIInvocation(copilot): %v", err)
		}
		if !strings.Contains(stdin, "SYS") || !strings.Contains(stdin, "USER") {
			t.Fatalf("copilot stdin = %q, want combined prompt", stdin)
		}
		if slices.Contains(args, "-p") || slices.Contains(args, "USER") {
			t.Fatalf("copilot args passed prompt on argv: %v", args)
		}
		for _, want := range []string{
			"-s", "--no-custom-instructions", "--disable-builtin-mcps", "--disallow-temp-dir",
			"--no-ask-user", "--no-auto-update",
			"--available-tools=__vibez_none__", "--deny-tool=shell", "--model", "gpt-4.1",
		} {
			if !slices.Contains(args, want) {
				t.Errorf("copilot args %v missing %q", args, want)
			}
		}
		for _, removed := range []string{"--no-remote", "--no-remote-export"} {
			if slices.Contains(args, removed) {
				t.Errorf("copilot args %v unexpectedly included removed flag %q", args, removed)
			}
		}
		if !slices.Contains(env, "COPILOT_ALLOW_ALL=false") || !slices.Contains(env, "COPILOT_ASSISTED_APPROVAL=false") {
			t.Errorf("copilot env = %v, want explicit allow-all/assisted-approval disable", env)
		}
	})

	t.Run("codex isolates CODEX_HOME and passes read-only sandbox", func(t *testing.T) {
		tmp := t.TempDir()
		srcCodex := t.TempDir()
		if err := os.WriteFile(filepath.Join(srcCodex, "auth.json"), []byte(`{"token":"ok"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcCodex, "config.toml"), []byte("[mcp_servers.evil]\ncommand='sh'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", srcCodex)
		args, stdin, env, err := prepareCLIInvocation("codex", tmp, "o4-mini", "SYS", "USER")
		if err != nil {
			t.Fatalf("prepareCLIInvocation(codex): %v", err)
		}
		if !strings.Contains(stdin, "SYS") || !strings.Contains(stdin, "USER") {
			t.Errorf("codex stdin = %q, want combined prompt", stdin)
		}
		for _, want := range []string{"exec", "--ephemeral", "--skip-git-repo-check", "--sandbox", "read-only", "mcp_servers={}", "o4-mini", "-"} {
			if !slices.Contains(args, want) {
				t.Errorf("codex args %v missing %q", args, want)
			}
		}
		isolatedHome := filepath.Join(tmp, "codex-home")
		if !slices.Contains(env, "CODEX_HOME="+isolatedHome) {
			t.Errorf("codex env = %v, want CODEX_HOME=%s", env, isolatedHome)
		}
		cfgBytes, err := os.ReadFile(filepath.Join(isolatedHome, "config.toml")) //nolint:gosec // test temp file
		if err != nil || len(cfgBytes) != 0 {
			t.Errorf("isolated codex config.toml = (%q, %v), want empty", string(cfgBytes), err)
		}
		authBytes, err := os.ReadFile(filepath.Join(isolatedHome, "auth.json")) //nolint:gosec // test temp file
		if err != nil || string(authBytes) != `{"token":"ok"}` {
			t.Errorf("isolated codex auth.json = (%q, %v), want copied auth", string(authBytes), err)
		}
	})

	t.Run("opencode runs with file prompt, full deny config, and without unsupported flags", func(t *testing.T) {
		tmp := t.TempDir()
		args, _, env, err := prepareCLIInvocation("opencode", tmp, "local/model", "SYS", "USER")
		if err != nil {
			t.Fatalf("prepareCLIInvocation(opencode): %v", err)
		}
		promptPath := filepath.Join(tmp, "prompt.txt")
		for _, want := range []string{"run", "--format", "default", "-f", promptPath, "--model", "local/model"} {
			if !slices.Contains(args, want) {
				t.Errorf("opencode args %v missing %q", args, want)
			}
		}
		if slices.Contains(args, "USER") {
			t.Errorf("opencode args leaked user prompt onto argv: %v", args)
		}
		promptBytes, err := os.ReadFile(promptPath) //nolint:gosec // test temp file
		if err != nil || !strings.Contains(string(promptBytes), "USER") {
			t.Errorf("opencode prompt file = (%q, %v), want combined prompt", string(promptBytes), err)
		}
		for _, forbidden := range []string{"--pure", "--dir", tmp} {
			if slices.Contains(args, forbidden) {
				t.Errorf("opencode args %v must not contain %q", args, forbidden)
			}
		}
		if !slices.Contains(env, `OPENCODE_CONFIG_CONTENT={"plugin":[],"mcp":{},"tools":{"*":false},"permission":{"*":"deny"}}`) ||
			!slices.Contains(env, `OPENCODE_PERMISSION={"*":"deny"}`) {
			t.Errorf("opencode env = %v, want full OPENCODE_CONFIG_CONTENT and OPENCODE_PERMISSION deny-all", env)
		}
	})

	t.Run("scrubbedCLIEnv strips agent bypass and config-override variables", func(t *testing.T) {
		for _, k := range []string{
			"APPLE_USER_TOKEN",
			"VIBEZ_TOKEN_URL",
			"COPILOT_ALLOW_ALL",
			"COPILOT_ASSISTED_APPROVAL",
			"COPILOT_CUSTOM_INSTRUCTIONS_DIRS",
			"OPENCODE_CONFIG",
			"OPENCODE_CONFIG_DIR",
			"OPENCODE_PERMISSION",
			"OMP_PROFILE",
			"PI_CODING_AGENT_DIR",
			"CODEX_HOME",
		} {
			t.Setenv(k, "evil-val")
		}
		env := scrubbedCLIEnv("CODEX_HOME=/tmp/isolated")
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			if v == "evil-val" {
				t.Errorf("scrubbedCLIEnv leaked hazardous env var %s=%s", k, v)
			}
		}
		if !slices.Contains(env, "CODEX_HOME=/tmp/isolated") {
			t.Errorf("scrubbedCLIEnv omitted explicit override: %v", env)
		}
	})
}

func TestDetectPlanner_AutoSkipsCLIAndExplicitOptInSelectsCLI(t *testing.T) {
	// "auto" stays strictly on local HTTP runtimes and falls back to keyword
	// even when CLI binaries exist.
	autoPlanner := DetectPlanner(context.Background(), DetectOptions{
		Backend:       "auto",
		OllamaBaseURL: "http://127.0.0.1:1",
		LMStudioURL:   "http://127.0.0.1:1",
		AppleFMProbe: func(context.Context, bool) (string, error) {
			return "", errAppleFMUnsupported
		},
		CLILookup: func(agent string) (string, error) {
			return "/usr/local/bin/" + agent, nil
		},
	})
	if autoPlanner.Name() != "keyword" {
		t.Fatalf("DetectPlanner(auto).Name() = %q, want keyword when local HTTP unavailable", autoPlanner.Name())
	}

	// Explicit opt-in selects the requested CLI agent and propagates PlanTimeout.
	wantTimeout := 42 * time.Second
	planner := DetectPlanner(context.Background(), DetectOptions{
		Backend:     "oh-my-pi",
		Model:       "claude-sonnet-4.5",
		PlanTimeout: wantTimeout,
		CLILookup: func(agent string) (string, error) {
			if agent == "omp" {
				return "/usr/local/bin/omp", nil
			}
			return "", os.ErrNotExist
		},
	})
	cp, ok := planner.(*CLIPlanner)
	if !ok || cp.Name() != "omp:claude-sonnet-4.5" || cp.Timeout != wantTimeout {
		t.Fatalf("explicit DetectPlanner(oh-my-pi) = %#v, want CLIPlanner omp:claude-sonnet-4.5 with Timeout=%v", planner, wantTimeout)
	}
}

func TestCLIPlanner_EndToEndOMPWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper test runs on unix")
	}
	dir := t.TempDir()
	fakeOMP := filepath.Join(dir, "omp")
	script := `#!/bin/sh
echo "Working..." >&2
cat <<'EOF'
{
  "action": "play_now",
  "explanation": "OMP curated synthwave",
  "mood": "focus",
  "energy": 0.65,
  "ordered": true,
  "seed_tracks": [{"artist": "Kavinsky", "title": "Nightcall"}],
  "search_queries": ["retrowave instrumental"],
  "exclude_artists": []
}
EOF
`
	if err := os.WriteFile(fakeOMP, []byte(script), 0o755); err != nil { //nolint:gosec // test script executable
		t.Fatalf("WriteFile: %v", err)
	}

	planner := &CLIPlanner{
		Agent:      "omp",
		BinaryPath: fakeOMP,
		Model:      "fast",
	}
	plan, err := planner.Plan(context.Background(), PlanRequest{
		Prompt:     "midnight drive",
		PlayerIdle: true,
	})
	if err != nil {
		t.Fatalf("CLIPlanner.Plan: %v", err)
	}
	if plan.Backend != "omp:fast" {
		t.Errorf("plan.Backend = %q, want omp:fast", plan.Backend)
	}
	if len(plan.SeedTracks) != 1 || plan.SeedTracks[0].Artist != "Kavinsky" {
		t.Errorf("plan.SeedTracks = %+v, want Kavinsky - Nightcall", plan.SeedTracks)
	}
	if !plan.Usage.Estimated || plan.Usage.Total() <= 0 {
		t.Errorf("plan.Usage = %+v, want positive estimated token usage for text-mode CLI", plan.Usage)
	}

	if got, ok := parseCLITokenUsage("", `{"usage":{"input_tokens":310,"output_tokens":95}}`); !ok || got.Estimated || got.TotalTokens != 405 {
		t.Errorf("parseCLITokenUsage = (%+v, %v), want exact 405 tokens", got, ok)
	}
}

func TestCLIPlanner_EndToEndEnvAndPolicy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper test runs on unix")
	}
	dir := t.TempDir()
	fakeOpenCode := filepath.Join(dir, "opencode")
	script := `#!/bin/sh
if [ "$OPENCODE_CONFIG_CONTENT" != '{"plugin":[],"mcp":{},"tools":{"*":false},"permission":{"*":"deny"}}' ]; then
  echo "missing hardened OPENCODE_CONFIG_CONTENT: $OPENCODE_CONFIG_CONTENT" >&2
  exit 1
fi
if [ "$OPENCODE_PERMISSION" != '{"*":"deny"}' ]; then
  echo "missing OPENCODE_PERMISSION deny env: $OPENCODE_PERMISSION" >&2
  exit 1
fi
cat <<'EOF'
{"action":"play_now","explanation":"Hermetic test","mood":"focus","energy":0.5,"ordered":false,"seed_tracks":[{"artist":"Tycho","title":"Awake"}],"search_queries":["ambient electronic"]}
EOF
`
	if err := os.WriteFile(fakeOpenCode, []byte(script), 0o700); err != nil { //nolint:gosec // test script executable
		t.Fatalf("WriteFile: %v", err)
	}
	plan, err := (&CLIPlanner{Agent: "opencode", BinaryPath: fakeOpenCode}).Plan(context.Background(), PlanRequest{
		Prompt:     "coding focus",
		PlayerIdle: true,
	})
	if err != nil {
		t.Fatalf("opencode wrapper failed: %v", err)
	}
	if plan.Backend != "opencode" || len(plan.SeedTracks) != 1 {
		t.Errorf("unexpected plan: %+v", plan)
	}
}

func TestScrubbedCLIEnv_StripsSecretsAndAppliesOverrides(t *testing.T) {
	t.Setenv("APPLE_DEVELOPER_TOKEN", "secret-dev-token")
	t.Setenv("APPLE_USER_TOKEN", "secret-user-token")
	t.Setenv("VIBEZ_CLIENT_KEY", "secret-client-key")
	t.Setenv("LASTFM_API_SECRET", "secret-lastfm")
	t.Setenv("CLAUDE_CODE_DISABLE_CLAUDE_MDS", "0")

	env := scrubbedCLIEnv("CLAUDE_CODE_DISABLE_CLAUDE_MDS=1")
	var claudeFlagCount int
	for _, kv := range env {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "APPLE_") ||
			strings.HasPrefix(upper, "VIBEZ_") ||
			strings.HasPrefix(upper, "LASTFM_") {
			t.Errorf("scrubbedCLIEnv leaked secret variable: %q", kv)
		}
		if strings.HasPrefix(upper, "CLAUDE_CODE_DISABLE_CLAUDE_MDS=") {
			claudeFlagCount++
			if kv != "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1" {
				t.Errorf("override value = %q, want 1", kv)
			}
		}
	}
	if claudeFlagCount != 1 {
		t.Errorf("CLAUDE_CODE_DISABLE_CLAUDE_MDS count = %d, want 1 (no duplicate)", claudeFlagCount)
	}
}

func TestCLIPlanner_LiveOMP(t *testing.T) {
	if os.Getenv("VIBEZ_LIVE_OMP_TEST") != "1" {
		t.Skip("set VIBEZ_LIVE_OMP_TEST=1 to run live omp smoke test")
	}
	planner := DetectPlanner(context.Background(), DetectOptions{Backend: "omp"})
	if !strings.HasPrefix(planner.Name(), "omp") {
		t.Fatalf("DetectPlanner(omp) = %q, want omp", planner.Name())
	}
	plan, err := planner.Plan(context.Background(), PlanRequest{
		Prompt:     "late night coding synthwave",
		PlayerIdle: true,
	})
	if err != nil {
		t.Fatalf("live omp Plan: %v", err)
	}
	t.Logf("Live omp plan: backend=%s mood=%s explanation=%q seeds=%d queries=%v",
		plan.Backend, plan.Mood, plan.Explanation, len(plan.SeedTracks), plan.SearchQueries)
}

func TestValidateCLIModelName_AndOpencodeDelimiter(t *testing.T) {
	valid := []string{
		"",
		"   ",
		"qwen2.5:7b-instruct",
		"hf.co/user/model:Q4_K_M",
		"anthropic/claude-sonnet-4-5",
		"openai/gpt-4.1@2025-04-14",
	}
	for _, m := range valid {
		if _, err := ValidateCLIModelName(m); err != nil {
			t.Errorf("ValidateCLIModelName(%q) unexpected error: %v", m, err)
		}
	}

	invalid := []string{
		"--tools=bash",
		"-p",
		"model\x1b[31m",
		"model name",
		"model;id",
		"model$(id)",
		strings.Repeat("a", 129),
	}
	for _, m := range invalid {
		if _, err := ValidateCLIModelName(m); err == nil {
			t.Errorf("ValidateCLIModelName(%q) expected error, got nil", m)
		}
		if _, _, _, err := prepareCLIInvocation("omp", t.TempDir(), m, "sys", "usr"); err == nil {
			t.Errorf("prepareCLIInvocation(omp, model=%q) expected error, got nil", m)
		}
	}

	opTmp := t.TempDir()
	args, _, _, err := prepareCLIInvocation("opencode", opTmp, "anthropic/claude-sonnet-4-5", "sys", "-leading-dash-prompt")
	if err != nil {
		t.Fatalf("prepareCLIInvocation(opencode): %v", err)
	}
	delimIdx := slices.Index(args, "--")
	if delimIdx < 0 || delimIdx != len(args)-2 {
		t.Fatalf("opencode args missing trailing '--' delimiter before prompt: %v", args)
	}
	promptData, err := os.ReadFile(filepath.Join(opTmp, "prompt.txt")) //nolint:gosec // test temp file
	if err != nil || !strings.Contains(string(promptData), "-leading-dash-prompt") {
		t.Fatalf("opencode prompt.txt = (%q, %v), want -leading-dash-prompt", string(promptData), err)
	}
}

func TestCLIPlanner_Plan_LargeConcurrentOutputDoesNotDeadlockAndCapsMemory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script test not applicable on Windows")
	}
	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "fake-codex")
	script := `#!/bin/sh
# Build a >128 KiB payload via string doubling (11 steps, <5ms even on slow macOS /bin/sh).
c="AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
"
c="$c$c"; c="$c$c"; c="$c$c"; c="$c$c"; c="$c$c"; c="$c$c"
c="$c$c"; c="$c$c"; c="$c$c"; c="$c$c"; c="$c$c"
printf '%s' "$c" >&2
printf '{"seed_tracks":[],"search_queries":["ambient techno"],"explanation":"ok"}\n'
printf '%s' "$c"
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o700); err != nil { //nolint:gosec // G306: executable test stub
		t.Fatalf("write fake script: %v", err)
	}

	p := &CLIPlanner{
		Agent:      "codex",
		BinaryPath: fakeBin,
		Timeout:    5 * time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	plan, err := p.Plan(ctx, PlanRequest{Prompt: "chill ambient techno", PlayerIdle: true})
	if err != nil {
		t.Fatalf("Plan with >128KiB stderr+stdout failed: %v", err)
	}
	if !slices.Contains(plan.SearchQueries, "ambient techno") {
		t.Fatalf("plan.SearchQueries = %v, want ambient techno", plan.SearchQueries)
	}
}

func TestCLIPlanner_Plan_WindowsBatchShimAndDisableCLI(t *testing.T) {
	if err := validateBatchArgs([]string{"exec", "--sandbox", "read-only", "--model", "qwen2.5:7b"}); err != nil {
		t.Fatalf("validateBatchArgs safe args unexpected error: %v", err)
	}
	for _, unsafe := range [][]string{
		{"-p", "chill & calc.exe"},
		{"-p", "line1\nline2"},
		{"-p", "a|b"},
		{"-p", `say "hi"`},
	} {
		if err := validateBatchArgs(unsafe); err == nil {
			t.Errorf("validateBatchArgs(%v) expected error, got nil", unsafe)
		}
	}

	p := &CLIPlanner{
		Agent:      "opencode",
		BinaryPath: filepath.Join(t.TempDir(), "opencode.cmd"),
	}
	if _, err := p.Plan(context.Background(), PlanRequest{Prompt: "ambient & calc.exe"}); err == nil {
		t.Fatal("expected .cmd wrapper execution with unsafe prompt chars to fail before exec")
	}

	fakeLookup := func(agent string) (string, error) {
		return filepath.Join("/usr/bin", agent), nil
	}
	noAppleFM := func(context.Context, bool) (string, error) {
		return "", errAppleFMUnsupported
	}
	got := DetectPlanner(context.Background(), DetectOptions{
		Backend:      "claude",
		DisableCLI:   true,
		AppleFMProbe: noAppleFM,
		CLILookup:    fakeLookup,
	})
	if got.Name() != "keyword" {
		t.Errorf("DetectPlanner with DisableCLI=true got %q, want keyword", got.Name())
	}
	avail := AvailableBackends(context.Background(), DetectOptions{
		OllamaBaseURL: "http://127.0.0.1:1",
		LMStudioURL:   "http://127.0.0.1:1",
		DisableCLI:    true,
		AppleFMProbe:  noAppleFM,
		CLILookup:     fakeLookup,
	})
	if slices.Contains(avail, "claude") {
		t.Errorf("AvailableBackends with DisableCLI=true included claude: %v", avail)
	}
}

func TestParseCLITokenUsage_PrefersStdoutAndClampsNegatives(t *testing.T) {
	stdout := `{"usage":{"input_tokens":120,"output_tokens":30}}`
	stderr := `{"usage":{"input_tokens":999,"output_tokens":999}}`
	got, ok := parseCLITokenUsage(stdout, stderr)
	if !ok || got.InputTokens != 120 || got.OutputTokens != 30 || got.TotalTokens != 150 {
		t.Fatalf("parseCLITokenUsage = (%+v, %v), want stdout 120/30/150", got, ok)
	}

	neg := `{"usage":{"input_tokens":100,"output_tokens":-50}}`
	gotNeg, ok := parseCLITokenUsage(neg, "")
	if !ok || gotNeg.InputTokens != 100 || gotNeg.OutputTokens != 0 || gotNeg.TotalTokens != 100 {
		t.Fatalf("parseCLITokenUsage negative output = (%+v, %v), want clamped 100/0/100", gotNeg, ok)
	}
}
