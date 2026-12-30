package vibe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/simone-vibes/vibez/internal/version"
)

const (
	// DefaultACPIdleTTL is how long an idle warm ACP subprocess is kept alive
	// between vibe prompts before being reaped automatically.
	DefaultACPIdleTTL = 5 * time.Minute

	maxACPLineBytes       = 256 << 10 // 256 KiB cap per NDJSON message from an ACP agent
	acpSessionCloseGrace  = 2 * time.Second
	maxSessionsPerACPProc = 32
)

// codexACPSandboxConfigTOML locks down codex-acp inside its isolated CODEX_HOME
// to match the one-shot CLI sandbox (--sandbox read-only, empty mcp_servers,
// and untrusted approval policy so no tool runs without requesting permission).
const codexACPSandboxConfigTOML = "sandbox_mode = \"read-only\"\napproval_policy = \"untrusted\"\n\n[mcp_servers]\n"

// SupportedACPBackends lists the explicit ACP backend identifiers accepted by
// :vibe <backend> and "vibe_backend" in config.json. Only adapters that can be
// locked down to the same tool/MCP/settings isolation bar as CLIPlanner are
// exposed here.
var SupportedACPBackends = []string{
	"gemini-acp",
	"opencode-acp",
	"codex-acp",
}

// NormalizeACPBackend maps an explicit ACP backend name or alias to the
// underlying executable/agent identifier (e.g. "gemini-acp" -> "gemini",
// "opencode-acp" -> "opencode", "codex-acp" -> "codex-acp"). Returns "" if
// name is not a supported explicit ACP backend.
func NormalizeACPBackend(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "gemini-acp":
		return "gemini"
	case "opencode-acp":
		return "opencode"
	case "codex-acp":
		return "codex-acp"
	default:
		return ""
	}
}

// SupportsACP reports whether the canonical CLI agent supports warm ACP mode.
func SupportsACP(agent string) bool {
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "gemini", "opencode", "codex-acp":
		return true
	default:
		return false
	}
}

// LookPathACP locates the executable for an ACP-capable agent on PATH or in
// standard user-local bin directories.
func LookPathACP(agent string) (string, error) {
	canon := strings.ToLower(strings.TrimSpace(agent))
	if mapped := NormalizeACPBackend(canon); mapped != "" {
		canon = mapped
	}
	if !SupportsACP(canon) {
		return "", fmt.Errorf("unsupported ACP agent %q", agent)
	}
	if p, err := exec.LookPath(canon); err == nil && p != "" {
		return p, nil
	}
	for _, dir := range extraCLIBinDirs() {
		cand := filepath.Join(dir, canon)
		if runtimeGOOS == "windows" {
			for _, ext := range []string{".exe", ".cmd", ".bat"} {
				if isExecutableFileFn(cand + ext) {
					return cand + ext, nil
				}
			}
		} else if isExecutableFileFn(cand) {
			return cand, nil
		}
	}
	return "", fmt.Errorf("%s binary not found in PATH or user bin dirs", canon)
}

func acpDisplayBase(agent string) string {
	a := strings.ToLower(strings.TrimSpace(agent))
	if a == "" {
		return "acp"
	}
	if strings.HasSuffix(a, "-acp") {
		return a
	}
	return a + "-acp"
}

// prepareACPInvocation builds the hermetic argv and environment overrides to
// launch an ACP stdio JSON-RPC server in tmpDir with tools/MCP disabled.
func prepareACPInvocation(agent, tmpDir, model string) (args []string, extraEnv []string, err error) {
	model, err = ValidateCLIModelName(model)
	if err != nil {
		return nil, nil, err
	}

	switch agent {
	case "gemini":
		policyPath := filepath.Join(tmpDir, "gemini-policy.toml")
		if err := os.WriteFile(policyPath, []byte(geminiDenyPolicyTOML), 0o600); err != nil {
			return nil, nil, fmt.Errorf("write gemini acp policy: %w", err)
		}
		args = []string{
			"--acp",
			"--approval-mode", "plan",
			"--extensions", "none",
			"--admin-policy", policyPath,
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		return args, nil, nil

	case "opencode":
		return []string{"acp"}, []string{
			`OPENCODE_CONFIG_CONTENT={"plugin":[],"mcp":{},"tools":{"*":false},"permission":{"*":"deny"}}`,
			`OPENCODE_PERMISSION={"*":"deny"}`,
		}, nil

	case "codex-acp":
		codexHome, herr := prepareIsolatedCodexHomeWithConfig(tmpDir, []byte(codexACPSandboxConfigTOML))
		if herr != nil {
			return nil, nil, herr
		}
		return nil, []string{"CODEX_HOME=" + codexHome}, nil

	default:
		return nil, nil, fmt.Errorf("unsupported ACP agent %q", agent)
	}
}

// ── ACP JSON-RPC 2.0 Wire Types ─────────────────────────────────────────────

type acpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *acpRPCError) Error() string {
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, sanitizeVibeText(e.Message))
}

type acpEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

type acpResponse struct {
	Result json.RawMessage
	Err    error
}

type acpInitError struct {
	err error
}

func (e *acpInitError) Error() string { return e.err.Error() }
func (e *acpInitError) Unwrap() error { return e.err }

// ── Warm ACP Process ────────────────────────────────────────────────────────

type acpProc struct {
	agent                string
	tmpDir               string
	cmd                  *exec.Cmd
	stdin                io.WriteCloser
	stderr               limitedBuffer
	writeMu              sync.Mutex
	supportsSessionClose bool
	sessionsUsed         atomic.Int32

	nextID atomic.Int64

	mu        sync.Mutex
	closed    bool
	pending   map[int64]chan acpResponse
	activeSID string
	activeBuf *limitedBuffer
	doneCh    chan struct{}
	closeOnce sync.Once
}

var (
	acpExecCommand = exec.Command
	startACPProcFn = startACPProc
)

func startACPProc(ctx context.Context, agent, bin, model string) (*acpProc, error) {
	tmpDir, err := osMkdirTemp("", "vibez-acp-*")
	if err != nil {
		return nil, fmt.Errorf("create acp temp dir: %w", err)
	}
	_ = os.Chmod(tmpDir, 0o700) //nolint:gosec // G302: owner-only isolated working directory

	args, extraEnv, err := prepareACPInvocation(agent, tmpDir, model)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	if isWindowsBatchShim(bin) {
		if err := validateBatchArgs(args); err != nil {
			_ = os.RemoveAll(tmpDir)
			return nil, fmt.Errorf("%s: %w", agent, err)
		}
	}

	// Do not bind the warm subprocess lifetime to the first request's ctx so
	// subsequent prompts can reuse it until idle TTL or explicit Close().
	cmd := acpExecCommand(bin, args...) //nolint:gosec // G204: bin resolved from allowlisted ACP agent
	configureSubprocessGroup(cmd)
	cmd.Dir = tmpDir
	cmd.Env = scrubbedCLIEnv(extraEnv...)
	cmd.WaitDelay = 500 * time.Millisecond

	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		_ = os.RemoveAll(tmpDir)
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}

	p := &acpProc{
		agent:   agent,
		tmpDir:  tmpDir,
		cmd:     cmd,
		stdin:   stdin,
		pending: make(map[int64]chan acpResponse),
		doneCh:  make(chan struct{}),
	}
	p.stderr.max = maxCLIOutputBytes
	cmd.Stderr = &p.stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = os.RemoveAll(tmpDir)
		return nil, &acpInitError{err: fmt.Errorf("%s acp start: %w", agent, err)}
	}

	go p.readLoop(stdout)

	if err := p.initialize(ctx); err != nil {
		p.Close()
		return nil, &acpInitError{err: fmt.Errorf("%s acp initialize: %w", agent, err)}
	}
	return p, nil
}

func (p *acpProc) alive() bool {
	select {
	case <-p.doneCh:
		return false
	default:
	}
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	return !closed
}

func (p *acpProc) Close() {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		for id, ch := range p.pending {
			ch <- acpResponse{Err: errors.New("acp session closed")}
			delete(p.pending, id)
		}
		p.activeSID = ""
		p.activeBuf = nil
		p.mu.Unlock()

		p.writeMu.Lock()
		_ = p.stdin.Close()
		p.writeMu.Unlock()

		killACPCommand(p.cmd)
		_ = p.cmd.Wait()
		_ = os.RemoveAll(p.tmpDir)
	})
}

func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var line []byte
	for {
		frag, isPrefix, err := r.ReadLine()
		if len(frag) > 0 {
			remaining := maxBytes - len(line)
			if remaining > 0 {
				if len(frag) > remaining {
					line = append(line, frag[:remaining]...)
				} else {
					line = append(line, frag...)
				}
			}
		}
		if err != nil {
			return line, err
		}
		if !isPrefix {
			return line, nil
		}
	}
}

func (p *acpProc) readLoop(stdout io.Reader) {
	defer close(p.doneCh)
	reader := bufio.NewReaderSize(stdout, 16*1024)
	for {
		line, err := readBoundedLine(reader, maxACPLineBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			p.handleLine(trimmed)
		}
		if err != nil {
			break
		}
	}
	p.mu.Lock()
	errMsg := sanitizeVibeText(p.stderr.String())
	eofErr := errors.New("acp process exited")
	if errMsg != "" {
		eofErr = fmt.Errorf("acp process exited (%s)", errMsg)
	}
	for id, ch := range p.pending {
		ch <- acpResponse{Err: eofErr}
		delete(p.pending, id)
	}
	p.mu.Unlock()
}

func (p *acpProc) handleLine(line []byte) {
	var env acpEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}

	// Incoming notification or request from agent -> client.
	if env.Method != "" {
		if len(env.ID) > 0 && string(env.ID) != "null" {
			// Agent-initiated RPC request: always deny permissions and refuse
			// any filesystem/terminal client callbacks in a separate goroutine
			// so readLoop never blocks on stdin backpressure.
			go p.handleAgentRequest(env.ID, env.Method, env.Params)
			return
		}
		p.handleNotification(env.Method, env.Params)
		return
	}

	// Response to one of our pending client -> agent requests.
	if len(env.ID) == 0 {
		return
	}
	var id int64
	if err := json.Unmarshal(env.ID, &id); err != nil {
		return
	}
	p.mu.Lock()
	ch, ok := p.pending[id]
	if ok {
		delete(p.pending, id)
	}
	p.mu.Unlock()
	if !ok {
		return
	}
	if env.Error != nil {
		ch <- acpResponse{Err: env.Error}
		return
	}
	ch <- acpResponse{Result: env.Result}
}

func (p *acpProc) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var payload struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &payload); err != nil {
		return
	}
	if payload.Update.SessionUpdate != "agent_message_chunk" {
		return
	}
	if payload.Update.Content.Type != "" && payload.Update.Content.Type != "text" {
		return
	}
	if payload.Update.Content.Text == "" {
		return
	}

	p.mu.Lock()
	if p.activeBuf != nil && (p.activeSID == "" || payload.SessionID == "" || payload.SessionID == p.activeSID) {
		_, _ = p.activeBuf.Write([]byte(payload.Update.Content.Text))
	}
	p.mu.Unlock()
}

func (p *acpProc) handleAgentRequest(id json.RawMessage, method string, params json.RawMessage) {
	if method == "session/request_permission" {
		var req struct {
			Options []struct {
				OptionID string `json:"optionId"`
				Kind     string `json:"kind"`
			} `json:"options"`
		}
		_ = json.Unmarshal(params, &req)

		var outcome map[string]any
		var rejectID string
		for _, opt := range req.Options {
			if opt.Kind == "reject_always" {
				rejectID = opt.OptionID
				break
			}
			if opt.Kind == "reject_once" && rejectID == "" {
				rejectID = opt.OptionID
			}
		}
		if rejectID != "" {
			outcome = map[string]any{
				"outcome":  "selected",
				"optionId": rejectID,
			}
		} else {
			outcome = map[string]any{
				"outcome": "cancelled",
			}
		}
		_ = p.sendRaw(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result": map[string]any{
				"outcome": outcome,
			},
		})
		return
	}

	// Refuse all fs/*, terminal/*, or unknown agent-to-client callbacks.
	_ = p.sendRaw(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    -32601,
			"message": "client method disabled in vibez vibe sandbox",
		},
	})
}

func (p *acpProc) sendRaw(msg any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(raw)
	return err
}

func (p *acpProc) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := p.nextID.Add(1)
	ch := make(chan acpResponse, 1)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("acp session closed")
	}
	p.pending[id] = ch
	p.mu.Unlock()

	if err := p.sendRaw(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, err
	}

	select {
	case resp := <-ch:
		return resp.Result, resp.Err
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (p *acpProc) initialize(ctx context.Context) error {
	res, err := p.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs": map[string]bool{
				"readTextFile":  false,
				"writeTextFile": false,
			},
			"terminal": false,
		},
		"clientInfo": map[string]string{
			"name":    "vibez",
			"version": version.Version,
		},
	})
	if err != nil {
		return err
	}
	var initResp struct {
		AgentCapabilities struct {
			SessionCapabilities struct {
				Close json.RawMessage `json:"close"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	if json.Unmarshal(res, &initResp) == nil {
		rawClose := bytes.TrimSpace(initResp.AgentCapabilities.SessionCapabilities.Close)
		if len(rawClose) > 0 && string(rawClose) != "null" {
			p.supportsSessionClose = true
		}
	}
	return nil
}

func (p *acpProc) closeSessionBestEffort(sid string) {
	if !p.supportsSessionClose || sid == "" || !p.alive() {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), acpSessionCloseGrace)
	defer cancel()
	_, _ = p.call(closeCtx, "session/close", map[string]string{
		"sessionId": sid,
	})
}

func (p *acpProc) prompt(ctx context.Context, model, sysPrompt, userMsg string) (string, TokenUsage, error) {
	newRes, err := p.call(ctx, "session/new", map[string]any{
		"cwd":        p.tmpDir,
		"mcpServers": []any{},
	})
	if err != nil {
		return "", TokenUsage{}, fmt.Errorf("session/new: %w", err)
	}
	var sessionResp struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(newRes, &sessionResp); err != nil || sessionResp.SessionID == "" {
		return "", TokenUsage{}, fmt.Errorf("session/new: missing sessionId")
	}
	sid := sessionResp.SessionID
	p.sessionsUsed.Add(1)

	if model != "" {
		cleanModel, verr := ValidateCLIModelName(model)
		if verr != nil {
			p.closeSessionBestEffort(sid)
			return "", TokenUsage{}, verr
		}
		if cleanModel != "" {
			// Best-effort: some agents accept --model on CLI and omit session/set_model.
			_, _ = p.call(ctx, "session/set_model", map[string]any{
				"sessionId": sid,
				"modelId":   cleanModel,
			})
		}
	}

	var textBuf limitedBuffer
	textBuf.max = maxCLIOutputBytes
	p.mu.Lock()
	p.activeSID = sid
	p.activeBuf = &textBuf
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.activeSID = ""
		p.activeBuf = nil
		p.mu.Unlock()
	}()

	combined := sysPrompt + "\n\n" + userMsg
	promptRes, err := p.call(ctx, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt": []map[string]string{
			{"type": "text", "text": combined},
		},
	})
	if err != nil {
		if ctx.Err() != nil {
			_ = p.sendRaw(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/cancel",
				"params": map[string]string{
					"sessionId": sid,
				},
			})
		}
		return "", TokenUsage{}, fmt.Errorf("session/prompt: %w", err)
	}

	// Release session-side memory on warm agents that advertise sessionCapabilities.close.
	p.closeSessionBestEffort(sid)

	text := strings.TrimSpace(textBuf.String())
	if text == "" {
		var fallback struct {
			Output string `json:"output"`
			Text   string `json:"text"`
		}
		if json.Unmarshal(promptRes, &fallback) == nil {
			if fallback.Text != "" {
				text = strings.TrimSpace(fallback.Text)
			} else if fallback.Output != "" {
				text = strings.TrimSpace(fallback.Output)
			}
		}
	}

	usage, ok := parseCLITokenUsage(string(promptRes), "")
	if !ok {
		usage = EstimateTokenUsage(combined, text)
	}
	return text, usage, nil
}

// ── Warm Idle-Reaped ACP Session Pool ───────────────────────────────────────

type acpWorkerKey struct {
	agent string
	bin   string
	model string
}

type acpSlot struct {
	// runMu serializes prompts on this worker slot; Close() never acquires
	// runMu so shutting down during a slow/hung prompt returns immediately.
	runMu sync.Mutex

	// procMu protects proc, idleTimer, and idleGen and is never held across I/O.
	procMu    sync.Mutex
	proc      *acpProc
	idleTimer *time.Timer
	idleGen   uint64
}

// ACPPool keeps at most one warm ACP subprocess per (agent, binary, model)
// tuple and automatically reaps idle workers after IdleTTL with zero polling.
type ACPPool struct {
	IdleTTL time.Duration

	mu      sync.Mutex
	closed  bool
	closeCh chan struct{}
	slots   map[acpWorkerKey]*acpSlot
}

// NewACPPool returns a new warm ACP session pool with the given idle TTL
// (defaults to DefaultACPIdleTTL when <= 0).
func NewACPPool(idleTTL time.Duration) *ACPPool {
	if idleTTL <= 0 {
		idleTTL = DefaultACPIdleTTL
	}
	return &ACPPool{
		IdleTTL: idleTTL,
		closeCh: make(chan struct{}),
		slots:   make(map[acpWorkerKey]*acpSlot),
	}
}

func (pool *ACPPool) idleTTL() time.Duration {
	if pool != nil && pool.IdleTTL > 0 {
		return pool.IdleTTL
	}
	return DefaultACPIdleTTL
}

func (pool *ACPPool) ensureInitLocked() {
	if pool.closeCh == nil {
		pool.closeCh = make(chan struct{})
	}
	if pool.slots == nil {
		pool.slots = make(map[acpWorkerKey]*acpSlot)
	}
}

func (pool *ACPPool) isClosed() bool {
	pool.mu.Lock()
	closed := pool.closed
	pool.mu.Unlock()
	return closed
}

func (pool *ACPPool) getOrCreateSlot(key acpWorkerKey) (*acpSlot, <-chan struct{}, error) {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.closed {
		return nil, nil, errors.New("acp pool closed")
	}
	pool.ensureInitLocked()
	slot, ok := pool.slots[key]
	if !ok {
		slot = &acpSlot{}
		pool.slots[key] = slot
	}
	return slot, pool.closeCh, nil
}

// ActiveWorkers returns the number of currently live warm ACP subprocesses.
func (pool *ACPPool) ActiveWorkers() int {
	pool.mu.Lock()
	slots := make([]*acpSlot, 0, len(pool.slots))
	for _, s := range pool.slots {
		slots = append(slots, s)
	}
	pool.mu.Unlock()

	n := 0
	for _, s := range slots {
		s.procMu.Lock()
		proc := s.proc
		s.procMu.Unlock()
		if proc != nil && proc.alive() {
			n++
		}
	}
	return n
}

// Close immediately terminates all warm ACP subprocesses (including any with
// an in-flight prompt) and cleans up their temporary dirs without waiting on
// pending prompts.
func (pool *ACPPool) Close() {
	if pool == nil {
		return
	}
	pool.mu.Lock()
	if !pool.closed {
		pool.closed = true
		if pool.closeCh != nil {
			close(pool.closeCh)
		}
	}
	slots := make([]*acpSlot, 0, len(pool.slots))
	for k, s := range pool.slots {
		slots = append(slots, s)
		delete(pool.slots, k)
	}
	pool.mu.Unlock()

	for _, s := range slots {
		s.procMu.Lock()
		if s.idleTimer != nil {
			s.idleTimer.Stop()
			s.idleTimer = nil
		}
		s.idleGen++
		proc := s.proc
		s.proc = nil
		s.procMu.Unlock()

		if proc != nil {
			proc.Close()
		}
	}
}

func (pool *ACPPool) armIdleReapLocked(slot *acpSlot) {
	slot.idleGen++
	gen := slot.idleGen
	ttl := pool.idleTTL()
	slot.idleTimer = time.AfterFunc(ttl, func() {
		slot.procMu.Lock()
		if slot.idleGen != gen {
			slot.procMu.Unlock()
			return
		}
		proc := slot.proc
		slot.proc = nil
		slot.idleTimer = nil
		slot.procMu.Unlock()
		if proc != nil {
			proc.Close()
		}
	})
}

func (pool *ACPPool) runPrompt(ctx context.Context, agent, bin, model, sysPrompt, userMsg string) (string, TokenUsage, error) {
	key := acpWorkerKey{agent: agent, bin: bin, model: model}
	slot, closeCh, err := pool.getOrCreateSlot(key)
	if err != nil {
		return "", TokenUsage{}, err
	}

	// Cancel in-flight startup or prompt immediately if pool.Close() is called.
	effCtx, effCancel := context.WithCancel(ctx)
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-closeCh:
			effCancel()
		case <-stopWatch:
		}
	}()
	defer func() {
		close(stopWatch)
		effCancel()
	}()

	slot.runMu.Lock()
	defer slot.runMu.Unlock()

	if pool.isClosed() {
		return "", TokenUsage{}, errors.New("acp pool closed")
	}

	slot.procMu.Lock()
	if slot.idleTimer != nil {
		slot.idleTimer.Stop()
		slot.idleTimer = nil
	}
	slot.idleGen++
	proc := slot.proc
	if proc != nil && !proc.alive() {
		slot.proc = nil
		slot.procMu.Unlock()
		proc.Close()
		proc = nil
	} else {
		slot.procMu.Unlock()
	}

	if proc == nil {
		started, startErr := startACPProcFn(effCtx, agent, bin, model)
		if startErr != nil {
			if pool.isClosed() {
				return "", TokenUsage{}, errors.New("acp pool closed")
			}
			return "", TokenUsage{}, startErr
		}
		slot.procMu.Lock()
		if pool.isClosed() {
			slot.procMu.Unlock()
			started.Close()
			return "", TokenUsage{}, errors.New("acp pool closed")
		}
		slot.proc = started
		slot.procMu.Unlock()
		proc = started
	}

	text, usage, err := proc.prompt(effCtx, model, sysPrompt, userMsg)
	if err != nil {
		// Discard the worker on cancellation, pool shutdown, or transport error
		// so a wedged process is never reused on the next vibe request.
		slot.procMu.Lock()
		if slot.proc == proc {
			slot.proc = nil
		}
		slot.procMu.Unlock()
		proc.Close()
		if pool.isClosed() {
			return "", TokenUsage{}, errors.New("acp session closed")
		}
		return "", TokenUsage{}, err
	}

	// Recycle workers that do not support session/close once they hit the
	// session cap so server-side session state cannot grow without bound.
	needRecycle := !proc.supportsSessionClose && proc.sessionsUsed.Load() >= maxSessionsPerACPProc

	slot.procMu.Lock()
	if !pool.isClosed() && proc.alive() && !needRecycle && slot.proc == proc {
		pool.armIdleReapLocked(slot)
		slot.procMu.Unlock()
		return text, usage, nil
	}
	if slot.proc == proc {
		slot.proc = nil
	}
	slot.procMu.Unlock()
	proc.Close()
	return text, usage, nil
}

// DefaultACPPool is the process-wide warm ACP session pool shared by ACPPlanner
// instances when Pool is nil. Call CloseDefaultACPPool on application exit.
var DefaultACPPool = NewACPPool(DefaultACPIdleTTL)

// CloseDefaultACPPool stops all warm ACP subprocesses in DefaultACPPool.
func CloseDefaultACPPool() {
	DefaultACPPool.Close()
}

// ── ACPPlanner ──────────────────────────────────────────────────────────────

// ACPPlanner executes vibe planning over a warm, idle-reaped ACP stdio
// JSON-RPC 2.0 session (e.g. `gemini --acp`, `opencode acp`, `codex-acp`),
// eliminating cold-start latency on repeat prompts.
type ACPPlanner struct {
	Agent         string        // canonical agent ("gemini", "opencode", "codex-acp")
	BinaryPath    string        // resolved executable path (optional; resolved lazily if empty)
	Model         string        // optional model override
	Timeout       time.Duration // per-call timeout (defaults to DefaultPlanTimeout)
	Pool          *ACPPool      // optional pool override (defaults to DefaultACPPool)
	FallbackToCLI bool          // when true and ACP init fails, retry via one-shot CLIPlanner
}

func (p *ACPPlanner) agentName() string {
	raw := strings.ToLower(strings.TrimSpace(p.Agent))
	if mapped := NormalizeACPBackend(raw); mapped != "" {
		return mapped
	}
	if canon := NormalizeCLIAgent(raw); canon != "" {
		return canon
	}
	return raw
}

// Name returns the planner identifier shown in the TUI Vibe badge
// (e.g. "gemini-acp" or "gemini-acp:gemini-2.5-flash").
func (p *ACPPlanner) Name() string {
	base := acpDisplayBase(p.agentName())
	if m := sanitizeVibeText(p.Model); m != "" {
		return base + ":" + m
	}
	return base
}

func (p *ACPPlanner) pool() *ACPPool {
	if p.Pool != nil {
		return p.Pool
	}
	return DefaultACPPool
}

// Plan sends the vibe prompt over a warm ACP session (starting and initializing
// one lazily on the first call) and parses + sanitizes the returned VibePlan.
func (p *ACPPlanner) Plan(ctx context.Context, req PlanRequest) (*VibePlan, error) {
	agent := p.agentName()
	if !SupportsACP(agent) {
		return nil, fmt.Errorf("unsupported ACP agent %q", p.Agent)
	}
	bin := p.BinaryPath
	if bin == "" {
		resolved, err := LookPathACP(agent)
		if err != nil {
			return nil, err
		}
		bin = resolved
	}

	timeout := resolvePlanTimeout(p.Timeout)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	userMsg := buildUserMessage(req)
	rawOut, usage, err := p.pool().runPrompt(runCtx, agent, bin, p.Model, systemPrompt, userMsg)
	if err != nil {
		var initErr *acpInitError
		if p.FallbackToCLI && errors.As(err, &initErr) && NormalizeCLIAgent(agent) != "" {
			cli := &CLIPlanner{
				Agent:      agent,
				BinaryPath: bin,
				Model:      p.Model,
				Timeout:    p.Timeout,
			}
			return cli.Plan(ctx, req)
		}
		return nil, err
	}

	extracted := extractJSONObject(rawOut)
	var plan VibePlan
	if err := json.Unmarshal([]byte(extracted), &plan); err != nil {
		return nil, fmt.Errorf("%s decode plan: %w", p.Name(), err)
	}
	plan.Backend = p.Name()
	plan.Usage = usage
	sanitized := SanitizePlan(&plan, req.PlayerIdle)
	if len(sanitized.SeedTracks) == 0 && len(sanitized.SearchQueries) == 0 {
		return nil, fmt.Errorf("%s returned empty plan", p.Name())
	}
	return sanitized, nil
}
