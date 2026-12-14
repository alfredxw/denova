// Package toolartifact provides the workspace-bounded implementation behind
// Agent's provider-neutral ToolArtifactStore contract.
package toolartifact

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	workspacelayout "denova/internal/workspace"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// WorkspaceScopeOwner identifies one level in an artifact ownership hierarchy.
type WorkspaceScopeOwner struct {
	Kind, ID string
}

// WorkspaceScope is an immutable, validated ownership path beneath the workspace artifact directory.
type WorkspaceScope struct {
	namespace string
	owners    []WorkspaceScopeOwner
}

// NewWorkspaceScope creates an owned artifact scope requiring at least one owner.
func NewWorkspaceScope(namespace string, owners ...WorkspaceScopeOwner) (WorkspaceScope, error) {
	if namespace = strings.TrimSpace(namespace); !validScopeLabel(namespace) {
		return WorkspaceScope{}, fmt.Errorf("invalid artifact scope namespace %q", namespace)
	}
	if len(owners) == 0 {
		return WorkspaceScope{}, errors.New("artifact scope requires at least one owner")
	}
	validated := make([]WorkspaceScopeOwner, len(owners))
	for i, o := range owners {
		o.Kind, o.ID = strings.TrimSpace(o.Kind), strings.TrimSpace(o.ID)
		if !validScopeLabel(o.Kind) {
			return WorkspaceScope{}, fmt.Errorf("invalid artifact scope owner kind %q", o.Kind)
		}
		if o.ID == "" {
			return WorkspaceScope{}, fmt.Errorf("artifact scope owner %q requires an ID", o.Kind)
		}
		validated[i] = o
	}
	return WorkspaceScope{namespace, validated}, nil
}

// NewWorkspaceScopeStore creates a lazy artifact store for one validated workspace-owned scope.
func NewWorkspaceScopeStore(workspaceRoot string, scope WorkspaceScope) (*Store, error) {
	boundary, artifactRoot, err := resolveWorkspaceScope(workspaceRoot, scope)
	if err != nil {
		return nil, err
	}
	return NewBoundedStore(boundary, artifactRoot)
}

// WorkspaceScopeRoot resolves the absolute directory owned by scope without creating it.
func WorkspaceScopeRoot(workspaceRoot string, scope WorkspaceScope) (string, error) {
	_, artifactRoot, err := resolveWorkspaceScope(workspaceRoot, scope)
	return artifactRoot, err
}

// RemoveWorkspaceScope removes exactly one validated owned directory subtree through os.Root.
func RemoveWorkspaceScope(workspaceRoot string, scope WorkspaceScope) error {
	boundary, artifactRoot, err := resolveWorkspaceScope(workspaceRoot, scope)
	if err != nil {
		return err
	}
	rel, err := strictChildRel(boundary, artifactRoot)
	if err != nil {
		return errors.New("artifact scope root is outside its workspace boundary")
	}
	root, err := os.OpenRoot(boundary)
	if err != nil {
		return fmt.Errorf("open artifact workspace: %w", err)
	}
	defer root.Close()
	info, err := root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect artifact scope: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("artifact scope root is not a directory")
	}
	if err := root.RemoveAll(rel); err != nil {
		return fmt.Errorf("remove artifact scope: %w", err)
	}
	if err := syncArtifactDirectory(root, filepath.ToSlash(filepath.Dir(rel))); err != nil {
		return fmt.Errorf("sync artifact scope parent: %w", err)
	}
	return nil
}

func resolveWorkspaceScope(workspaceRoot string, scope WorkspaceScope) (string, string, error) {
	validated, err := NewWorkspaceScope(scope.namespace, scope.owners...)
	if err != nil {
		return "", "", err
	}
	boundary, err := canonicalDir(workspaceRoot, "artifact workspace")
	if err != nil {
		return "", "", err
	}
	parts := []string{"artifacts", validated.namespace}
	for _, o := range validated.owners {
		parts = append(parts, o.Kind+"-"+digest16(o.ID))
	}
	return boundary, workspacelayout.Path(boundary, parts...), nil
}

// Store publishes immutable artifacts beneath one already-existing boundary using os.Root.
type Store struct {
	boundaryRoot, artifactRoot string
}

// NewStateStore creates a lazy store beneath one Project Store root for an opaque Session scope.
func NewStateStore(stateRoot, scopeID string) (*Store, error) {
	if scopeID = strings.TrimSpace(scopeID); scopeID == "" {
		return nil, errors.New("artifact scope ID is required")
	}
	canonical, err := canonicalDir(stateRoot, "artifact state root")
	if err != nil {
		return nil, err
	}
	return NewBoundedStore(canonical, filepath.Join(canonical, "artifacts", "scope-"+digest16(scopeID)))
}

// NewBoundedStore creates a lazy store whose artifact directory is a strict descendant of boundaryRoot.
func NewBoundedStore(boundaryRoot, artifactRoot string) (*Store, error) {
	boundaryRoot, artifactRoot = strings.TrimSpace(boundaryRoot), strings.TrimSpace(artifactRoot)
	if !filepath.IsAbs(boundaryRoot) || !filepath.IsAbs(artifactRoot) {
		return nil, errors.New("artifact boundary and root must be absolute")
	}
	rel, err := strictChildRel(filepath.Clean(boundaryRoot), filepath.Clean(artifactRoot))
	if err != nil {
		return nil, errors.New("tool artifact root is outside its boundary")
	}
	canonicalBoundary, err := canonicalDir(boundaryRoot, "tool artifact boundary")
	if err != nil {
		return nil, err
	}
	return &Store{canonicalBoundary, rel}, nil
}

func (store *Store) checkReady(ctx context.Context) error {
	if store == nil || store.boundaryRoot == "" || store.artifactRoot == "" {
		return errors.New("tool artifact store is not configured")
	}
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}

func (store *Store) directFileRel(abs string) (string, bool) {
	rel, err := strictChildRel(filepath.Join(store.boundaryRoot, filepath.FromSlash(store.artifactRoot)), abs)
	return rel, err == nil && filepath.Dir(filepath.FromSlash(rel)) == "."
}

func (store *Store) BeginToolArtifact(ctx context.Context, req agenttool.ToolArtifactRequest) (agenttool.ToolArtifactWriter, error) {
	if err := store.checkReady(ctx); err != nil {
		return nil, err
	}
	contentType := strings.TrimSpace(req.MIMEType)
	if contentType == "" {
		return nil, errors.New("tool artifact content type is required")
	}
	purpose, err := resolvePurpose(req.Purpose)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(store.boundaryRoot)
	if err != nil {
		return nil, fmt.Errorf("open tool artifact boundary: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = root.Close()
		}
	}()
	if err := root.MkdirAll(store.artifactRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create tool artifact directory: %w", err)
	}
	if err := root.Chmod(store.artifactRoot, 0o700); err != nil {
		return nil, fmt.Errorf("secure tool artifact directory: %w", err)
	}
	id, err := artifactID(resolveCallID(ctx, req.ToolCallID), purpose)
	if err != nil {
		return nil, err
	}
	tempName, file, err := createStagingFile(root, store.artifactRoot)
	if err != nil {
		return nil, err
	}
	ok = true
	return &writer{
		root: root, file: file, tempName: tempName,
		finalName: filepath.ToSlash(filepath.Join(store.artifactRoot, id+normalizedExtension(req.Extension))),
		id:        id, purpose: purpose, contentType: contentType, digest: sha256.New(),
	}, nil
}

// VerifyToolArtifact proves that ref names a complete artifact published in this store
// for the expected execution identity.
func (store *Store) VerifyToolArtifact(ctx context.Context, ref agentschema.ToolArtifactRef, expected agenttool.ToolArtifactRequest) error {
	if err := store.checkReady(ctx); err != nil {
		return err
	}
	purpose := expected.Purpose
	if purpose == "" {
		purpose = agentschema.ToolArtifactPurposeAttachment
	}
	if ref.Purpose != purpose || !ref.Complete {
		return errors.New("tool artifact purpose or completeness does not match")
	}
	wantID, err := artifactID(resolveCallID(ctx, expected.ToolCallID), purpose)
	if err != nil {
		return err
	}
	if ref.ID != wantID {
		return errors.New("tool artifact execution identity does not match")
	}
	abs := filepath.Clean(strings.TrimSpace(ref.ReadablePath))
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(store.boundaryRoot, abs)
	}
	rel, ok := store.directFileRel(abs)
	if !ok || !strings.HasPrefix(filepath.Base(rel), wantID+".") {
		return errors.New("tool artifact path is outside the expected execution scope")
	}
	root, err := os.OpenRoot(store.boundaryRoot)
	if err != nil {
		return fmt.Errorf("open tool artifact boundary: %w", err)
	}
	defer root.Close()
	info, err := root.Lstat(filepath.ToSlash(filepath.Join(store.artifactRoot, rel)))
	if err != nil {
		return fmt.Errorf("inspect tool artifact: %w", err)
	}
	if !info.Mode().IsRegular() || ref.EstimatedBytes < 0 || (ref.EstimatedBytes > 0 && info.Size() != ref.EstimatedBytes) {
		return errors.New("tool artifact file metadata does not match")
	}
	return nil
}

// ResolveToolArtifactPath validates a durable relative reference and projects it beneath this store's boundary.
func (store *Store) ResolveToolArtifactPath(ctx context.Context, readablePath string) (string, error) {
	if err := store.checkReady(ctx); err != nil {
		return "", err
	}
	readablePath = strings.TrimSpace(readablePath)
	if readablePath == "" || filepath.IsAbs(readablePath) || strings.Contains(readablePath, "\\") {
		return "", errors.New("tool artifact durable path must be slash-relative")
	}
	abs := filepath.Join(store.boundaryRoot, filepath.FromSlash(readablePath))
	if _, ok := store.directFileRel(abs); !ok {
		return "", errors.New("tool artifact path is outside this store")
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", fmt.Errorf("inspect tool artifact: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("tool artifact path is not a regular file")
	}
	return abs, nil
}

type writer struct {
	root        *os.Root
	file        *os.File
	tempName    string
	finalName   string
	id          string
	purpose     agentschema.ToolArtifactPurpose
	contentType string
	digest      hash.Hash
	byteSize    int64
	terminal    bool
}

func (w *writer) Write(data []byte) (int, error) {
	if w == nil || w.file == nil || w.root == nil || w.terminal {
		return 0, errors.New("tool artifact writer is closed")
	}
	n, err := w.file.Write(data)
	if n > 0 {
		_, _ = w.digest.Write(data[:n])
		w.byteSize += int64(n)
	}
	return n, err
}

func (w *writer) Commit() (agentschema.ToolArtifactRef, error) {
	if w == nil || w.file == nil || w.root == nil || w.terminal {
		return agentschema.ToolArtifactRef{}, errors.New("tool artifact writer is closed")
	}
	abortErr := func(removeFinal bool, err error) (agentschema.ToolArtifactRef, error) {
		if removeFinal {
			_ = w.root.Remove(w.finalName)
		}
		_ = w.Abort()
		return agentschema.ToolArtifactRef{}, err
	}
	if err := w.file.Sync(); err != nil {
		return abortErr(false, fmt.Errorf("sync tool artifact: %w", err))
	}
	err := w.file.Close()
	w.file = nil
	if err != nil {
		return abortErr(false, fmt.Errorf("close tool artifact: %w", err))
	}
	replayed := false
	if err := w.root.Link(w.tempName, w.finalName); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return abortErr(false, fmt.Errorf("publish tool artifact: %w", err))
		}
		if matches, cmpErr := w.matchesPublishedArtifact(); cmpErr != nil {
			return abortErr(false, cmpErr)
		} else if !matches {
			return abortErr(false, fmt.Errorf("tool artifact call identity %q already has different content", w.id))
		}
		replayed = true
	}
	if err := w.root.Chmod(w.finalName, 0o600); err != nil {
		return abortErr(!replayed, fmt.Errorf("secure tool artifact: %w", err))
	}
	if err := w.root.Remove(w.tempName); err != nil && !errors.Is(err, os.ErrNotExist) {
		w.tempName = ""
		return abortErr(!replayed, fmt.Errorf("remove tool artifact staging file: %w", err))
	}
	w.tempName = ""
	if !replayed {
		if err := syncArtifactDirectory(w.root, filepath.ToSlash(filepath.Dir(w.finalName))); err != nil {
			return abortErr(true, fmt.Errorf("sync tool artifact directory: %w", err))
		}
	}
	w.terminal = true
	ref := agentschema.ToolArtifactRef{
		ID: w.id, Purpose: w.purpose, ReadablePath: w.finalName, ContentType: w.contentType,
		EstimatedBytes: w.byteSize, EstimatedTokens: estimatedTokens(w.byteSize), Complete: true,
		SHA256: hex.EncodeToString(w.digest.Sum(nil)),
	}
	_ = w.root.Close()
	w.root = nil
	return ref, nil
}

func (w *writer) Abort() error {
	if w == nil || w.terminal {
		return nil
	}
	w.terminal = true
	var err error
	if w.file != nil {
		err, w.file = errors.Join(err, w.file.Close()), nil
	}
	if w.root != nil {
		if w.tempName != "" {
			if rmErr := w.root.Remove(w.tempName); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				err = errors.Join(err, rmErr)
			}
			w.tempName = ""
		}
		err, w.root = errors.Join(err, w.root.Close()), nil
	}
	return err
}

func (w *writer) matchesPublishedArtifact() (bool, error) {
	info, err := w.root.Lstat(w.finalName)
	if err != nil {
		return false, fmt.Errorf("inspect published tool artifact: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != w.byteSize {
		return false, nil
	}
	f, err := w.root.Open(w.finalName)
	if err != nil {
		return false, fmt.Errorf("open published tool artifact: %w", err)
	}
	defer f.Close()
	d := sha256.New()
	if _, err := io.Copy(d, f); err != nil {
		return false, fmt.Errorf("hash published tool artifact: %w", err)
	}
	return string(d.Sum(nil)) == string(w.digest.Sum(nil)), nil
}

func canonicalDir(dir, label string) (string, error) {
	if dir = strings.TrimSpace(dir); dir == "" {
		return "", errors.New(label + " is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", label, err)
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("canonicalize %s: %w", label, err)
	}
	if info, err := os.Stat(canonical); err != nil {
		return "", fmt.Errorf("stat %s: %w", label, err)
	} else if !info.IsDir() {
		return "", errors.New(label + " is not a directory")
	}
	return canonical, nil
}

func strictChildRel(base, target string) (string, error) {
	rel, err := filepath.Rel(base, target)
	if err != nil || rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes boundary")
	}
	return filepath.ToSlash(rel), nil
}

func resolvePurpose(p agentschema.ToolArtifactPurpose) (agentschema.ToolArtifactPurpose, error) {
	switch p {
	case "":
		return agentschema.ToolArtifactPurposeAttachment, nil
	case agentschema.ToolArtifactPurposeCompleteModelOutput, agentschema.ToolArtifactPurposeCompleteToolOutput, agentschema.ToolArtifactPurposeAttachment:
		return p, nil
	default:
		return "", fmt.Errorf("unsupported tool artifact purpose %q", p)
	}
}

func resolveCallID(ctx context.Context, explicit string) string {
	for _, s := range []string{explicit, agentexecution.CurrentToolExecutionID(ctx), agentexecution.ToolCallID(ctx)} {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

func createStagingFile(root *os.Root, dir string) (string, *os.File, error) {
	for range 8 {
		id, err := randomID()
		if err != nil {
			return "", nil, err
		}
		name := filepath.ToSlash(filepath.Join(dir, ".pending-"+id))
		if f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600); err == nil {
			return name, f, nil
		} else if !errors.Is(err, os.ErrExist) {
			return "", nil, fmt.Errorf("create tool artifact: %w", err)
		}
	}
	return "", nil, errors.New("create tool artifact: staging name collisions exhausted")
}

func artifactID(callID string, purpose agentschema.ToolArtifactPurpose) (string, error) {
	if callID != "" {
		return "call-" + digest16(callID+"\x00"+string(purpose)), nil
	}
	return randomID()
}

func digest16(s string) string { d := sha256.Sum256([]byte(s)); return hex.EncodeToString(d[:16]) }

func randomID() (string, error) {
	var v [16]byte
	_, err := rand.Read(v[:])
	return hex.EncodeToString(v[:]), err
}

func validScopeLabel(v string) bool {
	if v == "" || len(v) > 32 {
		return false
	}
	for i, c := range v {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || (c == '-' && i > 0 && i < len(v)-1)) {
			return false
		}
	}
	return true
}

func normalizedExtension(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(ext, ".")))
	if ext == "" || len(ext) > 16 {
		return ".bin"
	}
	for _, c := range ext {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return ".bin"
		}
	}
	return "." + ext
}

func syncArtifactDirectory(root *os.Root, dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	h, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer h.Close()
	return h.Sync()
}

func estimatedTokens(n int64) int {
	if n <= 0 {
		return 0
	}
	return int(min((n+3)/4, int64(^uint(0)>>1)))
}
