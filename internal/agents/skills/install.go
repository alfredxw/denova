package skills

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// MaxInstallArchiveBytes bounds Skill ZIP archive downloads.
	MaxInstallArchiveBytes int64 = 32 * 1024 * 1024

	maxInstallExtractedBytes int64 = 128 * 1024 * 1024
	maxInstallExtractedFiles       = 4096

	// remoteStateFile remains hidden from Skill file listings/revisions if present on disk.
	remoteStateFile = ".denova-source.json"
)

var installSkillContainers = []string{
	"skills",
	"skills/.curated",
	"skills/.experimental",
	"skills/.system",
	".agents/skills",
	".codex/skills",
	".claude/skills",
	".aider-desk/skills",
	"data/skills",
	"agent/skills",
	".continue/skills",
	".cursor/skills",
	".goose/skills",
	".qwen/skills",
	".roo/skills",
}

// InstallCandidate describes one Skill directory discovered in an import source.
type InstallCandidate struct {
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	Description   string `json:"description,omitempty"`
	SourcePath    string `json:"source_path"`
	Conflict      bool   `json:"conflict"`
	InvalidReason string `json:"invalid_reason,omitempty"`
}

// InstallPreview lists Skill candidates discovered before installation.
type InstallPreview struct {
	Candidates []InstallCandidate `json:"candidates"`
}

func PreviewDirectory(ctx context.Context, dirs []Directory, scope Scope, root string) (InstallPreview, error) {
	if ctx.Err() != nil {
		return InstallPreview{}, ctx.Err()
	}
	root = normalizePath(root)
	if root == "" {
		return InstallPreview{}, errors.New("skill source directory is required")
	}
	if fi, err := os.Stat(root); err != nil {
		return InstallPreview{}, err
	} else if !fi.IsDir() {
		return InstallPreview{}, fmt.Errorf("skill source is not a directory: %s", root)
	}

	skillDirs, err := discoverSkillDirs(root)
	if err != nil {
		return InstallPreview{}, err
	}
	candidates := make([]InstallCandidate, 0, len(skillDirs))
	for _, skillDir := range skillDirs {
		candidates = append(candidates, parseInstallCandidate(ctx, root, skillDir))
	}
	markCandidateNameConflicts(candidates)
	markTargetScopeConflicts(candidates, dirs, scope)
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].SourcePath < candidates[j].SourcePath
	})
	return InstallPreview{Candidates: candidates}, nil
}

func discoverSkillDirs(root string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(skillDir string) {
		skillDir = filepath.Clean(skillDir)
		if seen[skillDir] {
			return
		}
		seen[skillDir] = true
		out = append(out, skillDir)
	}
	if fileExists(filepath.Join(root, SkillFileName)) {
		add(root)
	}
	for _, container := range installSkillContainers {
		containerPath := filepath.Join(root, filepath.FromSlash(container))
		if fi, err := os.Stat(containerPath); err != nil || !fi.IsDir() {
			continue
		}
		if err := discoverContainerSkillDirs(containerPath, add); err != nil {
			return nil, err
		}
	}
	sort.Strings(out)
	return out, nil
}

func discoverContainerSkillDirs(containerPath string, add func(string)) error {
	entries, err := os.ReadDir(containerPath)
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		child := filepath.Join(containerPath, entry.Name())
		if fileExists(filepath.Join(child, SkillFileName)) {
			add(child)
			continue
		}
		grandchildren, err := os.ReadDir(child)
		if err != nil {
			return err
		}
		sort.Slice(grandchildren, func(i, j int) bool {
			return grandchildren[i].Name() < grandchildren[j].Name()
		})
		for _, grandchild := range grandchildren {
			if !grandchild.IsDir() {
				continue
			}
			grandchildPath := filepath.Join(child, grandchild.Name())
			if fileExists(filepath.Join(grandchildPath, SkillFileName)) {
				add(grandchildPath)
			}
		}
	}
	return nil
}

func parseInstallCandidate(ctx context.Context, root, skillDir string) InstallCandidate {
	sourcePath := relativeInstallSourcePath(root, skillDir)
	candidate := InstallCandidate{
		ID:         candidateID(sourcePath),
		SourcePath: sourcePath,
	}
	data, err := os.ReadFile(filepath.Join(skillDir, SkillFileName))
	if err != nil {
		candidate.InvalidReason = err.Error()
		return candidate
	}
	rec, err := parseRecord(ctx, Directory{Scope: ScopeUser, Path: root, Writable: false}, filepath.Join(skillDir, SkillFileName), string(data))
	if err != nil {
		candidate.InvalidReason = err.Error()
		return candidate
	}
	candidate.Name = rec.summary.Name
	candidate.Description = rec.summary.Description
	return candidate
}

func markCandidateNameConflicts(candidates []InstallCandidate) {
	counts := map[string]int{}
	for _, candidate := range candidates {
		if candidate.InvalidReason == "" && candidate.Name != "" {
			counts[candidate.Name]++
		}
	}
	for i := range candidates {
		if candidates[i].Name != "" && counts[candidates[i].Name] > 1 {
			candidates[i].Conflict = true
		}
	}
}

func markTargetScopeConflicts(candidates []InstallCandidate, dirs []Directory, scope Scope) {
	if scope == "" {
		return
	}
	dir, err := directoryForScope(dirs, scope)
	if err != nil {
		return
	}
	for i := range candidates {
		if candidates[i].InvalidReason != "" || candidates[i].Name == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir.Path, candidates[i].Name)); err == nil {
			candidates[i].Conflict = true
		}
	}
}

func relativeInstallSourcePath(root, skillDir string) string {
	rel, err := filepath.Rel(root, skillDir)
	if err != nil || rel == "." {
		return "."
	}
	return filepath.ToSlash(rel)
}

func candidateID(sourcePath string) string {
	sum := sha256.Sum256([]byte(filepath.ToSlash(sourcePath)))
	return hex.EncodeToString(sum[:8])
}

func copySkillDir(src, dst string) error {
	var total int64
	files := 0
	return filepath.WalkDir(src, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, filePath)
		if err != nil {
			return err
		}
		target, err := safeInstallJoin(dst, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Skill contains symlink: %s", rel)
		}
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("Skill contains unsupported file: %s", rel)
		}
		files++
		if files > maxInstallExtractedFiles {
			return fmt.Errorf("Skill contains too many files")
		}
		in, err := os.Open(filePath)
		if err != nil {
			return err
		}
		written, writeErr := writeLimitedInstallFile(target, in, info.Mode().Perm(), maxInstallExtractedBytes-total)
		closeErr := in.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
		total += written
		if total > maxInstallExtractedBytes {
			return fmt.Errorf("Skill content is too large")
		}
		return nil
	})
}

func writeLimitedInstallFile(target string, reader io.Reader, mode os.FileMode, remaining int64) (int64, error) {
	if remaining < 0 {
		return 0, fmt.Errorf("Skill content is too large")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, err
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o644
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	written, err := io.Copy(out, io.LimitReader(reader, remaining+1))
	if err != nil {
		return written, err
	}
	if written > remaining {
		return written, fmt.Errorf("Skill content is too large")
	}
	return written, nil
}

func safeInstallJoin(root, name string) (string, error) {
	root = filepath.Clean(root)
	cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if cleaned == "." || cleaned == "/" {
		return root, nil
	}
	if path.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("Skill archive contains invalid path: %s", name)
	}
	target := filepath.Join(root, filepath.FromSlash(cleaned))
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("Skill archive contains invalid path: %s", name)
	}
	return target, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
