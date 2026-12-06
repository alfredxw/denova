package external

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"denova/config"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

// ErrSessionUnavailable is valid only before a provider admits new work.
// Reconstruction must never retry a possibly executed tool effect.
var ErrSessionUnavailable = errors.New("runtime session cache is unavailable")

// Application controls preserve pending questions, drafts and tool receipts.
var ErrSuspended = errors.New("external execution suspended")
var ErrSteered = errors.New("external execution redirected")

// Runtime owns disposable provider sessions at the Denova application boundary.
// It neither constructs nor runs a Native Agent. The product controller owns
// admission, tools, controls and canonical acceptance through Host.
type Runtime struct {
	Selection     config.RuntimeSelection
	Acquire       func(context.Context) (Adapter, func(), error)
	CacheRoot     string
	ConnectionKey string
}

// SessionRequest binds a provider cache to an exact canonical product boundary.
// Key contains stable Project and product Session/branch identity, never paths.
// Boundary is the existing journal source cursor or Game branch head/version.
// Input.History is needed only on a cache miss; Input.Text is the new input.
type SessionRequest struct {
	Key      string
	Boundary string
	Input    Input
	// Prepare bounds and projects only the input actually sent to the provider.
	// History is empty on an aligned resume; source summaries run on cache misses.
	Prepare func(context.Context, Input, Adapter) (Input, error)
}

const runtimeCacheVersion uint16 = 2

type runtimeCache struct {
	Version         uint16                  `json:"version"`
	SessionID       string                  `json:"session_id"`
	Boundary        string                  `json:"boundary"`
	PrefixKey       string                  `json:"prefix_key"`
	CumulativeUsage *agentschema.TokenUsage `json:"cumulative_usage,omitempty"`
}

type SessionResult struct {
	Result
	Session *RuntimeSession
}

// RuntimeSession owns a provider lease through canonical commit and optional
// read-only Goal evaluation. Accept is called only after the product commits;
// every other exit leaves the cache invalid for safe reconstruction.
type RuntimeSession struct {
	EvaluationUsage func(context.Context, *agentschema.TokenUsage) error
	adapter         Adapter
	release         func()
	once            sync.Once
	input           Input
	cache           runtimeCache
	file            string
	leaseFile       string
	leased          bool
	stashed         []byte
	accepted        bool
	prepareInput    func(context.Context, Input, Adapter) (Input, error)
	rebuildAllowed  bool
}

func (runtime *Runtime) cacheDir(sessionKey string) (string, error) {
	root := runtime.CacheRoot
	if root == "" {
		var err error
		root, err = os.UserCacheDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(root, "denova", "runtime-sessions")
	}
	key, err := json.Marshal(struct {
		Key        string
		Selection  config.RuntimeSelection
		Connection string
	}{sessionKey, runtime.Selection, runtime.ConnectionKey})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(key)
	return filepath.Join(root, hex.EncodeToString(digest[:])), nil
}

// Invalidate removes any stored provider cache binding and stale lease file for
// sessionKey so the next attempt reconstructs from canonical product history.
func (runtime *Runtime) Invalidate(sessionKey string) error {
	if runtime == nil || sessionKey == "" {
		return nil
	}
	dir, err := runtime.cacheDir(sessionKey)
	if err != nil {
		return err
	}
	var removeErr error
	for _, name := range []string{"binding.json", "binding.json.lease"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			removeErr = errors.Join(removeErr, err)
		}
	}
	return removeErr
}

func (runtime *Runtime) prepare(ctx context.Context, request SessionRequest) (*RuntimeSession, error) {
	if runtime.Acquire == nil || request.Key == "" {
		return nil, errors.New("runtime requires a connection source and product identity")
	}
	dir, err := runtime.cacheDir(request.Key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	prefix, err := json.Marshal(struct {
		Instructions  string
		Tools         []Tool
		PolicyVersion int
		Roots         [3]string
	}{request.Input.NativeInstructions(), request.Input.Tools, 2, [3]string{request.Input.Workspace, request.Input.StoreRoot, request.Input.DataRoot}})
	if err != nil {
		return nil, err
	}
	prefixHash := sha256.Sum256(prefix)
	lease := &RuntimeSession{file: filepath.Join(dir, "binding.json"), input: request.Input, prepareInput: request.Prepare, rebuildAllowed: true,
		cache: runtimeCache{Version: runtimeCacheVersion, Boundary: request.Boundary, PrefixKey: hex.EncodeToString(prefixHash[:])}}
	lease.leaseFile = lease.file + ".lease"
	lease.input.Selection, lease.input.Directory = runtime.Selection, dir
	data, readErr := os.ReadFile(lease.file)
	if readErr == nil {
		// Lease the binding instead of deleting it: exactly one attempt owns the
		// provider conversation, and Close restores the acknowledged binding when
		// the attempt never commits. Deleting here made one failure drop reuse for
		// good, which forced a full source rebuild on every later turn.
		if err := os.Rename(lease.file, lease.leaseFile); err != nil {
			return nil, err
		}
		lease.leased = true
		var cached runtimeCache
		if json.Unmarshal(data, &cached) == nil && cached.Version == runtimeCacheVersion &&
			cached.Boundary == request.Boundary && cached.PrefixKey == lease.cache.PrefixKey {
			lease.input.SessionID, lease.input.CumulativeUsage = cached.SessionID, cached.CumulativeUsage
			lease.stashed = data
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}
	lease.adapter, lease.release, err = runtime.Acquire(ctx)
	if err != nil {
		_ = lease.Close()
		return nil, err
	}
	return lease, nil
}

func (runtime *Runtime) Run(ctx context.Context, request SessionRequest, host Host) (SessionResult, error) {
	lease, err := runtime.prepare(ctx, request)
	if err != nil {
		return SessionResult{}, err
	}
	result, err := lease.run(ctx, host)
	return SessionResult{Result: result, Session: lease}, err
}

func (lease *RuntimeSession) run(ctx context.Context, host Host) (Result, error) {
	input := lease.input
	if input.SessionID != "" {
		input.History = nil
	}
	// An empty resume id with canonical history present is the signature of a
	// conversation rebuilt on every attempt instead of continued.
	slog.InfoContext(ctx, "[external-runtime] provider session", "resume", input.SessionID, "history", len(input.History))
	var err error
	if lease.prepareInput != nil {
		input, err = lease.prepareInput(ctx, input, lease.adapter)
		if err != nil {
			return Result{}, err
		}
	}
	result, err := lease.adapter.Run(ctx, input, host)
	if errors.Is(err, ErrSessionUnavailable) && input.SessionID != "" && lease.rebuildAllowed {
		slog.InfoContext(ctx, "Rebuilding runtime cache from canonical conversation")
		input = lease.input
		input.SessionID, input.CumulativeUsage = "", nil
		if lease.prepareInput != nil {
			input, err = lease.prepareInput(ctx, input, lease.adapter)
			if err != nil {
				return Result{}, err
			}
		}
		result, err = lease.adapter.Run(ctx, input, host)
	}
	// A product may deliberately interrupt a settled turn after its terminal
	// tool commits (Game). Keep that handle available; only the product's later
	// Accept call can bind it to canonical history. Cancellation alone never
	// makes an unconfirmed provider continuation reusable.
	if err == nil || result.Settled {
		lease.input.SessionID, lease.cache.SessionID = result.SessionID, result.SessionID
		lease.input.CumulativeUsage, lease.cache.CumulativeUsage = result.CumulativeUsage, result.CumulativeUsage
		if result.Plan != nil {
			lease.input.Plan = result.Plan.Items
		}
		lease.input.History = nil
		lease.rebuildAllowed = false
	}
	return result, err
}

// Continue keeps the same provider session for Game validation or appended input.
// The caller supplies the next tool set explicitly, including none after final
// structured submission. History cannot be replayed into an aligned session.
func (lease *RuntimeSession) Continue(ctx context.Context, input Input, host Host) (Result, error) {
	lease.input.Text, lease.input.Attachments, lease.input.Tools = input.Text, input.Attachments, input.Tools
	return lease.run(ctx, host)
}

func (lease *RuntimeSession) Accept(_ context.Context, boundary string) error {
	if lease.cache.SessionID == "" {
		return nil
	}
	lease.cache.Boundary = boundary
	body, err := json.Marshal(lease.cache)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(lease.file, body); err != nil {
		return err
	}
	lease.accepted = true
	if lease.leased {
		_ = os.Remove(lease.leaseFile)
	}
	return nil
}

func (lease *RuntimeSession) Close() error {
	lease.once.Do(func() {
		if lease.release != nil {
			lease.release()
		}
		if !lease.accepted && len(lease.stashed) > 0 {
			// The attempt never committed: restore the last acknowledged binding so
			// provider reuse survives a single failure. A newer binding written by a
			// concurrent attempt always wins.
			if _, err := os.Stat(lease.file); errors.Is(err, os.ErrNotExist) {
				_ = writeFileAtomic(lease.file, lease.stashed)
			}
		}
		if lease.leased {
			_ = os.Remove(lease.leaseFile)
		}
	})
	return nil
}

// writeFileAtomic replaces path through a unique sibling temporary file so a
// crash or concurrent writer never corrupts an in-flight binding.
func writeFileAtomic(path string, body []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(temporary)
	}
	if _, err := file.Write(body); err != nil {
		cleanup()
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func (lease *RuntimeSession) Evaluate(ctx context.Context, prompt string) (Result, error) {
	if lease.input.SessionID == "" {
		return Result{}, errors.New("runtime cannot fork without a session handle")
	}
	input := lease.input
	input.Mode, input.Text, input.Tools, input.History, input.Attachments = OperationEvaluate, prompt, nil, nil, nil
	result, err := lease.adapter.Run(ctx, input, maintenanceHost{})
	if lease.EvaluationUsage != nil && result.Usage != nil {
		err = errors.Join(err, lease.EvaluationUsage(context.WithoutCancel(ctx), result.Usage))
	}
	return result, err
}

func (runtime *Runtime) Compact(ctx context.Context, request SessionRequest, host Host) (Result, error) {
	request.Input.Mode = OperationCompact
	result, err := runtime.Run(ctx, request, host)
	if result.Session != nil {
		defer result.Session.Close()
	}
	if err != nil {
		return result.Result, err
	}
	return result.Result, result.Session.Accept(ctx, request.Boundary)
}
