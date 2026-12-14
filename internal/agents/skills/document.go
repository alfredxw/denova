package skills

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"denova/internal/localfs"
)

const maxSkillFileBytes int64 = 512 * 1024

var ErrRevisionConflict = errors.New("skill was updated by another operation")

type MutationTarget struct {
	Directory Directory
	Name      string
}

func WithMutationLeases(ctx context.Context, targets []MutationTarget, operation func() error) error {
	for _, t := range targets {
		if !t.Directory.Writable {
			return errors.New("Skill target is read-only")
		}
	}
	_, err := withSkillLeases(ctx, targets, func() (struct{}, error) { return struct{}{}, operation() })
	return err
}

func withSkillLeases[T any](ctx context.Context, targets []MutationTarget, op func() (T, error)) (res T, err error) {
	paths, seen := make([]string, 0, len(targets)), map[string]bool{}
	for _, t := range targets {
		if err := ValidateName(t.Name); err != nil {
			return res, err
		}
		if lp := filepath.Join(t.Directory.Path, ".denova-locks", "skill-mutations", t.Name+".lock"); !seen[lp] {
			seen[lp], paths = true, append(paths, lp)
		}
	}
	sort.Strings(paths)
	var releases []func() error
	releaseAll := func(base error) error {
		for i := len(releases) - 1; i >= 0; i-- {
			base = errors.Join(base, releases[i]())
		}
		return base
	}
	for _, lp := range paths {
		rel, aerr := localfs.AcquireLease(ctx, lp)
		if aerr != nil {
			return res, fmt.Errorf("acquire skill mutation lease: %w", releaseAll(aerr))
		}
		releases = append(releases, rel)
	}
	defer func() { err = releaseAll(err) }()
	return op()
}

func withSkillScope[T any](ctx context.Context, dirs []Directory, scope Scope, name string, write bool, fn func(Directory) (T, error)) (T, error) {
	var zero T
	if err := ValidateName(name); err != nil {
		return zero, err
	}
	dir, err := directoryForScope(dirs, scope)
	if err == nil && write && !dir.Writable {
		err = fmt.Errorf("skill scope is read-only: %s", scope)
	}
	if err != nil {
		return zero, err
	}
	if dir.Writable {
		return withSkillLeases(ctx, []MutationTarget{{dir, name}}, func() (T, error) { return fn(dir) })
	}
	return fn(dir)
}

func ReadDocument(ctx context.Context, dirs []Directory, scope Scope, name string) (Document, error) {
	return withSkillScope(ctx, dirs, scope, name, false, func(dir Directory) (Document, error) { return readDocumentLocked(ctx, dirs, dir, name) })
}
func CreateDocumentWithMetadata(ctx context.Context, dirs []Directory, scope Scope, name string, m CreateMetadata) (Document, error) {
	return CreateDocumentWithContent(ctx, dirs, scope, name, DefaultContentWithMetadata(name, m))
}
func CreateDocumentWithContent(ctx context.Context, dirs []Directory, scope Scope, name, content string) (Document, error) {
	return withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (Document, error) {
		return writeDocumentLocked(ctx, dirs, dir, name, content, false)
	})
}
func SaveDocument(ctx context.Context, dirs []Directory, scope Scope, name, content string) (Document, error) {
	return SaveDocumentIfRevision(ctx, dirs, scope, name, content, "")
}
func SaveDocumentIfRevision(ctx context.Context, dirs []Directory, scope Scope, name, content, baseRev string) (Document, error) {
	return withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (Document, error) {
		if err := checkDirectoryRevision(ctx, dir, name, baseRev); err != nil {
			return Document{}, err
		}
		return writeDocumentLocked(ctx, dirs, dir, name, content, true)
	})
}
func SaveDocumentAs(ctx context.Context, dirs []Directory, srcScope Scope, srcName string, dstScope Scope, dstName, content string) (Document, error) {
	return SaveDocumentAsIfRevision(ctx, dirs, srcScope, srcName, dstScope, dstName, content, "")
}

func SaveDocumentAsIfRevision(ctx context.Context, dirs []Directory, srcScope Scope, srcName string, dstScope Scope, dstName, content, baseRev string) (Document, error) {
	srcName, dstName = strings.TrimSpace(srcName), strings.TrimSpace(dstName)
	if dstScope == "" {
		dstScope = srcScope
	}
	if dstName == "" {
		dstName = srcName
	}
	if srcScope == dstScope && srcName == dstName {
		return SaveDocumentIfRevision(ctx, dirs, srcScope, srcName, content, baseRev)
	}
	if err := errors.Join(ValidateName(srcName), ValidateName(dstName)); err != nil {
		return Document{}, err
	}
	srcDir, err := directoryForScope(dirs, srcScope)
	if err != nil {
		return Document{}, err
	}
	dstDir, err := directoryForScope(dirs, dstScope)
	if err != nil || !dstDir.Writable {
		if err == nil {
			err = fmt.Errorf("skill scope is read-only: %s", dstScope)
		}
		return Document{}, err
	}
	targets := []MutationTarget{{dstDir, dstName}}
	if srcDir.Writable {
		targets = append(targets, MutationTarget{srcDir, srcName})
	}
	return withSkillLeases(ctx, targets, func() (Document, error) {
		if err := checkDirectoryRevision(ctx, srcDir, srcName, baseRev); err != nil {
			return Document{}, err
		}
		srcSkillDir, dstSkillDir := filepath.Join(srcDir.Path, srcName), filepath.Join(dstDir.Path, dstName)
		if _, err := os.Stat(filepath.Join(srcSkillDir, SkillFileName)); err != nil {
			return Document{}, err
		}
		if _, err := os.Stat(dstSkillDir); err == nil {
			return Document{}, fmt.Errorf("skill already exists in %s scope: %s", dstDir.Scope, dstName)
		} else if !os.IsNotExist(err) {
			return Document{}, err
		}
		if err := validateDocumentContent(ctx, dstDir, dstName, content); err != nil {
			return Document{}, err
		}
		if err := stageAndPublishDir(srcSkillDir, dstDir.Path, dstSkillDir, dstName, ".save-*", func(staged string) error {
			return os.WriteFile(filepath.Join(staged, SkillFileName), []byte(content), 0o644)
		}, false); err != nil {
			return Document{}, err
		}
		if srcDir.Writable {
			if err := os.RemoveAll(srcSkillDir); err != nil {
				return Document{}, err
			}
		}
		return readDocumentLocked(ctx, dirs, dstDir, dstName)
	})
}

func stageAndPublishDir(srcSkillDir, dstParent, dstSkillDir, name, prefix string, afterCopy func(string) error, ignoreRaceExist bool) error {
	if err := os.MkdirAll(dstParent, 0o755); err != nil {
		return err
	}
	stageRoot, err := os.MkdirTemp(dstParent, prefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageRoot)
	staged := filepath.Join(stageRoot, name)
	if err := copySkillDir(srcSkillDir, staged); err != nil {
		return err
	}
	if afterCopy != nil {
		if err := afterCopy(staged); err != nil {
			return err
		}
	}
	if ignoreRaceExist {
		if _, err := os.Stat(dstSkillDir); err == nil {
			return nil
		}
	}
	if err := os.Rename(staged, dstSkillDir); err != nil {
		if ignoreRaceExist {
			if _, statErr := os.Stat(dstSkillDir); statErr == nil {
				return nil
			}
		}
		return err
	}
	return nil
}

func DeleteDocument(ctx context.Context, dirs []Directory, scope Scope, name string) error {
	_, err := withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (struct{}, error) { return struct{}{}, os.RemoveAll(filepath.Join(dir.Path, name)) })
	return err
}

func DeleteDocumentIfRevision(ctx context.Context, dirs []Directory, scope Scope, name, baseRev string) (Document, error) {
	return withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (Document, error) {
		doc, err := readDocumentLocked(ctx, dirs, dir, name)
		if err != nil {
			return Document{}, err
		}
		if strings.TrimSpace(baseRev) == "" || doc.Revision != strings.TrimSpace(baseRev) {
			return Document{}, ErrRevisionConflict
		}
		return doc, os.RemoveAll(filepath.Join(dir.Path, name))
	})
}

func ReadSkillFile(ctx context.Context, dirs []Directory, scope Scope, name, filePath string) (FileDocument, error) {
	return withSkillScope(ctx, dirs, scope, name, false, func(dir Directory) (FileDocument, error) { return readSkillFileLocked(ctx, dirs, dir, name, filePath) })
}
func SaveSkillFile(ctx context.Context, dirs []Directory, scope Scope, name, filePath, content string) (FileDocument, error) {
	return mutateSkillFile(ctx, dirs, scope, name, filePath, content, "", false)
}
func CreateSkillFile(ctx context.Context, dirs []Directory, scope Scope, name, filePath, content string) (FileDocument, error) {
	return mutateSkillFile(ctx, dirs, scope, name, filePath, content, "", true)
}
func SaveSkillFileIfRevision(ctx context.Context, dirs []Directory, scope Scope, name, filePath, content, baseRev string) (FileDocument, error) {
	return mutateSkillFile(ctx, dirs, scope, name, filePath, content, baseRev, false)
}

func mutateSkillFile(ctx context.Context, dirs []Directory, scope Scope, name, filePath, content, baseRev string, createOnly bool) (FileDocument, error) {
	return withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (FileDocument, error) {
		rel, root, err := openSupportingTarget(ctx, dir, name, filePath)
		if err != nil {
			return FileDocument{}, err
		}
		defer root.Close()
		if int64(len(content)) > maxSkillFileBytes {
			return FileDocument{}, fmt.Errorf("skill file is too large to save: %s", rel)
		}
		mode := os.FileMode(0o644)
		if createOnly {
			if _, err := root.Lstat(filepath.FromSlash(rel)); err == nil {
				return FileDocument{}, fmt.Errorf("skill file already exists: %s", rel)
			} else if !os.IsNotExist(err) {
				return FileDocument{}, err
			}
			if parent := filepath.FromSlash(path.Dir(rel)); parent != "." {
				if err := root.MkdirAll(parent, 0o755); err != nil {
					return FileDocument{}, err
				}
			}
		} else {
			info, err := regularRootFile(root, rel)
			if err != nil {
				return FileDocument{}, err
			}
			mode = info.Mode().Perm()
			if baseRev != "" {
				if _, err := checkFileRevision(root, rel, baseRev, false); err != nil {
					return FileDocument{}, err
				}
			}
		}
		if err := atomicPublishSkillFile(root, rel, []byte(content), mode, createOnly); err != nil {
			return FileDocument{}, err
		}
		return readSkillFileLocked(ctx, dirs, dir, name, rel)
	})
}

func DeleteSkillFileIfRevision(ctx context.Context, dirs []Directory, scope Scope, name, filePath, baseRev string) (DeletedFile, error) {
	return withSkillScope(ctx, dirs, scope, name, true, func(dir Directory) (DeletedFile, error) {
		rel, root, err := openSupportingTarget(ctx, dir, name, filePath)
		if err != nil {
			return DeletedFile{}, err
		}
		defer root.Close()
		if _, err := regularRootFile(root, rel); err != nil {
			return DeletedFile{}, err
		}
		rev, err := checkFileRevision(root, rel, baseRev, true)
		if err != nil {
			return DeletedFile{}, err
		}
		if err := root.Remove(filepath.FromSlash(rel)); err != nil {
			return DeletedFile{}, err
		}
		doc, err := readDocumentLocked(ctx, dirs, dir, name)
		return DeletedFile{doc.SkillSummary, rel, rev}, err
	})
}

func checkFileRevision(root *os.Root, rel, expected string, required bool) (string, error) {
	data, err := root.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return "", err
	}
	rev, expected := fmt.Sprintf("%x", sha256.Sum256(data)), strings.TrimSpace(expected)
	if (required && expected == "") || (expected != "" && rev != expected) {
		return "", ErrRevisionConflict
	}
	return rev, nil
}

func openSupportingTarget(ctx context.Context, dir Directory, name, filePath string) (string, *os.Root, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	rel, err := safeSkillFilePath(filePath)
	if err != nil {
		return "", nil, err
	}
	if rel == SkillFileName {
		return "", nil, fmt.Errorf("use Document API for %s", SkillFileName)
	}
	root, err := openScopedSkillRoot(dir, name)
	return rel, root, err
}

func regularRootFile(root *os.Root, rel string) (os.FileInfo, error) {
	info, err := root.Lstat(filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("skill path is not a regular file: %s", rel)
	}
	return info, nil
}

func readDocumentLocked(ctx context.Context, dirs []Directory, dir Directory, name string) (Document, error) {
	dir, dirs = configureDirectory(ctx, dir), dedupeDirectories(dirs)
	root, err := openScopedSkillRoot(dir, name)
	if err != nil {
		return Document{}, err
	}
	defer root.Close()
	data, err := root.ReadFile(SkillFileName)
	if err != nil {
		return Document{}, err
	}
	rec, err := parseRecord(ctx, dir, filepath.Join(root.Name(), SkillFileName), string(data))
	if err != nil {
		return Document{}, err
	}
	rec.summary.Active = activeRecordKeys(loadRecords(ctx, dirs))[recordKey(rec)]
	var files []SkillFile
	if err := fs.WalkDir(root.FS(), ".", func(fp string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil || ctx.Err() != nil {
			return errors.Join(walkErr, ctx.Err())
		}
		if e.IsDir() {
			return nil
		}
		if info, err := e.Info(); err != nil || !info.Mode().IsRegular() {
			return err
		} else if rel := path.Clean(filepath.ToSlash(fp)); rel != remoteStateFile {
			files = append(files, skillFileFromInfo(rel, info, dir.Writable))
		}
		return nil
	}); err != nil {
		return Document{}, err
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Entry != files[j].Entry {
			return files[i].Entry
		}
		return files[i].Path < files[j].Path
	})
	rev, err := skillDirectoryRevision(ctx, root)
	return Document{rec.summary, string(data), rev, files}, err
}

func readSkillFileLocked(ctx context.Context, dirs []Directory, dir Directory, name, filePath string) (FileDocument, error) {
	if err := ctx.Err(); err != nil {
		return FileDocument{}, err
	}
	rel, err := safeSkillFilePath(filePath)
	if err != nil {
		return FileDocument{}, err
	}
	root, err := openScopedSkillRoot(dir, name)
	if err != nil {
		return FileDocument{}, err
	}
	defer root.Close()
	data, info, err := readUTF8SkillFile(root, rel, rel)
	if err != nil {
		return FileDocument{}, err
	}
	doc, err := readDocumentLocked(ctx, dirs, dir, name)
	return FileDocument{doc.SkillSummary, skillFileFromInfo(rel, info, dir.Writable), string(data), fmt.Sprintf("%x", sha256.Sum256(data))}, err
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
	if info.Size() > maxSkillFileBytes {
		return nil, nil, fmt.Errorf("skill file is too large to read: %s", display)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSkillFileBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > maxSkillFileBytes {
		return nil, nil, fmt.Errorf("skill file is too large to read: %s", display)
	}
	if !utf8.Valid(data) {
		return nil, nil, fmt.Errorf("skill file is not valid UTF-8 text: %s", display)
	}
	return data, info, nil
}

func validateDocumentContent(ctx context.Context, dir Directory, name, content string) error {
	rec, err := parseRecord(ctx, dir, filepath.Join(dir.Path, name, SkillFileName), content)
	if err != nil {
		return err
	}
	if rec.skill.Name != name {
		return fmt.Errorf("frontmatter name %q must match skill directory %q", rec.skill.Name, name)
	}
	return nil
}

func writeDocumentLocked(ctx context.Context, dirs []Directory, dir Directory, name, content string, overwrite bool) (Document, error) {
	if err := validateDocumentContent(ctx, dir, name, content); err != nil {
		return Document{}, err
	}
	if err := os.MkdirAll(dir.Path, 0o755); err != nil {
		return Document{}, err
	}
	scopeRoot, err := os.OpenRoot(dir.Path)
	if err != nil {
		return Document{}, err
	}
	defer scopeRoot.Close()
	created := false
	if _, err := scopeRoot.Lstat(name); err == nil {
		if !overwrite {
			return Document{}, fmt.Errorf("skill already exists: %s", name)
		}
	} else if os.IsNotExist(err) {
		if err := scopeRoot.Mkdir(name, 0o755); err != nil {
			return Document{}, err
		}
		created = true
	} else {
		return Document{}, err
	}
	cleanup := func(err error) (Document, error) {
		if created {
			_ = scopeRoot.Remove(name)
		}
		return Document{}, err
	}
	var skillRoot *os.Root
	if created {
		skillRoot, err = scopeRoot.OpenRoot(name)
	} else {
		skillRoot, err = openScopedSkillRoot(dir, name)
	}
	if err != nil {
		return cleanup(fmt.Errorf("open skill %q in %s scope: %w", name, dir.Scope, err))
	}
	defer skillRoot.Close()
	if err := atomicPublishSkillFile(skillRoot, SkillFileName, []byte(content), 0o644, false); err != nil {
		return cleanup(err)
	}
	return readDocumentLocked(ctx, dirs, dir, name)
}

func atomicPublishSkillFile(root *os.Root, rel string, data []byte, mode os.FileMode, createOnly bool) error {
	var rnd [8]byte
	if _, err := cryptorand.Read(rnd[:]); err != nil {
		return err
	}
	slashRel := filepath.ToSlash(rel)
	tempPath := filepath.FromSlash(path.Join(path.Dir(slashRel), fmt.Sprintf(".%s.denova-%x.tmp", path.Base(slashRel), rnd[:])))
	f, err := root.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	removeTemp := true
	defer func() {
		_ = f.Close()
		if removeTemp {
			_ = root.Remove(tempPath)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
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
	root, err := openScopedSkillRoot(dir, name)
	if err != nil {
		return err
	}
	defer root.Close()
	if rev, err := skillDirectoryRevision(ctx, root); err != nil {
		return err
	} else if rev != expected {
		return ErrRevisionConflict
	}
	return nil
}

func skillDirectoryRevision(ctx context.Context, root *os.Root) (string, error) {
	h := sha256.New()
	writeU64 := func(v uint64) { var b [8]byte; binary.BigEndian.PutUint64(b[:], v); _, _ = h.Write(b[:]) }
	writeStr := func(s string) { writeU64(uint64(len(s))); _, _ = io.WriteString(h, s) }
	err := fs.WalkDir(root.FS(), ".", func(fp string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil || ctx.Err() != nil {
			return errors.Join(walkErr, ctx.Err())
		}
		rel := path.Clean(filepath.ToSlash(fp))
		if rel == remoteStateFile {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		writeStr(rel)
		writeStr(info.Mode().String())
		if rel != "." {
			writeU64(uint64(info.Size()))
			writeU64(uint64(info.ModTime().UnixNano()))
		}
		if info.Mode().IsRegular() {
			f, err := root.Open(filepath.FromSlash(rel))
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
		} else if info.Mode()&os.ModeSymlink != 0 {
			target, err := root.Readlink(filepath.FromSlash(rel))
			if err != nil {
				return err
			}
			writeStr(target)
		}
		return nil
	})
	return fmt.Sprintf("%x", h.Sum(nil)), err
}

func skillDirectory(dirs []Directory, scope Scope, name string) (string, Directory, error) {
	if err := ValidateName(name); err != nil {
		return "", Directory{}, err
	}
	dir, err := directoryForScope(dirs, scope)
	if err != nil {
		return "", Directory{}, err
	}
	if scope == ScopeShared {
		for _, rec := range loadRecords(context.Background(), []Directory{dir}) {
			if rec.skill.Name == name {
				return rec.skill.BaseDirectory, dir, nil
			}
		}
		return "", dir, fmt.Errorf("shared Skill not found: %s", name)
	}
	skillDir := filepath.Join(dir.Path, name)
	if _, err := os.Stat(filepath.Join(skillDir, SkillFileName)); err != nil {
		return "", Directory{}, err
	}
	return skillDir, dir, nil
}

func openScopedSkillRoot(dir Directory, name string) (*os.Root, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	if dir.Scope == ScopeShared {
		resolved, _, err := skillDirectory([]Directory{dir}, dir.Scope, name)
		if err != nil {
			return nil, err
		}
		return os.OpenRoot(resolved)
	}
	scopeRoot, err := os.OpenRoot(dir.Path)
	if err != nil {
		return nil, err
	}
	defer scopeRoot.Close()
	skillRoot, err := scopeRoot.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("skill directory escapes its %s scope: %w", dir.Scope, err)
	}
	if _, err := regularRootFile(skillRoot, SkillFileName); err != nil {
		skillRoot.Close()
		return nil, err
	}
	return skillRoot, nil
}

func safeSkillFilePath(filePath string) (string, error) {
	cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(filePath), "\\", "/"))
	if strings.EqualFold(cleaned, remoteStateFile) {
		return "", errors.New("Skill source metadata is managed by the library")
	}
	if cleaned == "." || cleaned == "/" || cleaned == "" {
		return "", errors.New("skill file path is required")
	}
	if path.IsAbs(cleaned) || !filepath.IsLocal(filepath.FromSlash(cleaned)) {
		return "", fmt.Errorf("invalid skill file path: %s", filePath)
	}
	return cleaned, nil
}

func skillFileFromInfo(rel string, info os.FileInfo, writable bool) SkillFile {
	return SkillFile{rel, info.Size(), rel == SkillFileName, writable && info.Size() <= maxSkillFileBytes, info.ModTime().UTC().Format(time.RFC3339)}
}
