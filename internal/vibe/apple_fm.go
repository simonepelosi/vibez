package vibe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	appleFMBackendName    = "apple-fm"
	appleFMProbeTimeout   = 500 * time.Millisecond
	appleFMCompileTimeout = 20 * time.Second
)

var (
	errAppleFMUnsupported  = errors.New("apple-fm requires macOS 26+ on Apple Silicon")
	resolveAppleFMHelperFn = resolveAppleFMHelper
)

// NormalizeAppleFMBackend reports whether name refers to the on-device macOS
// FoundationModels planner backend.
func NormalizeAppleFMBackend(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "apple-fm", "applefm", "foundationmodels", "foundation-models":
		return true
	default:
		return false
	}
}

// AppleFMPlanner runs on-device inference via macOS 26+ Apple FoundationModels
// (SystemLanguageModel.default) through a verified local Swift helper binary
// using constrained GenerationSchema decoding.
type AppleFMPlanner struct {
	// HelperPath optionally overrides the compiled helper path (used in tests
	// or when a prebuilt vibez-apple-fm helper is supplied explicitly).
	HelperPath string
	// Timeout bounds a single Plan invocation (defaults to DefaultPlanTimeout).
	Timeout time.Duration
}

// Name returns the planner identifier shown in the TUI Vibe badge.
func (p *AppleFMPlanner) Name() string {
	return appleFMBackendName
}

type appleFMInput struct {
	System string `json:"system"`
	User   string `json:"user"`
}

// ProbeAppleFM reports whether macOS FoundationModels is ready for inference
// and returns the verified helper binary path on success. When allowCompile is
// false (used during fast "auto" probes), an uncompiled helper triggers a
// non-blocking background build instead of blocking startup detection.
func ProbeAppleFM(ctx context.Context, allowCompile bool) (string, error) {
	helperPath, err := resolveAppleFMHelperFn(ctx, allowCompile)
	if err != nil {
		return "", err
	}
	if err := checkAppleFMHelper(ctx, helperPath); err != nil {
		return "", err
	}
	return helperPath, nil
}

func checkAppleFMHelper(ctx context.Context, helperPath string) error {
	if helperPath == "" {
		return errors.New("empty apple-fm helper path")
	}
	probeCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		probeCtx, cancel = context.WithTimeout(ctx, appleFMProbeTimeout)
		defer cancel()
	}

	cmd := exec.CommandContext(probeCtx, helperPath, "--check") //nolint:gosec // G204: helperPath is verified owner-only regular executable built from embedded source or sibling binary
	cmd.Env = scrubbedCLIEnv()
	var stdoutBuf, stderrBuf limitedBuffer
	stdoutBuf.max = 4096
	stderrBuf.max = 4096
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	cmd.WaitDelay = 250 * time.Millisecond

	if err := cmd.Run(); err != nil {
		reason := sanitizeVibeText(stderrBuf.String())
		if reason != "" {
			return fmt.Errorf("apple-fm unavailable: %s", reason)
		}
		return fmt.Errorf("apple-fm check failed: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(stdoutBuf.String()), "available") {
		return fmt.Errorf("apple-fm unexpected check response %q", sanitizeVibeText(stdoutBuf.String()))
	}
	return nil
}

// Plan executes the on-device Apple FoundationModels helper in an isolated
// 0700 temporary directory, passing system and user messages as JSON over stdin,
// and parses + sanitizes the constrained VibePlan output.
func (p *AppleFMPlanner) Plan(ctx context.Context, req PlanRequest) (*VibePlan, error) {
	helperPath := strings.TrimSpace(p.HelperPath)
	if helperPath == "" {
		resolved, err := resolveAppleFMHelperFn(ctx, true)
		if err != nil {
			return nil, err
		}
		helperPath = resolved
	}

	tmpDir, err := osMkdirTemp("", "vibez-apple-fm-*")
	if err != nil {
		return nil, fmt.Errorf("create hermetic temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	_ = os.Chmod(tmpDir, 0o700) //nolint:gosec // G302: 0700 is owner-only directory permission

	timeout := resolvePlanTimeout(p.Timeout)
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	userMsg := buildUserMessage(req)
	payload, err := jsonMarshal(appleFMInput{
		System: systemPrompt,
		User:   userMsg,
	})
	if err != nil {
		return nil, fmt.Errorf("apple-fm encode input: %w", err)
	}

	cmd := exec.CommandContext(runCtx, helperPath) //nolint:gosec // G204: helperPath is a verified local apple-fm helper binary
	configureSubprocessCancel(cmd)
	cmd.Dir = tmpDir
	cmd.Env = scrubbedCLIEnv()
	cmd.Stdin = bytes.NewReader(payload)
	var stdoutBuf, stderrBuf limitedBuffer
	stdoutBuf.max = maxCLIOutputBytes
	stderrBuf.max = maxCLIOutputBytes
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	cmd.WaitDelay = 500 * time.Millisecond

	waitErr := cmd.Run()
	rawOut := strings.TrimSpace(stdoutBuf.String())
	if rawOut == "" && waitErr != nil {
		return nil, fmt.Errorf("apple-fm failed: %w (%s)", waitErr, sanitizeVibeText(stderrBuf.String()))
	}

	extracted := extractJSONObject(rawOut)
	var plan VibePlan
	if err := json.Unmarshal([]byte(extracted), &plan); err != nil {
		if waitErr != nil {
			return nil, fmt.Errorf("apple-fm error: %w (%s)", waitErr, sanitizeVibeText(stderrBuf.String()))
		}
		return nil, fmt.Errorf("apple-fm decode plan: %w", err)
	}
	plan.Backend = appleFMBackendName
	plan.Usage = EstimateTokenUsage(systemPrompt+"\n\n"+userMsg, extracted)
	sanitized := SanitizePlan(&plan, req.PlayerIdle)
	if len(sanitized.SeedTracks) == 0 && len(sanitized.SearchQueries) == 0 {
		return nil, errors.New("apple-fm returned empty plan")
	}
	return sanitized, nil
}
