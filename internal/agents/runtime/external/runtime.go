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

var (
	ErrSessionUnavailable = errors.New("runtime session cache is unavailable")
	ErrSuspended          = errors.New("external execution suspended")
	ErrSteered            = errors.New("external execution redirected")
)

const runtimeCacheVersion uint16 = 2

// Runtime owns disposable provider session bindings at the application boundary.
type Runtime struct {
	Selection     config.RuntimeSelection
	Acquire       func(context.Context) (Adapter, func(), error)
	CacheRoot     string
	ConnectionKey string
}

type SessionRequest struct {
	Key, Boundary string
	Input         Input
	Prepare       func(context.Context, Input, Adapter) (Input, error)
}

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

// RuntimeSession owns a provider lease through canonical commit and optional Goal evaluation.
type RuntimeSession struct {
	EvaluationUsage  func(context.Context, *agentschema.TokenUsage) error
	adapter          Adapter
	release          func()
	once             sync.Once
	input            Input
	cache            runtimeCache
	file, leaseFile  string
	leased, accepted bool
	stashed          []byte
	prepareInput     func(context.Context, Input, Adapter) (Input, error)
	rebuildAllowed   bool
}

func (rt *Runtime) cacheDir(sessionKey string) (string, error) {
	root := rt.CacheRoot
	if root == "" {
		dir, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(dir, "denova", "runtime-sessions")
	}
	key, err := json.Marshal(struct {
		Key        string
		Selection  config.RuntimeSelection
		Connection string
	}{sessionKey, rt.Selection, rt.ConnectionKey})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(key)
	return filepath.Join(root, hex.EncodeToString(digest[:])), nil
}

func (rt *Runtime) Invalidate(sessionKey string) error {
	if rt == nil || sessionKey == "" {
		return nil
	}
	dir, err := rt.cacheDir(sessionKey)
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

func (rt *Runtime) prepare(ctx context.Context, req SessionRequest) (*RuntimeSession, error) {
	if rt.Acquire == nil || req.Key == "" {
		return nil, errors.New("runtime requires a connection source and product identity")
	}
	dir, err := rt.cacheDir(req.Key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	prefix, err := json.Marshal(struct {
		Instructions  string
		Tools         []Tool
		PolicyVersion int
		Roots         [3]string
	}{req.Input.NativeInstructions(), req.Input.Tools, 2, [3]string{req.Input.Workspace, req.Input.StoreRoot, req.Input.DataRoot}})
	if err != nil {
		return nil, err
	}
	prefixHash := sha256.Sum256(prefix)
	file := filepath.Join(dir, "binding.json")
	lease := &RuntimeSession{
		file: file, leaseFile: file + ".lease", input: req.Input, prepareInput: req.Prepare, rebuildAllowed: true,
		cache: runtimeCache{Version: runtimeCacheVersion, Boundary: req.Boundary, PrefixKey: hex.EncodeToString(prefixHash[:])},
	}
	lease.input.Selection, lease.input.Directory = rt.Selection, dir
	if data, readErr := os.ReadFile(lease.file); readErr == nil {
		if err := os.Rename(lease.file, lease.leaseFile); err != nil {
			return nil, err
		}
		lease.leased = true
		var cached runtimeCache
		if json.Unmarshal(data, &cached) == nil && cached.Version == runtimeCacheVersion && cached.Boundary == req.Boundary && cached.PrefixKey == lease.cache.PrefixKey {
			lease.input.SessionID, lease.input.CumulativeUsage, lease.stashed = cached.SessionID, cached.CumulativeUsage, data
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}
	if lease.adapter, lease.release, err = rt.Acquire(ctx); err != nil {
		_ = lease.Close()
		return nil, err
	}
	return lease, nil
}

func (rt *Runtime) Run(ctx context.Context, req SessionRequest, host Host) (SessionResult, error) {
	lease, err := rt.prepare(ctx, req)
	if err != nil {
		return SessionResult{}, err
	}
	res, err := lease.run(ctx, host)
	return SessionResult{Result: res, Session: lease}, err
}

func (lease *RuntimeSession) run(ctx context.Context, host Host) (Result, error) {
	runAttempt := func(input Input) (Result, error) {
		if lease.prepareInput != nil {
			var err error
			if input, err = lease.prepareInput(ctx, input, lease.adapter); err != nil {
				return Result{}, err
			}
		}
		return lease.adapter.Run(ctx, input, host)
	}
	input := lease.input
	if input.SessionID != "" {
		input.History = nil
	}
	slog.InfoContext(ctx, "[external-runtime] provider session", "resume", input.SessionID, "history", len(input.History))
	result, err := runAttempt(input)
	if errors.Is(err, ErrSessionUnavailable) && input.SessionID != "" && lease.rebuildAllowed {
		slog.InfoContext(ctx, "Rebuilding runtime cache from canonical conversation")
		input = lease.input
		input.SessionID, input.CumulativeUsage = "", nil
		result, err = runAttempt(input)
	}
	if err == nil || result.Settled {
		lease.input.SessionID, lease.cache.SessionID = result.SessionID, result.SessionID
		lease.input.CumulativeUsage, lease.cache.CumulativeUsage = result.CumulativeUsage, result.CumulativeUsage
		if result.Plan != nil {
			lease.input.Plan = result.Plan.Items
		}
		lease.input.History, lease.rebuildAllowed = nil, false
	}
	return result, err
}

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

func writeFileAtomic(path string, body []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(body); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (lease *RuntimeSession) Evaluate(ctx context.Context, prompt string) (Result, error) {
	if lease.input.SessionID == "" {
		return Result{}, errors.New("runtime cannot fork without a session handle")
	}
	input := lease.input
	input.Mode, input.Text, input.Tools, input.History, input.Attachments = OperationEvaluate, prompt, nil, nil, nil
	res, err := lease.adapter.Run(ctx, input, maintenanceHost{})
	if lease.EvaluationUsage != nil && res.Usage != nil {
		err = errors.Join(err, lease.EvaluationUsage(context.WithoutCancel(ctx), res.Usage))
	}
	return res, err
}

func (rt *Runtime) Compact(ctx context.Context, req SessionRequest, host Host) (Result, error) {
	req.Input.Mode = OperationCompact
	res, err := rt.Run(ctx, req, host)
	if res.Session != nil {
		defer res.Session.Close()
	}
	if err != nil {
		return res.Result, err
	}
	return res.Result, res.Session.Accept(ctx, req.Boundary)
}
