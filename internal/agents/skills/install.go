package skills

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	urlpkg "net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"denova/internal/hostruntime"
	"denova/internal/localfs"
	"denova/internal/publicnet"
	workspacelayout "denova/internal/workspace"
)

const (
	MaxInstallArchiveBytes   int64 = 32 * 1024 * 1024
	maxInstallExtractedBytes int64 = 128 * 1024 * 1024
	maxInstallExtractedFiles       = 4096
	remoteStateFile                = ".denova-source.json"
)

var (
	installSkillContainers = []string{
		"skills", "skills/.curated", "skills/.experimental", "skills/.system",
		".agents/skills", ".codex/skills", ".claude/skills", ".aider-desk/skills",
		"data/skills", "agent/skills", ".continue/skills", ".cursor/skills",
		".goose/skills", ".qwen/skills", ".roo/skills",
	}
	skillInstallHTTPClient     = newSkillInstallHTTPClient()
	workspaceSkillMigrateLocks sync.Map
)

type InstallCandidate struct {
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	Description   string `json:"description,omitempty"`
	SourcePath    string `json:"source_path"`
	Conflict      bool   `json:"conflict"`
	InvalidReason string `json:"invalid_reason,omitempty"`
}

type InstallPreview struct {
	Candidates []InstallCandidate `json:"candidates"`
}

func PreviewDirectory(ctx context.Context, dirs []Directory, scope Scope, root string) (InstallPreview, error) {
	if err := ctx.Err(); err != nil {
		return InstallPreview{}, err
	}
	if root = normalizePath(root); root == "" {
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
	cands, counts := make([]InstallCandidate, len(skillDirs)), map[string]int{}
	for i, dir := range skillDirs {
		src := "."
		if rel, err := filepath.Rel(root, dir); err == nil && rel != "." {
			src = filepath.ToSlash(rel)
		}
		sum := sha256.Sum256([]byte(src))
		c := InstallCandidate{ID: hex.EncodeToString(sum[:8]), SourcePath: src}
		if data, err := os.ReadFile(filepath.Join(dir, SkillFileName)); err != nil {
			c.InvalidReason = err.Error()
		} else if rec, err := parseRecord(ctx, Directory{Scope: ScopeUser, Path: root}, filepath.Join(dir, SkillFileName), string(data)); err != nil {
			c.InvalidReason = err.Error()
		} else {
			c.Name, c.Description = rec.summary.Name, rec.summary.Description
			counts[c.Name]++
		}
		cands[i] = c
	}
	targetDir, targetErr := directoryForScope(dirs, scope)
	for i := range cands {
		if cands[i].InvalidReason != "" || cands[i].Name == "" {
			continue
		}
		if counts[cands[i].Name] > 1 {
			cands[i].Conflict = true
		} else if scope != "" && targetErr == nil {
			_, err := os.Stat(filepath.Join(targetDir.Path, cands[i].Name))
			cands[i].Conflict = err == nil
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].SourcePath < cands[j].SourcePath })
	return InstallPreview{Candidates: cands}, nil
}

func discoverSkillDirs(root string) ([]string, error) {
	seen, out := map[string]bool{}, []string{}
	add := func(d string) {
		if d = filepath.Clean(d); !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			child := filepath.Join(dir, e.Name())
			if info, err := os.Stat(filepath.Join(child, SkillFileName)); err == nil && !info.IsDir() {
				add(child)
			} else if depth < 2 {
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if info, err := os.Stat(filepath.Join(root, SkillFileName)); err == nil && !info.IsDir() {
		add(root)
	}
	for _, c := range installSkillContainers {
		cp := filepath.Join(root, filepath.FromSlash(c))
		if fi, err := os.Stat(cp); err == nil && fi.IsDir() {
			if err := walk(cp, 1); err != nil {
				return nil, err
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func newSkillInstallHTTPClient() *http.Client {
	client := publicnet.NewHTTPClientWithProxy(hostruntime.NewHTTPProxy())
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("remote Skill archive redirect limit exceeded")
		}
		return validateArchiveURL(req.URL)
	}
	return client
}

func validateArchiveURL(u *urlpkg.URL) error {
	if u == nil || u.Scheme != "https" || u.Hostname() == "" {
		return errors.New("remote Skill archive URL must be an absolute https:// URL")
	}
	if u.User != nil {
		return errors.New("remote Skill archive URL must not contain user credentials")
	}
	return nil
}

// DownloadRemoteArchive downloads and validates an HTTPS Skill ZIP archive.
func DownloadRemoteArchive(ctx context.Context, archiveURL string) ([]byte, error) {
	u, err := urlpkg.Parse(strings.TrimSpace(archiveURL))
	if err != nil || validateArchiveURL(u) != nil {
		return nil, errors.Join(err, validateArchiveURL(u))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/zip, application/octet-stream, */*")
	req.Header.Set("User-Agent", "denova-skill-installer")
	resp, err := skillInstallHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download Remote Skill archive failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("download Remote Skill archive failed: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	sizeErr := fmt.Errorf("Remote Skill archive must be %dMB or smaller", MaxInstallArchiveBytes/(1024*1024))
	if resp.ContentLength > MaxInstallArchiveBytes {
		return nil, sizeErr
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxInstallArchiveBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxInstallArchiveBytes {
		return nil, sizeErr
	}
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		return nil, errors.New("download Remote Skill archive failed: response is not a ZIP archive; use a GitHub repository/tree URL such as owner/repo, or an HTTPS URL that downloads a .zip file directly")
	}
	return data, nil
}

// MigrateWorkspaceSkills copies legacy book-owned Skill bundles into <book>/skills.
func MigrateWorkspaceSkills(workspace string) error {
	if workspace = normalizePath(workspace); workspace == "" {
		return nil
	}
	lockVal, _ := workspaceSkillMigrateLocks.LoadOrStore(workspace, &sync.Mutex{})
	mu := lockVal.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	targetRoot := filepath.Join(workspace, "skills")
	var errs []error
	for _, dirName := range []string{workspacelayout.DataDirName, workspacelayout.LegacyDataDirName} {
		srcRoot := filepath.Join(workspace, dirName, "skills")
		if workspacelayout.IsUserDataRoot(filepath.Dir(srcRoot)) {
			continue
		}
		entries, err := os.ReadDir(srcRoot)
		if err != nil {
			if !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("read legacy Skills %s: %w", srcRoot, err))
			}
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			srcSkill, dstSkill := filepath.Join(srcRoot, e.Name()), filepath.Join(targetRoot, e.Name())
			if info, err := os.Stat(filepath.Join(srcSkill, SkillFileName)); err != nil || !info.Mode().IsRegular() {
				continue
			}
			if _, err := os.Lstat(dstSkill); err == nil {
				continue
			} else if !os.IsNotExist(err) {
				errs = append(errs, err)
				continue
			}
			if err := publishMigratedBundle(srcSkill, targetRoot, dstSkill, e.Name()); err != nil {
				errs = append(errs, err)
				continue
			}
			slog.InfoContext(context.Background(), fmt.Sprintf("[skills] migrated legacy workspace Skill source=%s target=%s", srcSkill, dstSkill))
		}
	}
	return errors.Join(errs...)
}

func publishMigratedBundle(srcSkill, targetRoot, dstSkill, name string) error {
	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(targetRoot, ".migrate-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	staged := filepath.Join(stage, name)
	if err := copySkillDir(srcSkill, staged); err != nil {
		return err
	}
	if _, err := os.Stat(dstSkill); err == nil {
		return nil
	}
	if err := os.Rename(staged, dstSkill); err != nil {
		if _, statErr := os.Stat(dstSkill); statErr == nil {
			return nil
		}
		return err
	}
	if err := localfs.SyncDirectory(targetRoot); err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[skills] migrated Skill directory durability failed path=%s err=%v", targetRoot, err))
	}
	return nil
}

func copySkillDir(src, dst string) error {
	var total int64
	files := 0
	return filepath.WalkDir(src, func(fp string, e os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, fp)
		if err != nil {
			return err
		}
		cleaned := path.Clean(strings.ReplaceAll(filepath.ToSlash(rel), "\\", "/"))
		target := filepath.Clean(dst)
		if cleaned != "." {
			if path.IsAbs(cleaned) || !filepath.IsLocal(filepath.FromSlash(cleaned)) {
				return fmt.Errorf("Skill archive contains invalid path: %s", rel)
			}
			target = filepath.Join(target, filepath.FromSlash(cleaned))
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Skill contains symlink: %s", rel)
		}
		if e.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("Skill contains unsupported file: %s", rel)
		}
		if files++; files > maxInstallExtractedFiles {
			return errors.New("Skill contains too many files")
		}
		in, err := os.Open(fp)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
		if err != nil {
			return err
		}
		rem := maxInstallExtractedBytes - total
		n, copyErr := io.Copy(out, io.LimitReader(in, rem+1))
		if err := errors.Join(copyErr, out.Close()); err != nil {
			return err
		}
		total += n
		if n > rem || total > maxInstallExtractedBytes {
			return errors.New("Skill content is too large")
		}
		return nil
	})
}
