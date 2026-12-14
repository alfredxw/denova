package skills

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	urlpkg "net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"denova/internal/hostruntime"
	"denova/internal/localfs"
	"denova/internal/publicnet"
	workspacelayout "denova/internal/workspace"
)

const (
	maxSkillFileBytes        int64 = 512 * 1024
	maxInstallArchiveBytes   int64 = 32 * 1024 * 1024
	maxInstallExtractedBytes int64 = 128 * 1024 * 1024
	maxInstallExtractedFiles       = 4096
	remoteStateFile                = ".denova-source.json"
)

var (
	ErrRevisionConflict    = errors.New("skill was updated by another operation")
	installSkillContainers = strings.Fields(
		"skills skills/.curated skills/.experimental skills/.system " +
			".agents/skills .codex/skills .claude/skills .aider-desk/skills " +
			"data/skills agent/skills .continue/skills .cursor/skills " +
			".goose/skills .qwen/skills .roo/skills",
	)
	skillInstallHTTPClient     = newSkillInstallHTTPClient()
	workspaceSkillMigrateLocks sync.Map
)

type (
	MutationTarget struct {
		Directory Directory
		Name      string
	}
	InstallCandidate struct {
		ID            string `json:"id"`
		Name          string `json:"name,omitempty"`
		Description   string `json:"description,omitempty"`
		SourcePath    string `json:"source_path"`
		Conflict      bool   `json:"conflict"`
		InvalidReason string `json:"invalid_reason,omitempty"`
	}
	InstallPreview struct {
		Candidates []InstallCandidate `json:"candidates"`
	}
)

func WithMutationLeases(ctx context.Context, targets []MutationTarget, operation func() error) error {
	if slices.ContainsFunc(targets, func(t MutationTarget) bool { return !t.Directory.Writable }) {
		return errors.New("Skill target is read-only")
	}
	_, err := withSkillLeases(ctx, targets, func() (struct{}, error) { return struct{}{}, operation() })
	return err
}

func withLeasePaths[T any](ctx context.Context, paths []string, fn func() (T, error)) (res T, err error) {
	slices.Sort(paths)
	var releases []func() error
	releaseAll := func(base error) error {
		for i := len(releases) - 1; i >= 0; i-- {
			base = errors.Join(base, releases[i]())
		}
		return base
	}
	for _, lp := range slices.Compact(paths) {
		rel, lerr := localfs.AcquireLease(ctx, lp)
		if lerr != nil {
			return res, fmt.Errorf("acquire skill mutation lease: %w", releaseAll(lerr))
		}
		releases = append(releases, rel)
	}
	defer func() { err = releaseAll(err) }()
	return fn()
}

func withSkillLeases[T any](ctx context.Context, targets []MutationTarget, fn func() (T, error)) (res T, err error) {
	paths := make([]string, 0, len(targets))
	for _, t := range targets {
		if err = ValidateName(t.Name); err != nil {
			return res, err
		}
		paths = append(paths, filepath.Join(t.Directory.Path, ".denova-locks", "skill-mutations", t.Name+".lock"))
	}
	return withLeasePaths(ctx, paths, fn)
}

func withSkillScope[T any](ctx context.Context, dirs []Directory, scope Scope, name string, write bool, fn func(Directory) (T, error)) (res T, err error) {
	dir, dirErr := directoryForScope(dirs, scope)
	if err = errors.Join(ValidateName(name), dirErr); err != nil {
		return res, err
	}
	if !dir.Writable {
		if write {
			return res, fmt.Errorf("skill scope is read-only: %s", scope)
		}
		return fn(dir)
	}
	return withSkillLeases(ctx, []MutationTarget{{dir, name}}, func() (T, error) { return fn(dir) })
}

func withSkillRoot[T any](dir Directory, name string, fn func(*os.Root) (T, error)) (res T, err error) {
	if err = ValidateName(name); err != nil {
		return res, err
	}
	var root *os.Root
	if dir.Scope == ScopeShared {
		for _, rec := range loadRecords(context.Background(), []Directory{dir}, true) {
			if rec.skill.Name == name {
				root, err = os.OpenRoot(rec.skill.BaseDirectory)
				break
			}
		}
		if root == nil && err == nil {
			return res, fmt.Errorf("shared Skill not found: %s", name)
		}
	} else {
		scopeRoot, serr := os.OpenRoot(dir.Path)
		if serr != nil {
			return res, serr
		}
		root, err = scopeRoot.OpenRoot(name)
		_ = scopeRoot.Close()
		if err != nil {
			return res, fmt.Errorf("skill directory escapes its %s scope: %w", dir.Scope, err)
		}
		if _, _, err = checkRegularFile(root, SkillFileName, "", false); err != nil {
			root.Close()
			return res, err
		}
	}
	if err != nil {
		return res, err
	}
	defer root.Close()
	return fn(root)
}

func withSkillFile[T any](ctx context.Context, dirs []Directory, scope Scope, name, filePath string, write, allowEntry bool, fn func(Directory, string, *os.Root) (T, error)) (T, error) {
	return withSkillScope(ctx, dirs, scope, name, write, func(dir Directory) (res T, err error) {
		rel := path.Clean(strings.ReplaceAll(strings.TrimSpace(filePath), "\\", "/"))
		switch {
		case ctx.Err() != nil:
			return res, ctx.Err()
		case strings.EqualFold(rel, remoteStateFile):
			return res, errors.New("Skill source metadata is managed by the library")
		case rel == "." || rel == "/" || rel == "":
			return res, errors.New("skill file path is required")
		case path.IsAbs(rel) || !filepath.IsLocal(filepath.FromSlash(rel)):
			return res, fmt.Errorf("invalid skill file path: %s", filePath)
		case !allowEntry && rel == SkillFileName:
			return res, fmt.Errorf("use Document API for %s", SkillFileName)
		}
		return withSkillRoot(dir, name, func(root *os.Root) (T, error) { return fn(dir, rel, root) })
	})
}

func ReadDocument(ctx context.Context, dirs []Directory, scope Scope, name string) (Document, error) {
	return withSkillScope(ctx, dirs, scope, name, false, func(dir Directory) (Document, error) {
		return withSkillRoot(dir, name, func(root *os.Root) (Document, error) { return readDocumentFromRoot(ctx, dirs, dir, root) })
	})
}
func CreateDocumentWithMetadata(ctx context.Context, dirs []Directory, scope Scope, name string, m CreateMetadata) (Document, error) {
	return saveDocument(ctx, dirs, scope, name, defaultContentWithMetadata(name, m), "", false)
}
func CreateDocumentWithContent(ctx context.Context, dirs []Directory, scope Scope, name, content string) (Document, error) {
	return saveDocument(ctx, dirs, scope, name, content, "", false)
}
func SaveDocumentIfRevision(ctx context.Context, dirs []Directory, scope Scope, name, content, baseRev string) (Document, error) {
	return saveDocument(ctx, dirs, scope, name, content, baseRev, true)
}

func saveDocument(ctx context.Context, dirs []Directory, scope Scope, name, content, baseRev string, overwrite bool) (Document, error) {
	return withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (doc Document, err error) {
		if overwrite {
			if err = checkDirectoryRevision(ctx, dir, name, baseRev); err != nil {
				return doc, err
			}
		}
		if err = validateDocumentContent(ctx, dir, name, content); err != nil {
			return doc, err
		} else if err = os.MkdirAll(dir.Path, 0o755); err != nil {
			return doc, err
		}
		scopeRoot, err := os.OpenRoot(dir.Path)
		if err != nil {
			return doc, err
		}
		defer scopeRoot.Close()
		created := false
		defer func() {
			if created && err != nil {
				_ = scopeRoot.Remove(name)
			}
		}()
		if _, lerr := scopeRoot.Lstat(name); lerr == nil && !overwrite {
			return doc, fmt.Errorf("skill already exists: %s", name)
		} else if os.IsNotExist(lerr) {
			if err = scopeRoot.Mkdir(name, 0o755); err != nil {
				return doc, err
			}
			created = true
		} else if lerr != nil {
			return doc, lerr
		}
		skillRoot, err := scopeRoot.OpenRoot(name)
		if err != nil {
			return doc, fmt.Errorf("open skill %q in %s scope: %w", name, dir.Scope, err)
		}
		defer skillRoot.Close()
		if !created {
			if _, _, err = checkRegularFile(skillRoot, SkillFileName, "", false); err != nil {
				return doc, fmt.Errorf("open skill %q in %s scope: %w", name, dir.Scope, err)
			}
		}
		if err = atomicPublishSkillFile(skillRoot, SkillFileName, []byte(content), 0o644, false); err != nil {
			return doc, err
		}
		return readDocumentFromRoot(ctx, dirs, dir, skillRoot)
	})
}

func SaveDocumentAsIfRevision(ctx context.Context, dirs []Directory, srcScope Scope, srcName string, dstScope Scope, dstName, content, baseRev string) (Document, error) {
	srcName, dstName = strings.TrimSpace(srcName), strings.TrimSpace(dstName)
	dstScope, dstName = cmp.Or(dstScope, srcScope), cmp.Or(dstName, srcName)
	if srcScope == dstScope && srcName == dstName {
		return SaveDocumentIfRevision(ctx, dirs, srcScope, srcName, content, baseRev)
	}
	srcDir, e1 := directoryForScope(dirs, srcScope)
	dstDir, e2 := directoryForScope(dirs, dstScope)
	if err := errors.Join(ValidateName(srcName), ValidateName(dstName), e1, e2); err != nil {
		return Document{}, err
	}
	if !dstDir.Writable {
		return Document{}, fmt.Errorf("skill scope is read-only: %s", dstScope)
	}
	targets := []MutationTarget{{dstDir, dstName}}
	if srcDir.Writable {
		targets = append(targets, MutationTarget{srcDir, srcName})
	}
	return withSkillLeases(ctx, targets, func() (Document, error) {
		srcSkillDir, dstSkillDir := filepath.Join(srcDir.Path, srcName), filepath.Join(dstDir.Path, dstName)
		_, srcErr := os.Stat(filepath.Join(srcSkillDir, SkillFileName))
		_, dstErr := os.Stat(dstSkillDir)
		if err := errors.Join(
			checkDirectoryRevision(ctx, srcDir, srcName, baseRev), srcErr,
			requireNotExist(dstErr, fmt.Errorf("skill already exists in %s scope: %s", dstDir.Scope, dstName)),
			validateDocumentContent(ctx, dstDir, dstName, content),
		); err != nil {
			return Document{}, err
		}
		if err := stageAndPublishDir(srcSkillDir, dstDir.Path, dstName, ".save-*", func(staged string) error {
			return os.WriteFile(filepath.Join(staged, SkillFileName), []byte(content), 0o644)
		}, false); err != nil {
			return Document{}, err
		}
		if srcDir.Writable {
			if err := os.RemoveAll(srcSkillDir); err != nil {
				return Document{}, err
			}
		}
		return withSkillRoot(dstDir, dstName, func(root *os.Root) (Document, error) { return readDocumentFromRoot(ctx, dirs, dstDir, root) })
	})
}

func DeleteDocument(ctx context.Context, dirs []Directory, scope Scope, name string) error {
	_, err := withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (struct{}, error) {
		return struct{}{}, os.RemoveAll(filepath.Join(dir.Path, name))
	})
	return err
}

func DeleteDocumentIfRevision(ctx context.Context, dirs []Directory, scope Scope, name, baseRev string) (Document, error) {
	return withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (Document, error) {
		doc, err := withSkillRoot(dir, name, func(root *os.Root) (Document, error) { return readDocumentFromRoot(ctx, dirs, dir, root) })
		if err = cmp.Or(err, matchRevision(doc.Revision, baseRev, true)); err != nil {
			return Document{}, err
		}
		return doc, os.RemoveAll(filepath.Join(dir.Path, name))
	})
}

func ReadSkillFile(ctx context.Context, dirs []Directory, scope Scope, name, filePath string) (FileDocument, error) {
	return withSkillFile(ctx, dirs, scope, name, filePath, false, true, func(dir Directory, rel string, root *os.Root) (FileDocument, error) {
		return readFileDocument(ctx, dirs, dir, rel, root)
	})
}
func CreateSkillFile(ctx context.Context, dirs []Directory, scope Scope, name, filePath, content string) (FileDocument, error) {
	return mutateSkillFile(ctx, dirs, scope, name, filePath, content, "", true)
}
func SaveSkillFileIfRevision(ctx context.Context, dirs []Directory, scope Scope, name, filePath, content, baseRev string) (FileDocument, error) {
	return mutateSkillFile(ctx, dirs, scope, name, filePath, content, baseRev, false)
}

func mutateSkillFile(ctx context.Context, dirs []Directory, scope Scope, name, filePath, content, baseRev string, createOnly bool) (FileDocument, error) {
	return withSkillFile(ctx, dirs, scope, name, filePath, true, false, func(dir Directory, rel string, root *os.Root) (doc FileDocument, err error) {
		if int64(len(content)) > maxSkillFileBytes {
			return doc, fmt.Errorf("skill file is too large to save: %s", rel)
		}
		mode := os.FileMode(0o644)
		if createOnly {
			_, lerr := root.Lstat(filepath.FromSlash(rel))
			if err = requireNotExist(lerr, fmt.Errorf("skill file already exists: %s", rel)); err != nil {
				return doc, err
			}
			if parent := filepath.FromSlash(path.Dir(rel)); parent != "." {
				if err = root.MkdirAll(parent, 0o755); err != nil {
					return doc, err
				}
			}
		} else if info, _, cerr := checkRegularFile(root, rel, baseRev, false); cerr != nil {
			return doc, cerr
		} else {
			mode = info.Mode().Perm()
		}
		if err = atomicPublishSkillFile(root, rel, []byte(content), mode, createOnly); err != nil {
			return doc, err
		}
		return readFileDocument(ctx, dirs, dir, rel, root)
	})
}

func DeleteSkillFileIfRevision(ctx context.Context, dirs []Directory, scope Scope, name, filePath, baseRev string) (DeletedFile, error) {
	return withSkillFile(ctx, dirs, scope, name, filePath, true, false, func(dir Directory, rel string, root *os.Root) (out DeletedFile, err error) {
		_, rev, err := checkRegularFile(root, rel, baseRev, true)
		if err != nil {
			return out, err
		}
		if err = root.Remove(filepath.FromSlash(rel)); err != nil {
			return out, err
		}
		doc, err := readDocumentFromRoot(ctx, dirs, dir, root)
		return DeletedFile{doc.SkillSummary, rel, rev}, err
	})
}

func requireNotExist(statErr, existsErr error) error {
	if statErr == nil {
		return existsErr
	}
	if os.IsNotExist(statErr) {
		return nil
	}
	return statErr
}

func matchRevision(got, expected string, required bool) error {
	if expected = strings.TrimSpace(expected); (required && expected == "") || (expected != "" && got != expected) {
		return ErrRevisionConflict
	}
	return nil
}

func checkRegularFile(root *os.Root, rel, expected string, required bool) (os.FileInfo, string, error) {
	relOS := filepath.FromSlash(rel)
	info, err := root.Lstat(relOS)
	if err != nil {
		return nil, "", err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("skill path is not a regular file: %s", rel)
	}
	if !required && strings.TrimSpace(expected) == "" {
		return info, "", nil
	}
	data, err := root.ReadFile(relOS)
	if err != nil {
		return nil, "", err
	}
	rev := fmt.Sprintf("%x", sha256.Sum256(data))
	return info, rev, matchRevision(rev, expected, required)
}

func readFileDocument(ctx context.Context, dirs []Directory, dir Directory, rel string, root *os.Root) (FileDocument, error) {
	data, info, err := readUTF8SkillFile(root, rel, rel)
	if err != nil {
		return FileDocument{}, err
	}
	doc, err := readDocumentFromRoot(ctx, dirs, dir, root)
	return FileDocument{doc.SkillSummary, skillFileFromInfo(rel, info, dir.Writable), string(data), fmt.Sprintf("%x", sha256.Sum256(data))}, err
}

func readDocumentFromRoot(ctx context.Context, dirs []Directory, dir Directory, root *os.Root) (Document, error) {
	dir = configureDirectory(ctx, dir)
	data, err := root.ReadFile(SkillFileName)
	if err != nil {
		return Document{}, err
	}
	rec, err := parseRecord(ctx, dir, filepath.Join(root.Name(), SkillFileName), string(data))
	if err != nil {
		return Document{}, err
	}
	rec.summary.Active = recordKey(activeByName(loadRecords(ctx, dirs, false))[rec.skill.Name]) == recordKey(rec)
	rev, files, err := scanSkillRoot(ctx, root, dir.Writable, true)
	return Document{rec.summary, string(data), rev, files}, err
}

func readBounded(r io.Reader, knownSize, limit int64, tooLarge error) ([]byte, error) {
	if knownSize > limit {
		return nil, tooLarge
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, tooLarge
	}
	return data, err
}

func readUTF8SkillFile(root *os.Root, rel, display string) ([]byte, os.FileInfo, error) {
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("skill path is not a regular file: %s", display)
	}
	data, err := readBounded(f, info.Size(), maxSkillFileBytes, fmt.Errorf("skill file is too large to read: %s", display))
	if err == nil && !utf8.Valid(data) {
		return nil, nil, fmt.Errorf("skill file is not valid UTF-8 text: %s", display)
	}
	return data, info, err
}

func validateDocumentContent(ctx context.Context, dir Directory, name, content string) error {
	rec, err := parseRecord(ctx, dir, filepath.Join(dir.Path, name, SkillFileName), content)
	if err == nil && rec.skill.Name != name {
		return fmt.Errorf("frontmatter name %q must match skill directory %q", rec.skill.Name, name)
	}
	return err
}

func atomicPublishSkillFile(root *os.Root, rel string, data []byte, mode os.FileMode, createOnly bool) error {
	slashRel := filepath.ToSlash(rel)
	tempPath := filepath.FromSlash(path.Join(path.Dir(slashRel), fmt.Sprintf(".%s.denova-%s.tmp", path.Base(slashRel), cryptorand.Text()[:16])))
	f, err := root.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = root.Remove(tempPath)
		}
	}()
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if createOnly {
		return root.Link(tempPath, filepath.FromSlash(rel))
	}
	if err := root.Rename(tempPath, filepath.FromSlash(rel)); err != nil {
		return err
	}
	removeTemp = false
	return nil
}

func checkDirectoryRevision(ctx context.Context, dir Directory, name, expected string) error {
	if expected = strings.TrimSpace(expected); expected == "" {
		return nil
	}
	rev, err := withSkillRoot(dir, name, func(root *os.Root) (string, error) {
		r, _, err := scanSkillRoot(ctx, root, false, false)
		return r, err
	})
	return cmp.Or(err, matchRevision(rev, expected, true))
}

func scanSkillRoot(ctx context.Context, root *os.Root, writable, collectFiles bool) (string, []SkillFile, error) {
	h := sha256.New()
	writeU64 := func(v uint64) { var b [8]byte; binary.BigEndian.PutUint64(b[:], v); _, _ = h.Write(b[:]) }
	writeStr := func(s string) { writeU64(uint64(len(s))); _, _ = io.WriteString(h, s) }
	var files []SkillFile
	err := fs.WalkDir(root.FS(), ".", func(fp string, e fs.DirEntry, walkErr error) error {
		if err := errors.Join(walkErr, ctx.Err()); err != nil {
			return err
		}
		rel := path.Clean(filepath.ToSlash(fp))
		if rel == remoteStateFile {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		mode, relOS := info.Mode(), filepath.FromSlash(rel)
		writeStr(rel)
		writeStr(mode.String())
		if rel != "." {
			writeU64(uint64(info.Size()))
			writeU64(uint64(info.ModTime().UnixNano()))
		}
		if mode.IsRegular() {
			if collectFiles {
				files = append(files, skillFileFromInfo(rel, info, writable))
			}
			f, err := root.Open(relOS)
			if err != nil {
				return err
			}
			n, cerr := io.Copy(h, f)
			if err := errors.Join(cerr, f.Close()); err != nil {
				return err
			}
			if n != info.Size() {
				return fmt.Errorf("skill file changed while computing revision: %s", rel)
			}
		} else if mode&os.ModeSymlink != 0 {
			target, err := root.Readlink(relOS)
			if err != nil {
				return err
			}
			writeStr(target)
		}
		return nil
	})
	slices.SortFunc(files, func(a, b SkillFile) int { return cmp.Or(boolDesc(a.Entry, b.Entry), cmp.Compare(a.Path, b.Path)) })
	return fmt.Sprintf("%x", h.Sum(nil)), files, err
}

func skillFileFromInfo(rel string, info os.FileInfo, writable bool) SkillFile {
	return SkillFile{rel, info.Size(), rel == SkillFileName, writable && info.Size() <= maxSkillFileBytes, info.ModTime().UTC().Format(time.RFC3339)}
}

func PreviewDirectory(ctx context.Context, dirs []Directory, scope Scope, root string) (InstallPreview, error) {
	if err := ctx.Err(); err != nil {
		return InstallPreview{}, err
	}
	if root = normalizePath(root); root == "" {
		return InstallPreview{}, errors.New("skill source directory is required")
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return InstallPreview{}, cmp.Or(err, fmt.Errorf("skill source is not a directory: %s", root))
	}
	seen, counts := map[string]bool{}, map[string]int{}
	var cands []InstallCandidate
	visit := func(dir string) bool {
		entry := filepath.Join(dir, SkillFileName)
		if fi, err := os.Stat(entry); err != nil || fi.IsDir() {
			return false
		}
		if dir = filepath.Clean(dir); seen[dir] {
			return true
		}
		seen[dir] = true
		src := "."
		if rel, err := filepath.Rel(root, dir); err == nil {
			src = filepath.ToSlash(rel)
		}
		sum := sha256.Sum256([]byte(src))
		c := InstallCandidate{ID: fmt.Sprintf("%x", sum[:8]), SourcePath: src}
		if data, err := os.ReadFile(entry); err != nil {
			c.InvalidReason = err.Error()
		} else if rec, err := parseRecord(ctx, Directory{Scope: ScopeUser, Path: root}, entry, string(data)); err != nil {
			c.InvalidReason = err.Error()
		} else {
			c.Name, c.Description = rec.summary.Name, rec.summary.Description
			counts[c.Name]++
		}
		cands = append(cands, c)
		return true
	}
	var walk func(string, int) error
	walk = func(dir string, depth int) error {
		entries, err := os.ReadDir(dir)
		for _, e := range entries {
			if child := filepath.Join(dir, e.Name()); e.IsDir() && !visit(child) && depth < 2 {
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
		}
		return err
	}
	visit(root)
	for _, c := range installSkillContainers {
		cp := filepath.Join(root, filepath.FromSlash(c))
		if fi, err := os.Stat(cp); err == nil && fi.IsDir() {
			if err := walk(cp, 1); err != nil {
				return InstallPreview{}, err
			}
		}
	}
	targetDir, targetErr := directoryForScope(dirs, scope)
	for i := range cands {
		if cands[i].InvalidReason == "" && cands[i].Name != "" {
			_, err := os.Stat(filepath.Join(targetDir.Path, cands[i].Name))
			cands[i].Conflict = counts[cands[i].Name] > 1 || (scope != "" && targetErr == nil && err == nil)
		}
	}
	slices.SortFunc(cands, func(a, b InstallCandidate) int { return cmp.Compare(a.SourcePath, b.SourcePath) })
	return InstallPreview{Candidates: cands}, nil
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
	switch {
	case u == nil || u.Scheme != "https" || u.Hostname() == "":
		return errors.New("remote Skill archive URL must be an absolute https:// URL")
	case u.User != nil:
		return errors.New("remote Skill archive URL must not contain user credentials")
	}
	return nil
}

func DownloadRemoteArchive(ctx context.Context, archiveURL string) ([]byte, error) {
	u, err := urlpkg.Parse(strings.TrimSpace(archiveURL))
	if err := errors.Join(err, validateArchiveURL(u)); err != nil {
		return nil, err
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
	data, err := readBounded(resp.Body, resp.ContentLength, maxInstallArchiveBytes, fmt.Errorf("Remote Skill archive must be %dMB or smaller", maxInstallArchiveBytes/(1024*1024)))
	if err != nil {
		return nil, err
	}
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		return nil, errors.New("download Remote Skill archive failed: response is not a ZIP archive; use a GitHub repository/tree URL such as owner/repo, or an HTTPS URL that downloads a .zip file directly")
	}
	return data, nil
}

func migrateWorkspaceSkills(workspace string) error {
	if workspace = normalizePath(workspace); workspace == "" {
		return nil
	}
	muVal, _ := workspaceSkillMigrateLocks.LoadOrStore(workspace, &sync.Mutex{})
	mu := muVal.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	targetRoot := filepath.Join(workspace, "skills")
	var errs []error
	for _, dirName := range [2]string{workspacelayout.DataDirName, workspacelayout.LegacyDataDirName} {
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
			srcSkill, dstSkill := filepath.Join(srcRoot, e.Name()), filepath.Join(targetRoot, e.Name())
			if info, err := os.Stat(filepath.Join(srcSkill, SkillFileName)); !e.IsDir() || err != nil || !info.Mode().IsRegular() {
				continue
			}
			if _, err := os.Lstat(dstSkill); err == nil || !os.IsNotExist(err) {
				if err != nil {
					errs = append(errs, err)
				}
				continue
			}
			if err := stageAndPublishDir(srcSkill, targetRoot, e.Name(), ".migrate-*", nil, true); err != nil {
				errs = append(errs, err)
				continue
			}
			if err := localfs.SyncDirectory(targetRoot); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[skills] migrated Skill directory durability failed path=%s err=%v", targetRoot, err))
			}
			slog.InfoContext(context.Background(), fmt.Sprintf("[skills] migrated legacy workspace Skill source=%s target=%s", srcSkill, dstSkill))
		}
	}
	return errors.Join(errs...)
}

func stageAndPublishDir(srcSkillDir, dstParent, name, prefix string, afterCopy func(string) error, ignoreRaceExist bool) error {
	if err := os.MkdirAll(dstParent, 0o755); err != nil {
		return err
	}
	stageRoot, err := os.MkdirTemp(dstParent, prefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageRoot)
	staged, dstSkillDir := filepath.Join(stageRoot, name), filepath.Join(dstParent, name)
	if err := copySkillDir(srcSkillDir, staged); err != nil {
		return err
	}
	if afterCopy != nil {
		if err := afterCopy(staged); err != nil {
			return err
		}
	}
	if err := os.Rename(staged, dstSkillDir); err != nil {
		if _, statErr := os.Stat(dstSkillDir); !ignoreRaceExist || statErr != nil {
			return err
		}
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
		rel, e1 := filepath.Rel(src, fp)
		info, e2 := e.Info()
		if err := errors.Join(e1, e2); err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("Skill contains symlink: %s", rel)
		case e.IsDir():
			return os.MkdirAll(target, 0o755)
		case !info.Mode().IsRegular():
			return fmt.Errorf("Skill contains unsupported file: %s", rel)
		case files+1 > maxInstallExtractedFiles:
			return errors.New("Skill contains too many files")
		}
		files++
		in, err := os.Open(fp)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, cmp.Or(info.Mode().Perm(), os.FileMode(0o644)))
		if err != nil {
			return errors.Join(err, in.Close())
		}
		rem := maxInstallExtractedBytes - total
		n, copyErr := io.Copy(out, io.LimitReader(in, rem+1))
		if err := errors.Join(copyErr, out.Close(), in.Close()); err != nil {
			return err
		}
		if total += n; n > rem || total > maxInstallExtractedBytes {
			return errors.New("Skill content is too large")
		}
		return nil
	})
}
