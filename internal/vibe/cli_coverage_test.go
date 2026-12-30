package vibe

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCLI_LookPathExtraDirsAndExecutableChecks(t *testing.T) {
	if _, err := LookPathCLI("not-a-cli"); err == nil {
		t.Fatal("expected error for unsupported CLI agent")
	}

	// extraCLIBinDirs when user home env vars are empty.
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("HOMEDRIVE", "")
	t.Setenv("HOMEPATH", "")
	if dirs := extraCLIBinDirs(); dirs != nil {
		t.Errorf("extraCLIBinDirs(HOME='') = %v, want nil", dirs)
	}

	// isExecutableFile edge cases.
	tmp := t.TempDir()
	if isExecutableFile(filepath.Join(tmp, "missing")) {
		t.Error("missing file reported as executable")
	}
	if isExecutableFile(tmp) {
		t.Error("directory reported as executable")
	}
	nonExec := filepath.Join(tmp, "plain")
	if err := os.WriteFile(nonExec, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	origGOOS := runtimeGOOS
	t.Cleanup(func() { runtimeGOOS = origGOOS })
	runtimeGOOS = "darwin"
	if isExecutableFile(nonExec) {
		t.Error("0600 file reported as executable on darwin")
	}
	runtimeGOOS = "windows"
	if !isExecutableFile(nonExec) {
		t.Error("regular file reported as non-executable on windows")
	}

	// LookPathCLI: found via PATH.
	binDir := t.TempDir()
	ompName := "omp"
	if runtime.GOOS == "windows" {
		ompName = "omp.cmd"
	}
	ompBin := filepath.Join(binDir, ompName)
	if err := os.WriteFile(ompBin, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	runtimeGOOS = runtime.GOOS
	got, err := LookPathCLI("oh-my-pi")
	if err != nil || got != ompBin {
		t.Fatalf("LookPathCLI(PATH) = (%q, %v), want %q", got, err, ompBin)
	}

	// LookPathCLI: found via extraCLIBinDirs on Unix and Windows.
	fakeHome := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	localBin := filepath.Join(fakeHome, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o700); err != nil {
		t.Fatal(err)
	}
	origExec := isExecutableFileFn
	t.Cleanup(func() { isExecutableFileFn = origExec })
	claudeUnix := filepath.Join(localBin, "claude")
	if err := os.WriteFile(claudeUnix, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	runtimeGOOS = "darwin"
	if runtime.GOOS == "windows" {
		isExecutableFileFn = func(p string) bool { _, err := os.Stat(p); return err == nil }
	}
	gotUnix, err := LookPathCLI("claude")
	if err != nil || gotUnix != claudeUnix {
		t.Fatalf("LookPathCLI(unix extra) = (%q, %v), want %q", gotUnix, err, claudeUnix)
	}
	isExecutableFileFn = origExec

	llmWin := filepath.Join(localBin, "llm.exe")
	if err := os.WriteFile(llmWin, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtimeGOOS = "windows"
	gotWin, err := LookPathCLI("llm")
	if err != nil || gotWin != llmWin {
		t.Fatalf("LookPathCLI(windows extra) = (%q, %v), want %q", gotWin, err, llmWin)
	}

	// Not found anywhere.
	runtimeGOOS = "darwin"
	if _, err := LookPathCLI("codex"); err == nil {
		t.Fatal("expected error for missing codex binary")
	}
}

func TestCLI_PrepareInvocationAndHelpersEdgeCases(t *testing.T) {
	// CLIPlanner.agentName & Name edge cases.
	if got := (&CLIPlanner{Agent: "CustomCLI"}).agentName(); got != "customcli" {
		t.Errorf("agentName(CustomCLI) = %q, want customcli", got)
	}
	if got := (&CLIPlanner{}).Name(); got != "omp" {
		t.Errorf("Name(empty) = %q, want omp", got)
	}

	// prepareCLIInvocation: llm (with and without model), default agent, write errors.
	args, stdin, env, err := prepareCLIInvocation("llm", t.TempDir(), "gpt-4o-mini", "SYS", "USR")
	if err != nil || stdin != "USR" || len(env) != 0 || !slices.Contains(args, "-m") || !slices.Contains(args, "gpt-4o-mini") {
		t.Errorf("prepareCLIInvocation(llm) = (%v, %q, %v, %v)", args, stdin, env, err)
	}
	argsDef, stdinDef, _, err := prepareCLIInvocation("unknown-custom", t.TempDir(), "", "SYS", "USR")
	if err != nil || !slices.Equal(argsDef, []string{"-p"}) || !strings.Contains(stdinDef, "USR") {
		t.Errorf("prepareCLIInvocation(default) = (%v, %q, %v)", argsDef, stdinDef, err)
	}
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	if _, _, _, err := prepareCLIInvocation("gemini", missingDir, "", "SYS", "USR"); err == nil {
		t.Error("expected gemini policy write error")
	}
	if _, _, _, err := prepareCLIInvocation("opencode", missingDir, "", "SYS", "USR"); err == nil {
		t.Error("expected opencode prompt write error")
	}
	fileAsDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(fileAsDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := prepareCLIInvocation("codex", fileAsDir, "", "SYS", "USR"); err == nil {
		t.Error("expected codex isolated home error")
	}

	// parseCLITokenUsage skips malformed JSON lines containing "usage".
	if _, ok := parseCLITokenUsage(`not json "usage" {{{`, ""); ok {
		t.Error("expected false for malformed usage JSON")
	}

	// scrubbedCLIEnv skips malformed env entries without '='.
	origEnviron := osEnviron
	t.Cleanup(func() { osEnviron = origEnviron })
	osEnviron = func() []string {
		return []string{"MALFORMED_NO_EQUALS", "SAFE_KEY=ok"}
	}
	envOut := scrubbedCLIEnv()
	if !slices.Contains(envOut, "SAFE_KEY=ok") || slices.Contains(envOut, "MALFORMED_NO_EQUALS") {
		t.Errorf("scrubbedCLIEnv(malformed) = %v", envOut)
	}
	osEnviron = origEnviron

	// prepareIsolatedCodexHomeWithConfig error branches.
	// 1. config.toml is an existing directory -> WriteFile fails.
	cfgDirTmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDirTmp, "codex-home", "config.toml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareIsolatedCodexHomeWithConfig(cfgDirTmp, []byte("x")); err == nil || !strings.Contains(err.Error(), "write isolated codex config") {
		t.Errorf("prepareIsolatedCodexHomeWithConfig(config dir) = %v", err)
	}

	// 2. Source auth.json unreadable -> continues gracefully (portable via readCodexAuthFile seam).
	srcCodex := t.TempDir()
	unreadableAuth := filepath.Join(srcCodex, "auth.json")
	if err := os.WriteFile(unreadableAuth, []byte(`{"k":"v"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	origReadCodex := readCodexAuthFile
	t.Cleanup(func() { readCodexAuthFile = origReadCodex })
	readCodexAuthFile = func(string) ([]byte, error) { return nil, errors.New("permission denied") }
	t.Setenv("CODEX_HOME", srcCodex)
	t.Setenv("HOME", t.TempDir())
	if _, err := prepareIsolatedCodexHomeWithConfig(t.TempDir(), nil); err != nil {
		t.Errorf("prepareIsolatedCodexHomeWithConfig(unreadable auth) unexpected err: %v", err)
	}
	readCodexAuthFile = origReadCodex

	// limitedBuffer truncation and SanitizePlan non-idle default action.
	lb := &limitedBuffer{max: 4}
	if n, err := lb.Write([]byte("123456")); err != nil || n != 6 || lb.String() != "1234" {
		t.Fatalf("limitedBuffer truncated write = (%d, %v, %q)", n, err, lb.String())
	}
	if got := SanitizePlan(&VibePlan{Action: "unknown"}, false); got.Action != ActionQueueAppend {
		t.Fatalf("SanitizePlan(unknown, !idle).Action = %q, want %q", got.Action, ActionQueueAppend)
	}

	// 3. Destination auth.json is a pre-existing directory -> WriteFile fails.
	srcCodexOK := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcCodexOK, "auth.json"), []byte(`{"token":"ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", srcCodexOK)
	authDirTmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(authDirTmp, "codex-home", "auth.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareIsolatedCodexHomeWithConfig(authDirTmp, nil); err == nil || !strings.Contains(err.Error(), "copy codex auth.json") {
		t.Errorf("prepareIsolatedCodexHomeWithConfig(dest auth dir) = %v", err)
	}
}

func TestCLIPlanner_Plan_AllErrorAndFallbackBranches(t *testing.T) {
	origGoBin, _ := exec.LookPath("go")

	// 1. Empty agent name.
	if _, err := (&CLIPlanner{}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Fatal("expected error for empty CLI agent")
	}

	// 2. BinaryPath == "" and LookPathCLI fails.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if _, err := (&CLIPlanner{Agent: "llm"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Fatal("expected LookPathCLI error")
	}

	// 3. osMkdirTemp fails.
	origMkdirTemp := osMkdirTemp
	t.Cleanup(func() { osMkdirTemp = origMkdirTemp })
	osMkdirTemp = func(string, string) (string, error) { return "", errors.New("mkdir fail") }
	if _, err := (&CLIPlanner{Agent: "llm", BinaryPath: "/bin/true"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Fatal("expected osMkdirTemp error")
	}
	osMkdirTemp = origMkdirTemp

	// 4. prepareCLIInvocation fails (invalid model).
	if _, err := (&CLIPlanner{Agent: "llm", BinaryPath: "/bin/true", Model: "--bad"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Fatal("expected prepareCLIInvocation error")
	}

	// 5. Windows .cmd batch shim fails validateBatchArgs (omp passes --system-prompt containing '<context>').
	if _, err := (&CLIPlanner{Agent: "omp", BinaryPath: filepath.Join(t.TempDir(), "omp.cmd")}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil || !strings.Contains(err.Error(), "unsafe character") {
		t.Fatalf("Plan(omp.cmd) = %v, want unsafe character error", err)
	}

	// Multi-mode fake CLI binary (POSIX shell on Unix, tiny compiled .exe on Windows
	// so it bypasses .cmd/.bat shell metacharacter restrictions on the system prompt).
	binDir := t.TempDir()
	var fakeLLM string
	if runtime.GOOS == "windows" {
		fakeLLM = filepath.Join(binDir, "llm.exe")
		srcDir := t.TempDir()
		srcFile := filepath.Join(srcDir, "main.go")
		src := `package main

import (
	"fmt"
	"os"
)

func main() {
	switch os.Getenv("VIBE_FAKE_CLI_MODE") {
	case "stderr_json":
		fmt.Fprintln(os.Stderr, ` + "`" + `{"action":"play_now","explanation":"from stderr","mood":"chill","energy":0.3,"ordered":false,"seed_tracks":[],"search_queries":["ambient"]}` + "`" + `)
		fmt.Fprintln(os.Stderr, ` + "`" + `{"usage":{"input_tokens":70,"output_tokens":30}}` + "`" + `)
	case "bad_json_fail":
		fmt.Println("not-json")
		os.Exit(1)
	case "bad_json_ok":
		fmt.Println("not-json")
	case "empty_plan":
		fmt.Println("{}")
	default:
		fmt.Println(` + "`" + `{"action":"play_now","explanation":"ok","mood":"chill","energy":0.3,"ordered":false,"seed_tracks":[],"search_queries":["lofi"]}` + "`" + `)
	}
}
`
		if err := os.WriteFile(srcFile, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		buildCmd := exec.CommandContext(context.Background(), origGoBin, "build", "-o", fakeLLM, srcFile) //nolint:gosec // test helper build
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("build fake llm.exe: %v\n%s", err, out)
		}
	} else {
		fakeLLM = filepath.Join(binDir, "llm")
		script := `#!/bin/sh
case "$VIBE_FAKE_CLI_MODE" in
  stderr_json)
    echo '{"action":"play_now","explanation":"from stderr","mood":"chill","energy":0.3,"ordered":false,"seed_tracks":[],"search_queries":["ambient"]}' >&2
    echo '{"usage":{"input_tokens":70,"output_tokens":30}}' >&2
    ;;
  bad_json_fail)
    echo 'not-json'
    exit 1
    ;;
  bad_json_ok)
    echo 'not-json'
    ;;
  empty_plan)
    echo '{}'
    ;;
  *)
    echo '{"action":"play_now","explanation":"ok","mood":"chill","energy":0.3,"ordered":false,"seed_tracks":[],"search_queries":["lofi"]}'
    ;;
esac
`
		if err := os.WriteFile(fakeLLM, []byte(script), 0o700); err != nil { //nolint:gosec // test stub
			t.Fatal(err)
		}
	}

	// 6. Lazy LookPathCLI success + stderr JSON fallback + exact token usage from stderr.
	t.Setenv("PATH", binDir)
	t.Setenv("VIBE_FAKE_CLI_MODE", "stderr_json")
	plan, err := (&CLIPlanner{Agent: "llm", Timeout: 5 * time.Second}).Plan(context.Background(), PlanRequest{Prompt: "chill", PlayerIdle: true})
	if err != nil {
		t.Fatalf("Plan(stderr_json): %v", err)
	}
	if plan.Usage.Estimated || plan.Usage.TotalTokens != 100 {
		t.Errorf("Plan(stderr_json).Usage = %+v, want exact 100 tokens", plan.Usage)
	}

	// 6b. Valid stdout JSON without usage block falls back to EstimateTokenUsage.
	t.Setenv("VIBE_FAKE_CLI_MODE", "ok_no_usage")
	planEst, err := (&CLIPlanner{Agent: "llm", BinaryPath: fakeLLM, Timeout: 5 * time.Second}).Plan(context.Background(), PlanRequest{Prompt: "chill", PlayerIdle: true})
	if err != nil {
		t.Fatalf("Plan(ok_no_usage): %v", err)
	}
	if !planEst.Usage.Estimated || planEst.Usage.TotalTokens == 0 {
		t.Errorf("Plan(ok_no_usage).Usage = %+v, want estimated tokens", planEst.Usage)
	}

	// 7. bad_json_fail, bad_json_ok, empty_plan.
	for _, tc := range []struct {
		mode    string
		wantSub string
	}{
		{"bad_json_fail", "llm error"},
		{"bad_json_ok", "llm decode plan"},
		{"empty_plan", "returned empty plan"},
	} {
		t.Setenv("VIBE_FAKE_CLI_MODE", tc.mode)
		_, err := (&CLIPlanner{Agent: "llm", BinaryPath: fakeLLM, Timeout: 5 * time.Second}).Plan(context.Background(), PlanRequest{Prompt: "chill"})
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("Plan(mode=%s) err = %v, want substring %q", tc.mode, err, tc.wantSub)
		}
	}
}
