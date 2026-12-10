package attachment

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"denova/internal/portablepath"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

// ScopePrefix returns the portable relative directory prefix owning one scope's copies.
func ScopePrefix(scope Scope) string {
	return "attachments/v1/" + scopeKey(scope) + "/"
}

// CopyToScope duplicates one immutable attachment copy from sourceScope into
// targetScope so both conversations own independent storage and deletion of
// either conversation cannot invalidate the other.
func CopyToScope(stateRoot string, sourceScope, targetScope Scope, relPath string) (string, error) {
	stateRoot = strings.TrimSpace(stateRoot)
	relPath = strings.TrimSpace(relPath)
	if stateRoot == "" || strings.TrimSpace(sourceScope.Kind) == "" || strings.TrimSpace(sourceScope.ID) == "" ||
		strings.TrimSpace(targetScope.Kind) == "" || strings.TrimSpace(targetScope.ID) == "" {
		return "", errors.New("attachment copy requires state root, source scope, and target scope")
	}
	if err := portablepath.Validate(relPath); err != nil {
		return "", fmt.Errorf("invalid attachment path %q: %w", relPath, err)
	}
	sourcePrefix := ScopePrefix(sourceScope)
	if !strings.HasPrefix(relPath, sourcePrefix) {
		return "", fmt.Errorf("attachment path %q is outside its source conversation", relPath)
	}
	suffix := strings.TrimPrefix(relPath, sourcePrefix)
	if suffix == "" {
		return "", fmt.Errorf("attachment path %q has no file component", relPath)
	}
	sourceAbs := filepath.Join(stateRoot, filepath.FromSlash(relPath))
	info, err := os.Lstat(sourceAbs)
	if err != nil {
		return "", fmt.Errorf("inspect source attachment %q: %w", relPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("source attachment %q is not a regular file", relPath)
	}
	if info.Size() <= 0 || info.Size() > MaxFileBytes {
		return "", fmt.Errorf("source attachment %q has invalid size %d", relPath, info.Size())
	}
	data, err := os.ReadFile(sourceAbs)
	if err != nil {
		return "", fmt.Errorf("read source attachment %q: %w", relPath, err)
	}
	targetRel := ScopePrefix(targetScope) + suffix
	if err := portablepath.Validate(targetRel); err != nil {
		return "", fmt.Errorf("invalid target attachment path %q: %w", targetRel, err)
	}
	targetAbs := filepath.Join(stateRoot, filepath.FromSlash(targetRel))
	if err := os.MkdirAll(filepath.Dir(targetAbs), 0o700); err != nil {
		return "", fmt.Errorf("create target attachment directory: %w", err)
	}
	if err := writeCopy(targetAbs, data); err != nil {
		return "", fmt.Errorf("write target attachment %q: %w", targetRel, err)
	}
	return targetRel, nil
}

// CopyFiles clones a slice of attachment references, copying any file owned by
// sourceScope into targetScope and clearing host-local RuntimePath values.
func CopyFiles(stateRoot string, sourceScope, targetScope Scope, files []agentschema.Attachment) ([]agentschema.Attachment, error) {
	if len(files) == 0 {
		return nil, nil
	}
	copied := make([]agentschema.Attachment, len(files))
	sourcePrefix := ScopePrefix(sourceScope)
	for index, file := range files {
		file.RuntimePath = ""
		if strings.HasPrefix(strings.TrimSpace(file.Path), sourcePrefix) {
			nextPath, err := CopyToScope(stateRoot, sourceScope, targetScope, file.Path)
			if err != nil {
				return nil, err
			}
			file.Path = nextPath
		}
		copied[index] = file
	}
	return copied, nil
}
