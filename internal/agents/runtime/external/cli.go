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
	"path/filepath"
	"strings"
	"sync"
	"time"

	agentrun "denova/internal/agents/run"
	"denova/internal/hostruntime"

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

type cachedCLIVersionKey struct {
	path, args, minVersion string
	size, modTimeNano      int64
}

var (
	cliVersionCacheMu sync.RWMutex
	cliVersionCache   = map[cachedCLIVersionKey]*semver.Version{}
)

func cliVersionCacheKey(cmd *exec.Cmd, minVersion string) (cachedCLIVersionKey, bool) {
	if cmd == nil || cmd.Path == "" {
		return cachedCLIVersionKey{}, false
	}
	cleanPath := filepath.Clean(cmd.Path)
	if tempDir := filepath.Clean(os.TempDir()); tempDir != "" && (cleanPath == tempDir || strings.HasPrefix(cleanPath, tempDir+string(filepath.Separator))) {
		return cachedCLIVersionKey{}, false
	}
	info, err := os.Stat(cleanPath)
	if err != nil || !info.Mode().IsRegular() {
		return cachedCLIVersionKey{}, false
	}
	return cachedCLIVersionKey{
		path:        cleanPath,
		args:        strings.Join(cmd.Args, "\x00"),
		minVersion:  minVersion,
		size:        info.Size(),
		modTimeNano: info.ModTime().UnixNano(),
	}, true
}

func CheckVersion(_ context.Context, cmd *exec.Cmd, label string, extract func(string) (string, bool), minVersion string, unsupportedErr error) (*semver.Version, error) {
	cacheKey, cacheable := cliVersionCacheKey(cmd, minVersion)
	if cacheable {
		cliVersionCacheMu.RLock()
		cached := cliVersionCache[cacheKey]
		cliVersionCacheMu.RUnlock()
		if cached != nil {
			cp := *cached
			return &cp, nil
		}
	}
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
	if cacheable {
		cp := *v
		cliVersionCacheMu.Lock()
		if len(cliVersionCache) >= 32 {
			clear(cliVersionCache)
		}
		cliVersionCache[cacheKey] = &cp
		cliVersionCacheMu.Unlock()
	}
	return v, nil
}

// ConnectCLI validates an absolute CLI executable, initializes CLIClient with system proxy env,
// and verifies its minimum semantic version.
func ConnectCLI(ctx context.Context, executable string, args, env []string, label string, extract func(string) (string, bool), minVersion string, unsupportedErr error) (*CLIClient, *semver.Version, error) {
	if !filepath.IsAbs(executable) {
		return nil, nil, errors.New(label + " executable must be absolute")
	}
	if env == nil {
		env = hostruntime.WithSystemProxy(ctx, os.Environ())
	}
	c := &CLIClient{Executable: executable, BaseArgs: args, Env: env, state: ConnectionState{Status: "unchecked"}, active: map[*exec.Cmd]context.CancelFunc{}}
	setup, cancel := context.WithTimeout(ctx, InfrastructureTimeout)
	defer cancel()
	v, err := CheckVersion(setup, c.Command(setup, "--version"), label, extract, minVersion, unsupportedErr)
	if err != nil {
		return nil, nil, err
	}
	c.VersionStr = v.String()
	return c, v, nil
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

func (c *CLIClient) Version() string         { return c.VersionStr }
func (c *CLIClient) Status() ConnectionState { c.mu.Lock(); defer c.mu.Unlock(); return c.state }
func (c *CLIClient) Close() error            { return c.CloseWith(nil) }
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

func (c *CLIClient) CloseWith(onClose func()) error {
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
	if models, err = opts.Fetch(ctx); opts.AuthErr != nil && errors.Is(err, opts.AuthErr) {
		return ConnectionState{Status: "auth_required"}, Models{}, nil
	} else if err != nil {
		return state, Models{}, err
	}
	return ConnectionState{Status: "ready"}, models, nil
}

// SegmentStream accumulates ordered keyed text segments and emits chunk deltas.
type SegmentStream struct {
	Order    []string
	items    map[string]string
	complete map[string]bool
	Sep      string
	EmitKey  bool
}

func (s *SegmentStream) Append(host Host, key, value string, complete bool) error {
	if s.items == nil {
		s.items, s.complete = map[string]string{}, map[string]bool{}
	}
	if s.complete[key] {
		return nil
	}
	prior, exists := s.items[key]
	delta := value
	if complete {
		cmpPrior := prior
		if s.Sep != "" && len(s.Order) > 0 && s.Order[0] != key {
			cmpPrior = strings.TrimPrefix(cmpPrior, s.Sep)
		}
		if !strings.HasPrefix(value, cmpPrior) {
			return errors.New("final streamed message differs from streamed deltas")
		}
		delta, s.complete[key] = strings.TrimPrefix(value, cmpPrior), true
	}
	if !exists {
		if s.Sep != "" && len(s.Order) > 0 {
			delta = s.Sep + delta
		}
		s.Order, s.items[key] = append(s.Order, key), ""
	}
	s.items[key] += delta
	if delta == "" {
		return nil
	}
	data := map[string]any{"content": delta}
	if s.EmitKey {
		data["display_segment_id"] = key
	}
	return host.Emit(agentrun.Event{Type: "chunk", Data: data})
}

func (s *SegmentStream) Text() string {
	var sb strings.Builder
	for _, id := range s.Order {
		sb.WriteString(s.items[id])
	}
	return sb.String()
}

func ScanNDJSON(r io.Reader, maxBytes int, handle func([]byte) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxBytes)
	for scanner.Scan() {
		if line := bytes.TrimSpace(scanner.Bytes()); len(line) > 0 {
			if err := handle(line); errors.Is(err, ErrStopScan) {
				return nil
			} else if err != nil {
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

func NewTokenUsage(prompt, completion, total, cached, cacheWrite, reasoning int) *agentschema.TokenUsage {
	if total == 0 {
		total = prompt + completion
	}
	u := &agentschema.TokenUsage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: total}
	u.PromptTokenDetails.CachedTokens, u.PromptTokenDetails.CacheWriteTokens, u.CompletionTokensDetails.ReasoningTokens = cached, cacheWrite, reasoning
	return u
}

func usageFields(u *agentschema.TokenUsage) [6]*int {
	return [6]*int{&u.PromptTokens, &u.PromptTokenDetails.CachedTokens, &u.PromptTokenDetails.CacheWriteTokens, &u.CompletionTokens, &u.CompletionTokensDetails.ReasoningTokens, &u.TotalTokens}
}

func AddUsage(base, delta *agentschema.TokenUsage) *agentschema.TokenUsage {
	if delta == nil {
		return base
	}
	if base == nil {
		cp := *delta
		return &cp
	}
	src := usageFields(delta)
	for i, dst := range usageFields(base) {
		*dst += *src[i]
	}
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
	src := usageFields(previous)
	for i, dst := range usageFields(&d) {
		*dst -= *src[i]
		if clampZero {
			*dst = max(0, *dst)
		}
	}
	if !clampZero && (d.PromptTokens < 0 || d.CompletionTokens < 0 || d.TotalTokens < 0) {
		return nil
	}
	return &d
}

func ModelInputEstimator(model string) agentmodel.InputEstimator {
	return (providers.ModelConfig{Model: model}).InputEstimator()
}

func ResolveRuntimeModelName(explicit, profileID, apiModel string) string {
	if profileID != "" {
		return apiModel
	}
	return explicit
}

func ContainsAnyFold(s string, markers ...string) bool {
	lower := strings.ToLower(s)
	for _, m := range markers {
		if strings.Contains(lower, strings.ToLower(m)) {
			return true
		}
	}
	return false
}

func DecodeJSON[T any](data []byte) (T, error) {
	var v T
	return v, json.Unmarshal(data, &v)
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

// ControlResult holds the outcome of one asynchronous native interaction worker.
type ControlResult[T any] struct {
	ID    string
	RawID json.RawMessage
	Value T
	Err   error
}

// ControlGroup bounds and recovers concurrent native interaction requests for one attempt.
type ControlGroup[T any] struct {
	ctx     context.Context
	cancel  context.CancelFunc
	Done    chan ControlResult[T]
	pending map[string]context.CancelCauseFunc
	workers sync.WaitGroup
}

func NewControlGroup[T any](ctx context.Context, capacity int) *ControlGroup[T] {
	cctx, cancel := context.WithCancel(ctx)
	return &ControlGroup[T]{ctx: cctx, cancel: cancel, Done: make(chan ControlResult[T], capacity), pending: map[string]context.CancelCauseFunc{}}
}

func (g *ControlGroup[T]) Pending() int { return len(g.pending) }
func (g *ControlGroup[T]) Close()       { g.cancel(); g.workers.Wait() }

func (g *ControlGroup[T]) Start(id string, rawID json.RawMessage, work func(context.Context) (T, error)) bool {
	if id == "" || len(g.pending) >= cap(g.Done) || g.pending[id] != nil {
		return false
	}
	reqCtx, finish := context.WithCancelCause(g.ctx)
	g.pending[id] = finish
	g.workers.Add(1)
	go func() {
		defer g.workers.Done()
		res := ControlResult[T]{ID: id, RawID: rawID}
		defer func() {
			if v := recover(); v != nil {
				res.Err = fmt.Errorf("native interaction panic: %v", v)
				slog.Error("Native interaction panicked", "error", res.Err)
			}
			select {
			case g.Done <- res:
			case <-g.ctx.Done():
			}
		}()
		res.Value, res.Err = work(reqCtx)
	}()
	return true
}

func (g *ControlGroup[T]) Finish(id string) bool {
	finish, ok := g.pending[id]
	if ok {
		finish(nil)
		delete(g.pending, id)
	}
	return ok
}

func (g *ControlGroup[T]) Withdraw(id string) {
	if finish := g.pending[id]; finish != nil {
		finish(ErrInteractionWithdrawn)
		delete(g.pending, id)
	}
}
