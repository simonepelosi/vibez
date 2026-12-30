package vibe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type errWriteCloser struct{ err error }

func (e errWriteCloser) Write([]byte) (int, error) { return 0, e.err }
func (e errWriteCloser) Close() error              { return nil }

func TestLookPathACP_AllBranches(t *testing.T) {
	if _, err := LookPathACP("unsupported-agent"); err == nil {
		t.Fatal("expected error for unsupported ACP agent")
	}

	// Found via PATH (and maps "gemini-acp" -> "gemini").
	binDir := t.TempDir()
	geminiName := "gemini"
	if runtime.GOOS == "windows" {
		geminiName = "gemini.cmd"
	}
	fakeGemini := filepath.Join(binDir, geminiName)
	if err := os.WriteFile(fakeGemini, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	got, err := LookPathACP("gemini-acp")
	if err != nil || got != fakeGemini {
		t.Fatalf("LookPathACP(PATH) = (%q, %v), want %q", got, err, fakeGemini)
	}

	// Not in PATH, found in user extraCLIBinDirs.
	emptyDir := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("PATH", emptyDir)
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	localBinDir := filepath.Join(fakeHome, ".local", "bin")
	if err := os.MkdirAll(localBinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	origGOOS := runtimeGOOS
	origExec := isExecutableFileFn
	t.Cleanup(func() {
		runtimeGOOS = origGOOS
		isExecutableFileFn = origExec
	})
	unixBin := filepath.Join(localBinDir, "opencode")
	if err := os.WriteFile(unixBin, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	runtimeGOOS = "darwin"
	if runtime.GOOS == "windows" {
		isExecutableFileFn = func(p string) bool { _, err := os.Stat(p); return err == nil }
	}
	gotUnix, err := LookPathACP("opencode")
	if err != nil || gotUnix != unixBin {
		t.Fatalf("LookPathACP(unix extra dir) = (%q, %v), want %q", gotUnix, err, unixBin)
	}
	isExecutableFileFn = origExec

	// Windows branch via runtimeGOOS seam (.cmd extension).
	winBin := filepath.Join(localBinDir, "codex-acp.cmd")
	if err := os.WriteFile(winBin, []byte("@echo off\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtimeGOOS = "windows"
	gotWin, err := LookPathACP("codex-acp")
	if err != nil || gotWin != winBin {
		t.Fatalf("LookPathACP(windows extra dir) = (%q, %v), want %q", gotWin, err, winBin)
	}

	// Not found anywhere.
	runtimeGOOS = "darwin"
	if _, err := LookPathACP("gemini"); err == nil {
		t.Fatal("expected not found error for missing gemini binary")
	}
}

func TestACP_HelpersAndWireHandlers(t *testing.T) {
	// acpDisplayBase
	if got := acpDisplayBase(""); got != "acp" {
		t.Errorf("acpDisplayBase('') = %q, want acp", got)
	}
	if got := acpDisplayBase("codex-acp"); got != "codex-acp" {
		t.Errorf("acpDisplayBase(codex-acp) = %q, want codex-acp", got)
	}
	if got := acpDisplayBase("gemini"); got != "gemini-acp" {
		t.Errorf("acpDisplayBase(gemini) = %q, want gemini-acp", got)
	}

	// prepareACPInvocation error branches
	if _, _, err := prepareACPInvocation("gemini", filepath.Join(t.TempDir(), "missing"), ""); err == nil {
		t.Error("expected gemini policy write error")
	}
	fileAsDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(fileAsDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := prepareACPInvocation("codex-acp", fileAsDir, ""); err == nil {
		t.Error("expected codex-acp isolated home error")
	}
	if _, _, err := prepareACPInvocation("unknown", t.TempDir(), ""); err == nil {
		t.Error("expected unsupported ACP agent error")
	}

	// Error types
	rpcErr := &acpRPCError{Code: -32000, Message: "boom\x1b[31m"}
	if got := rpcErr.Error(); got != "acp rpc error -32000: boom" {
		t.Errorf("acpRPCError.Error() = %q", got)
	}
	inner := errors.New("init failed")
	initErr := &acpInitError{err: inner}
	if initErr.Error() != "init failed" || !errors.Is(initErr, inner) {
		t.Errorf("acpInitError = (%q, unwrap=%v)", initErr.Error(), initErr.Unwrap())
	}

	// readBoundedLine: truncates lines exceeding maxBytes across buffer fragments.
	longLine := strings.Repeat("A", 128) + "\n"
	br := bufio.NewReaderSize(strings.NewReader(longLine), 16)
	gotLine, err := readBoundedLine(br, 10)
	if err != nil || string(gotLine) != strings.Repeat("A", 10) {
		t.Fatalf("readBoundedLine = (%q, %v), want 10 A's", string(gotLine), err)
	}

	// acpProc.alive when doneCh is closed.
	done := make(chan struct{})
	close(done)
	deadProc := &acpProc{doneCh: done}
	if deadProc.alive() {
		t.Error("expected deadProc.alive() = false when doneCh closed")
	}

	// Direct wire handler tests.
	var stdinBuf bytes.Buffer
	p := &acpProc{
		stdin:   nopWriteCloser{&stdinBuf},
		pending: make(map[int64]chan acpResponse),
		doneCh:  make(chan struct{}),
	}

	// handleLine: invalid JSON, missing ID, non-int ID, unknown pending ID, RPC error.
	p.handleLine([]byte("{invalid"))
	p.handleLine([]byte(`{"jsonrpc":"2.0"}`))
	p.handleLine([]byte(`{"jsonrpc":"2.0","id":"not-a-number","result":{}}`))
	p.handleLine([]byte(`{"jsonrpc":"2.0","id":999,"result":{}}`))

	respCh := make(chan acpResponse, 1)
	p.pending[42] = respCh
	p.handleLine([]byte(`{"jsonrpc":"2.0","id":42,"error":{"code":-32602,"message":"bad params"}}`))
	resp := <-respCh
	if resp.Err == nil || !strings.Contains(resp.Err.Error(), "-32602") {
		t.Errorf("handleLine error response = %+v, want -32602", resp)
	}

	// handleNotification: non-session/update, bad JSON, wrong update kind, non-text type, empty text.
	p.handleNotification("other/method", json.RawMessage(`{}`))
	p.handleNotification("session/update", json.RawMessage(`{bad`))
	p.handleNotification("session/update", json.RawMessage(`{"sessionId":"s1","update":{"sessionUpdate":"other"}}`))
	p.handleNotification("session/update", json.RawMessage(`{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"image","text":"x"}}}`))
	p.handleNotification("session/update", json.RawMessage(`{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":""}}}`))

	// handleAgentRequest: reject_once option, and no reject options (cancelled).
	p.handleAgentRequest(json.RawMessage(`"r1"`), "session/request_permission", json.RawMessage(`{"options":[{"optionId":"once-id","kind":"reject_once"}]}`))
	if !strings.Contains(stdinBuf.String(), `"optionId":"once-id"`) {
		t.Errorf("handleAgentRequest(reject_once) wrote %q", stdinBuf.String())
	}
	stdinBuf.Reset()
	p.handleAgentRequest(json.RawMessage(`"r2"`), "session/request_permission", json.RawMessage(`{"options":[{"optionId":"allow-id","kind":"allow_once"}]}`))
	if !strings.Contains(stdinBuf.String(), `"outcome":"cancelled"`) {
		t.Errorf("handleAgentRequest(cancelled) wrote %q", stdinBuf.String())
	}

	// sendRaw marshal error.
	if err := p.sendRaw(make(chan int)); err == nil {
		t.Error("expected sendRaw error for unmarshalable channel")
	}

	// call on write error deletes pending entry and returns error.
	pFailWrite := &acpProc{
		stdin:   errWriteCloser{err: errors.New("broken pipe")},
		pending: make(map[int64]chan acpResponse),
		doneCh:  make(chan struct{}),
	}
	if _, err := pFailWrite.call(context.Background(), "ping", nil); err == nil || !strings.Contains(err.Error(), "broken pipe") {
		t.Errorf("call(write error) = %v, want broken pipe", err)
	}
	if len(pFailWrite.pending) != 0 {
		t.Errorf("pending map leaked entry on sendRaw failure: %d", len(pFailWrite.pending))
	}

	// call on closed proc.
	pClosed := &acpProc{closed: true, pending: make(map[int64]chan acpResponse), doneCh: make(chan struct{})}
	if _, err := pClosed.call(context.Background(), "ping", nil); err == nil {
		t.Error("expected call error on closed proc")
	}
}

type nopWriteCloser struct{ *bytes.Buffer }

func (nopWriteCloser) Close() error { return nil }

func TestStartACPProc_ErrorPaths(t *testing.T) {
	// 1. osMkdirTemp fails.
	origMkdirTemp := osMkdirTemp
	t.Cleanup(func() { osMkdirTemp = origMkdirTemp })
	osMkdirTemp = func(string, string) (string, error) { return "", errors.New("no temp") }
	if _, err := startACPProc(context.Background(), "gemini", "/bin/true", ""); err == nil {
		t.Fatal("expected startACPProc error on MkdirTemp failure")
	}
	osMkdirTemp = origMkdirTemp

	// 2. prepareACPInvocation fails.
	if _, err := startACPProc(context.Background(), "unsupported", "/bin/true", ""); err == nil {
		t.Fatal("expected startACPProc error on unsupported agent")
	}

	// 3. Windows batch shim with unsafe arg (TMPDIR containing '&' appears in gemini policy path).
	unsafeTmp := filepath.Join(t.TempDir(), "a&b")
	if err := os.MkdirAll(unsafeTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	osMkdirTemp = func(string, string) (string, error) {
		return os.MkdirTemp(unsafeTmp, "acp-*")
	}
	if _, err := startACPProc(context.Background(), "gemini", filepath.Join(t.TempDir(), "gemini.cmd"), ""); err == nil || !strings.Contains(err.Error(), "unsafe character") {
		t.Fatalf("startACPProc(unsafe batch arg) = %v, want unsafe character error", err)
	}
	osMkdirTemp = origMkdirTemp

	// 4. StdinPipe error via acpExecCommand returning cmd with Stdin already set.
	origCmd := acpExecCommand
	t.Cleanup(func() { acpExecCommand = origCmd })
	acpExecCommand = func(name string, arg ...string) *exec.Cmd {
		c := exec.Command(name, arg...) //nolint:gosec // test seam
		c.Stdin = strings.NewReader("")
		return c
	}
	if _, err := startACPProc(context.Background(), "opencode", "/bin/true", ""); err == nil || !strings.Contains(err.Error(), "acp stdin pipe") {
		t.Fatalf("startACPProc(stdin pipe err) = %v, want acp stdin pipe", err)
	}

	// 5. StdoutPipe error via acpExecCommand returning cmd with Stdout already set.
	acpExecCommand = func(name string, arg ...string) *exec.Cmd {
		c := exec.Command(name, arg...) //nolint:gosec // test seam
		c.Stdout = io.Discard
		return c
	}
	if _, err := startACPProc(context.Background(), "opencode", "/bin/true", ""); err == nil || !strings.Contains(err.Error(), "acp stdout pipe") {
		t.Fatalf("startACPProc(stdout pipe err) = %v, want acp stdout pipe", err)
	}
	acpExecCommand = origCmd

	// 6. cmd.Start fails (nonexistent .cmd binary with safe opencode args).
	if _, err := startACPProc(context.Background(), "opencode", filepath.Join(t.TempDir(), "nonexistent-opencode.cmd"), ""); err == nil {
		t.Fatal("expected startACPProc error for missing binary")
	}
}

const fakeACPModesSrc = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type rpcMsg struct {
	JSONRPC string          ` + "`json:\"jsonrpc\"`" + `
	ID      json.RawMessage ` + "`json:\"id,omitempty\"`" + `
	Method  string          ` + "`json:\"method,omitempty\"`" + `
	Params  json.RawMessage ` + "`json:\"params,omitempty\"`" + `
}

func send(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func main() {
	mode := os.Getenv("VIBE_ACP_MODE")
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 512*1024)
	seq := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg rpcMsg
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			if mode == "hang_init" {
				if m := os.Getenv("VIBE_ACP_INIT_MARKER"); m != "" {
					_ = os.WriteFile(m, []byte("init"), 0o600)
				}
				time.Sleep(15 * time.Second)
				return
			}
			caps := map[string]any{}
			if mode != "no_close" {
				caps["sessionCapabilities"] = map[string]any{"close": map[string]any{}}
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"protocolVersion":   1,
					"agentCapabilities": caps,
				},
			})
		case "session/new":
			seq++
			if mode == "fail_session_new" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"error":   map[string]any{"code": -32001, "message": "session limit reached"},
				})
				continue
			}
			if mode == "empty_session_id" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result":  map[string]any{},
				})
				continue
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"sessionId": fmt.Sprintf("s-%d", seq)},
			})
		case "session/close":
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
		case "session/set_model":
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
		case "session/prompt":
			plan := ` + "`" + `{"action":"play_now","explanation":"fallback ok","mood":"chill","energy":0.4,"ordered":false,"seed_tracks":[],"search_queries":["ambient"]}` + "`" + `
			switch mode {
			case "fallback_text":
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"text": plan}})
			case "fallback_output":
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"output": plan}})
			case "bad_json_plan":
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"text": "not valid json"}})
			case "empty_plan":
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"text": "{}"}})
			case "hang_prompt":
				// Never reply so caller context timeout triggers session/cancel deterministically.
			default:
				send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"text": plan}})
			}
		}
	}
}
`

func TestACPPromptPoolAndPlanner_AllEdgeCases(t *testing.T) {
	fakeBin := buildFakeBinary(t, "fake-acp-modes", fakeACPModesSrc)

	// NewACPPool(0), nil idleTTL, nil Close, zero-value ensureInitLocked.
	pDefault := NewACPPool(0)
	if pDefault.IdleTTL != DefaultACPIdleTTL {
		t.Errorf("NewACPPool(0).IdleTTL = %v, want %v", pDefault.IdleTTL, DefaultACPIdleTTL)
	}
	pDefault.Close()
	if got := (*ACPPool)(nil).idleTTL(); got != DefaultACPIdleTTL {
		t.Errorf("nil.idleTTL() = %v, want %v", got, DefaultACPIdleTTL)
	}
	(*ACPPool)(nil).Close()

	zeroPool := &ACPPool{}
	slot, _, err := zeroPool.getOrCreateSlot(acpWorkerKey{agent: "opencode", bin: fakeBin})
	if err != nil || slot == nil {
		t.Fatalf("zeroPool.getOrCreateSlot = (%v, %v), want non-nil slot", slot, err)
	}
	zeroPool.Close()
	if _, _, err := zeroPool.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr"); err == nil {
		t.Fatal("expected error calling runPrompt on closed pool")
	}

	// armIdleReapLocked stale generation returns early.
	genPool := NewACPPool(15 * time.Millisecond)
	defer genPool.Close()
	genSlot := &acpSlot{}
	genSlot.procMu.Lock()
	genPool.armIdleReapLocked(genSlot)
	genSlot.idleGen++ // invalidate the armed timer
	genSlot.procMu.Unlock()
	time.Sleep(40 * time.Millisecond)

	// runPrompt: pool closes while waiting on slot.runMu.
	lockPool := NewACPPool(time.Second)
	lockKey := acpWorkerKey{agent: "opencode", bin: fakeBin}
	lockSlot, _, err := lockPool.getOrCreateSlot(lockKey)
	if err != nil {
		t.Fatal(err)
	}
	lockSlot.runMu.Lock()
	errCh := make(chan error, 1)
	go func() {
		_, _, runErr := lockPool.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr")
		errCh <- runErr
	}()
	time.Sleep(25 * time.Millisecond)
	lockPool.Close()
	lockSlot.runMu.Unlock()
	if runErr := <-errCh; runErr == nil || !strings.Contains(runErr.Error(), "acp pool closed") {
		t.Fatalf("runPrompt(closed while waiting) = %v, want acp pool closed", runErr)
	}

	// runPrompt: startACPProc fails while pool is being closed (hang_init).
	initMarker := filepath.Join(t.TempDir(), "init-started")
	t.Setenv("VIBE_ACP_MODE", "hang_init")
	t.Setenv("VIBE_ACP_INIT_MARKER", initMarker)
	initClosePool := NewACPPool(time.Second)
	initErrCh := make(chan error, 1)
	go func() {
		_, _, runErr := initClosePool.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr")
		initErrCh <- runErr
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(initMarker); statErr == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	initClosePool.Close()
	if runErr := <-initErrCh; runErr == nil || !strings.Contains(runErr.Error(), "acp pool closed") {
		t.Fatalf("runPrompt(closed during init) = %v, want acp pool closed", runErr)
	}

	// runPrompt: pool closes right after startACPProc succeeds before storing slot.proc.
	t.Setenv("VIBE_ACP_MODE", "fallback_text")
	racePool := NewACPPool(time.Second)
	origStart := startACPProcFn
	t.Cleanup(func() { startACPProcFn = origStart })
	startACPProcFn = func(ctx context.Context, agent, bin, model string) (*acpProc, error) {
		proc, serr := origStart(ctx, agent, bin, model)
		if serr == nil {
			racePool.Close()
		}
		return proc, serr
	}
	if _, _, runErr := racePool.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr"); runErr == nil || !strings.Contains(runErr.Error(), "acp pool closed") {
		t.Fatalf("runPrompt(closed after start) = %v, want acp pool closed", runErr)
	}
	startACPProcFn = origStart

	// prompt error paths via runPrompt: fail_session_new and empty_session_id (also hits slot.proc cleanup when pool open).
	for _, mode := range []string{"fail_session_new", "empty_session_id"} {
		t.Setenv("VIBE_ACP_MODE", mode)
		ep := NewACPPool(time.Second)
		_, _, runErr := ep.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr")
		ep.Close()
		if runErr == nil || !strings.Contains(runErr.Error(), "session/new") {
			t.Errorf("runPrompt(mode=%s) = %v, want session/new error", mode, runErr)
		}
	}

	// prompt direct test: invalid model name triggers closeSessionBestEffort + error.
	t.Setenv("VIBE_ACP_MODE", "fallback_text")
	directProc, err := startACPProc(context.Background(), "opencode", fakeBin, "")
	if err != nil {
		t.Fatalf("startACPProc: %v", err)
	}
	if _, _, perr := directProc.prompt(context.Background(), "--bad-model", "sys", "usr"); perr == nil {
		t.Error("expected invalid model error in proc.prompt")
	}
	directProc.Close()

	// fallback_text (estimated usage) and fallback_output.
	for _, mode := range []string{"fallback_text", "fallback_output"} {
		t.Setenv("VIBE_ACP_MODE", mode)
		fp := NewACPPool(time.Second)
		text, usage, runErr := fp.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr")
		fp.Close()
		if runErr != nil || !strings.Contains(text, "fallback ok") || !usage.Estimated || usage.Total() == 0 {
			t.Errorf("runPrompt(mode=%s) = (%q, %+v, %v), want fallback ok + estimated usage", mode, text, usage, runErr)
		}
	}

	// Dead proc replacement in runPrompt + needRecycle when supportsSessionClose is false.
	t.Setenv("VIBE_ACP_MODE", "no_close")
	recPool := NewACPPool(time.Second)
	defer recPool.Close()
	if _, _, err := recPool.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr"); err != nil {
		t.Fatalf("initial no_close runPrompt: %v", err)
	}
	recKey := acpWorkerKey{agent: "opencode", bin: fakeBin}
	recSlot, _, _ := recPool.getOrCreateSlot(recKey)
	recSlot.procMu.Lock()
	recSlot.proc.sessionsUsed.Store(maxSessionsPerACPProc - 1)
	recSlot.procMu.Unlock()
	// Next prompt hits maxSessionsPerACPProc -> needRecycle == true -> closes and removes proc.
	if _, _, err := recPool.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr"); err != nil {
		t.Fatalf("recycle runPrompt: %v", err)
	}
	if recPool.ActiveWorkers() != 0 {
		t.Fatalf("ActiveWorkers after recycle = %d, want 0", recPool.ActiveWorkers())
	}

	// Dead proc in slot gets closed and replaced on next runPrompt.
	if _, _, err := recPool.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr"); err != nil {
		t.Fatalf("re-warm runPrompt: %v", err)
	}
	recSlot.procMu.Lock()
	warmProc := recSlot.proc
	recSlot.procMu.Unlock()
	warmProc.Close() // now !warmProc.alive(), while recSlot.proc still points to it
	if _, _, err := recPool.runPrompt(context.Background(), "opencode", fakeBin, "", "sys", "usr"); err != nil {
		t.Fatalf("dead-proc replacement runPrompt: %v", err)
	}

	// CloseDefaultACPPool and ACPPlanner.pool() default.
	origDefaultPool := DefaultACPPool
	t.Cleanup(func() { DefaultACPPool = origDefaultPool })
	DefaultACPPool = NewACPPool(time.Second)
	if (&ACPPlanner{Agent: "gemini-acp"}).pool() != DefaultACPPool {
		t.Error("ACPPlanner.pool() did not return DefaultACPPool when Pool is nil")
	}
	CloseDefaultACPPool()

	// ACPPlanner.agentName & Plan edge cases.
	if got := (&ACPPlanner{Agent: "gemini-acp"}).agentName(); got != "gemini" {
		t.Errorf("agentName(gemini-acp) = %q, want gemini", got)
	}
	if got := (&ACPPlanner{Agent: "custom-agent"}).agentName(); got != "custom-agent" {
		t.Errorf("agentName(custom-agent) = %q, want custom-agent", got)
	}
	if _, err := (&ACPPlanner{Agent: "unsupported"}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected unsupported ACP agent error")
	}

	// BinaryPath == "": LookPathACP error, then success.
	emptyHome := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", emptyHome)
	t.Setenv("USERPROFILE", emptyHome)
	if _, err := (&ACPPlanner{Agent: "opencode", Pool: recPool}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil {
		t.Error("expected LookPathACP error when opencode not on PATH")
	}

	binDir := t.TempDir()
	opencodeName := "opencode"
	if runtime.GOOS == "windows" {
		opencodeName = "opencode.exe"
	}
	copiedBin := filepath.Join(binDir, opencodeName)
	rawBin, err := os.ReadFile(fakeBin) //nolint:gosec // test binary built in t.TempDir
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copiedBin, rawBin, 0o700); err != nil { //nolint:gosec // test binary
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("VIBE_ACP_MODE", "fallback_text")
	plan, err := (&ACPPlanner{Agent: "opencode", Pool: recPool, Timeout: 5 * time.Second}).Plan(context.Background(), PlanRequest{Prompt: "chill", PlayerIdle: true})
	if err != nil || len(plan.SearchQueries) != 1 {
		t.Fatalf("ACPPlanner.Plan(LookPathACP) = (%+v, %v)", plan, err)
	}

	// Plan decode error and empty plan error.
	t.Setenv("VIBE_ACP_MODE", "bad_json_plan")
	badPool := NewACPPool(time.Second)
	defer badPool.Close()
	if _, err := (&ACPPlanner{Agent: "opencode", BinaryPath: fakeBin, Pool: badPool}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil || !strings.Contains(err.Error(), "decode plan") {
		t.Errorf("Plan(bad_json_plan) = %v, want decode plan error", err)
	}

	t.Setenv("VIBE_ACP_MODE", "empty_plan")
	emptyPool := NewACPPool(time.Second)
	defer emptyPool.Close()
	if _, err := (&ACPPlanner{Agent: "opencode", BinaryPath: fakeBin, Pool: emptyPool}).Plan(context.Background(), PlanRequest{Prompt: "chill"}); err == nil || !strings.Contains(err.Error(), "empty plan") {
		t.Errorf("Plan(empty_plan) = %v, want empty plan error", err)
	}

	// Deterministic context timeout during session/prompt -> exercises session/cancel sendRaw.
	t.Setenv("VIBE_ACP_MODE", "hang_prompt")
	cancelPool := NewACPPool(time.Second)
	defer cancelPool.Close()
	cancelCtx, cancelPrompt := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelPrompt()
	if _, _, err := cancelPool.runPrompt(cancelCtx, "opencode", fakeBin, "", "sys", "usr"); err == nil {
		t.Error("expected context deadline error during hang_prompt")
	}
}
