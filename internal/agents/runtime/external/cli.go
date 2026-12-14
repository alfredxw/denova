package external

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const InfrastructureTimeout = 15 * time.Second

var ErrStopScan = errors.New("stop scan")

func NewCLICommand(ctx context.Context, executable string, baseArgs, env []string, waitDelay time.Duration, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, executable, append(append([]string{}, baseArgs...), args...)...)
	cmd.Env, cmd.Stderr, cmd.WaitDelay = append([]string{}, env...), io.Discard, waitDelay
	ConfigureProcess(cmd)
	return cmd
}

func CheckVersion(_ context.Context, cmd *exec.Cmd, label string, extract func(string) (string, bool), minVersion string, unsupportedErr error) (*semver.Version, error) {
	body, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("read %s version: %w", label, err)
	}
	raw, ok := extract(string(body))
	if !ok {
		return nil, fmt.Errorf("%w: unrecognized CLI version output", unsupportedErr)
	}
	v, err := semver.StrictNewVersion(strings.TrimPrefix(strings.TrimSpace(raw), "v"))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid CLI semantic version: %v", unsupportedErr, err)
	}
	if v.LessThan(semver.MustParse(minVersion)) {
		return nil, fmt.Errorf("%w: minimum %s, installed %s", unsupportedErr, minVersion, v)
	}
	return v, nil
}

// CLIClient manages connection state, environment, and active child processes.
type CLIClient struct {
	Executable, VersionStr string
	BaseArgs, Env          []string
	mu                     sync.Mutex
	state                  ConnectionState
	closed                 bool
	active                 map[*exec.Cmd]context.CancelFunc
}

func NewCLIClient(executable string, baseArgs, env []string) CLIClient {
	return CLIClient{Executable: executable, BaseArgs: baseArgs, Env: env, state: ConnectionState{Status: "unchecked"}, active: map[*exec.Cmd]context.CancelFunc{}}
}

func (c *CLIClient) Version() string         { return c.VersionStr }
func (c *CLIClient) Status() ConnectionState { c.mu.Lock(); defer c.mu.Unlock(); return c.state }
func (c *CLIClient) Command(ctx context.Context, args ...string) *exec.Cmd {
	return NewCLICommand(ctx, c.Executable, c.BaseArgs, c.Env, InfrastructureTimeout, args...)
}

func (c *CLIClient) StartCmd(cmd *exec.Cmd, cancel context.CancelFunc, closedErr string) (func(), error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New(closedErr)
	}
	err := cmd.Start()
	if err == nil {
		if c.active == nil {
			c.active = map[*exec.Cmd]context.CancelFunc{}
		}
		c.active[cmd] = cancel
	}
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return func() { c.mu.Lock(); delete(c.active, cmd); c.mu.Unlock() }, nil
}

func (c *CLIClient) SetState(state ConnectionState, closedErr string) (ConnectionState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		c.state = ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionLost"}
		return c.state, errors.New(closedErr)
	}
	c.state = state
	return state, nil
}

func (c *CLIClient) Close(onClose func()) error {
	c.mu.Lock()
	c.closed, c.state = true, ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionLost"}
	for _, cancel := range c.active {
		cancel()
	}
	c.mu.Unlock()
	if onClose != nil {
		onClose()
	}
	return nil
}

type ProbeOptions struct {
	ClosedErr           string
	Precheck            func() (ConnectionState, error)
	Fetch               func(context.Context) (Models, error)
	AuthErr             error
	MapErr              func(error) (ConnectionState, bool)
	PreserveOnInterrupt func(ConnectionState, error) bool
}

func (c *CLIClient) ProbeCatalog(ctx context.Context, opts ProbeOptions) (state ConnectionState, models Models, err error) {
	state = ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionFailed"}
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closed {
			state, models, err = ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionLost"}, Models{}, errors.New(opts.ClosedErr)
			c.state = state
			return
		}
		if state.Status == "unavailable" && c.state.Status == "ready" &&
			(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) &&
			(opts.PreserveOnInterrupt == nil || opts.PreserveOnInterrupt(state, err)) {
			state, models = c.state, Models{}
			return
		}
		if opts.MapErr != nil && err != nil {
			if mapped, ok := opts.MapErr(err); ok {
				state = mapped
			}
		}
		c.state = state
	}()
	if opts.Precheck != nil {
		if preState, preErr := opts.Precheck(); preErr != nil {
			return preState, Models{}, preErr
		}
	}
	models, err = opts.Fetch(ctx)
	if opts.AuthErr != nil && errors.Is(err, opts.AuthErr) {
		return ConnectionState{Status: "auth_required"}, Models{}, nil
	}
	if err != nil {
		return state, Models{}, err
	}
	return ConnectionState{Status: "ready"}, models, nil
}

func ScanNDJSON(r io.Reader, maxBytes int, handle func([]byte) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxBytes)
	for scanner.Scan() {
		if line := bytes.TrimSpace(scanner.Bytes()); len(line) > 0 {
			if err := handle(line); err != nil {
				if errors.Is(err, ErrStopScan) {
					return nil
				}
				return err
			}
		}
	}
	return scanner.Err()
}

func EnsureWorkDir(dir, prefix string) (string, bool, func(), error) {
	if dir != "" {
		return dir, false, func() {}, nil
	}
	tmp, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", false, func() {}, err
	}
	return tmp, true, func() { _ = os.RemoveAll(tmp) }, nil
}

type BoundedBuffer struct {
	bytes.Buffer
	Limit int
	Tail  bool
}

func (b *BoundedBuffer) Write(p []byte) (int, error) {
	limit := b.Limit
	if limit <= 0 {
		limit = 8 << 10
	}
	if b.Tail {
		b.Buffer.Write(p)
		if b.Len() > limit {
			trimmed := append([]byte(nil), b.Bytes()[b.Len()-limit:]...)
			b.Reset()
			b.Buffer.Write(trimmed)
		}
	} else if rem := limit - b.Len(); rem > 0 {
		_, _ = b.Buffer.Write(p[:min(len(p), rem)])
	}
	return len(p), nil
}

func EnvValue(env []string, name string) string {
	for _, entry := range env {
		if key, value, _ := strings.Cut(entry, "="); strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func FilterEnv(env []string, drop func(upper string) bool, set map[string]string) []string {
	out := make([]string, 0, len(env)+len(set))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		_, rk := set[key]
		_, ru := set[upper]
		if (drop != nil && drop(upper)) || rk || ru {
			continue
		}
		out = append(out, entry)
	}
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	return out
}

func AddUsage(base, delta *agentschema.TokenUsage) *agentschema.TokenUsage {
	if delta == nil {
		return base
	}
	if base == nil {
		cp := *delta
		return &cp
	}
	base.PromptTokens += delta.PromptTokens
	base.PromptTokenDetails.CachedTokens += delta.PromptTokenDetails.CachedTokens
	base.PromptTokenDetails.CacheWriteTokens += delta.PromptTokenDetails.CacheWriteTokens
	base.CompletionTokens += delta.CompletionTokens
	base.CompletionTokensDetails.ReasoningTokens += delta.CompletionTokensDetails.ReasoningTokens
	base.TotalTokens += delta.TotalTokens
	return base
}

func DeltaUsage(current, previous *agentschema.TokenUsage, clampZero bool) *agentschema.TokenUsage {
	if current == nil {
		return nil
	}
	d := *current
	if previous == nil {
		return &d
	}
	d.PromptTokens -= previous.PromptTokens
	d.PromptTokenDetails.CachedTokens -= previous.PromptTokenDetails.CachedTokens
	d.PromptTokenDetails.CacheWriteTokens -= previous.PromptTokenDetails.CacheWriteTokens
	d.CompletionTokens -= previous.CompletionTokens
	d.CompletionTokensDetails.ReasoningTokens -= previous.CompletionTokensDetails.ReasoningTokens
	d.TotalTokens -= previous.TotalTokens
	if clampZero {
		d.PromptTokens, d.CompletionTokens, d.TotalTokens = max(0, d.PromptTokens), max(0, d.CompletionTokens), max(0, d.TotalTokens)
		d.PromptTokenDetails.CachedTokens, d.PromptTokenDetails.CacheWriteTokens = max(0, d.PromptTokenDetails.CachedTokens), max(0, d.PromptTokenDetails.CacheWriteTokens)
		d.CompletionTokensDetails.ReasoningTokens = max(0, d.CompletionTokensDetails.ReasoningTokens)
		return &d
	}
	if d.PromptTokens < 0 || d.CompletionTokens < 0 || d.TotalTokens < 0 {
		return nil
	}
	return &d
}

func ModelInputEstimator(model string) agentmodel.InputEstimator {
	return (providers.ModelConfig{Model: model}).InputEstimator()
}

func WatchSteeringInterrupt(ctx, runCtx context.Context, cancel context.CancelFunc, label string) func() {
	controls := SteeringFromContext(ctx)
	if controls == nil {
		return func() {}
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		defer func() {
			if v := recover(); v != nil {
				slog.ErrorContext(ctx, label+" steering failed", "panic", v)
				cancel()
			}
		}()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-controls.Changed:
				if _, pending, err := controls.Next(runCtx); err != nil {
					slog.ErrorContext(ctx, "Read "+label+" steering input failed", "error", err)
					cancel()
					return
				} else if pending {
					controls.Interrupt()
					return
				}
			}
		}
	}()
	return func() { cancel(); <-stopped }
}

func ValidateTools(tools []Tool) error {
	seen := make(map[string]bool, len(tools))
	for _, t := range tools {
		if t.Name == "" || seen[t.Name] || !json.Valid(t.Schema) {
			return errors.New("invalid or duplicate host tool definition")
		}
		seen[t.Name] = true
	}
	return nil
}
