// Package style owns narrative-style identity and the user-managed reference
// library. Prompt content remains with the interactive Teller library.
package style

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"denova/internal/revisionfile"
)

const (
	DefaultID          = "rhythm"
	DirName            = "styles"
	DisplayDir         = ".denova/styles"
	MaxContentBytes    = 160 * 1024
	MaxDescriptionSize = 240
)

// ErrReferenceRevisionConflict reports that a style reference file changed on
// disk after it was loaded into the editor.
var ErrReferenceRevisionConflict = errors.New("文风参考文件已被其他来源更新，请重新加载后再保存")

type Library struct {
	novaDir string
}

type Reference struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
	DisplayPath string `json:"display_path"`
	Size        int64  `json:"size,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	Missing     bool   `json:"missing,omitempty"`
	Error       string `json:"error,omitempty"`
}

type WriteRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Filename    string `json:"filename,omitempty"`
	Content     string `json:"content"`
}

type FileDocument struct {
	Reference Reference `json:"reference"`
	Content   string    `json:"content"`
	Revision  string    `json:"revision"`
}

type UpdateRequest struct {
	Path         string `json:"path"`
	Content      string `json:"content"`
	BaseRevision string `json:"base_revision"`
}

func NewLibrary(novaDir string) *Library {
	return &Library{novaDir: strings.TrimSpace(novaDir)}
}

func (l *Library) hasDir() bool { return l != nil && l.novaDir != "" }
func (l *Library) dir() string  { return filepath.Join(l.novaDir, DirName) }

func (l *Library) AbsPath(path string) string {
	stored := NormalizeStoragePath(path)
	if stored == "" || l == nil {
		return ""
	}
	return filepath.Join(l.dir(), filepath.Base(stored))
}

func (l *Library) List() ([]Reference, error) {
	if !l.hasDir() {
		return nil, fmt.Errorf("nova_dir 不可用，无法读取文风参考")
	}
	if err := os.MkdirAll(l.dir(), 0o755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(l.dir())
	if err != nil {
		return nil, err
	}
	refs := make([]Reference, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && isStyleFile(entry.Name()) {
			refs = append(refs, l.referenceOrMissing(entry.Name(), filepath.Join(l.dir(), entry.Name()), StoragePath(entry.Name())))
		}
	}
	slices.SortFunc(refs, func(a, b Reference) int { return cmp.Compare(a.DisplayPath, b.DisplayPath) })
	return refs, nil
}

func (l *Library) Resolve(paths []string) []Reference {
	if !l.hasDir() {
		return nil
	}
	refs, seen := make([]Reference, 0, len(paths)), make(map[string]bool, len(paths))
	for _, path := range paths {
		if stored := NormalizeStoragePath(path); stored != "" && !seen[stored] {
			seen[stored] = true
			refs = append(refs, l.referenceOrMissing(filepath.Base(stored), l.AbsPath(stored), stored))
		}
	}
	return refs
}

func (l *Library) referenceOrMissing(filename, abs, displayPath string) Reference {
	ref, _, err := l.readReferenceSnapshot(abs)
	if err != nil {
		return Reference{
			Name: strings.TrimSuffix(filename, filepath.Ext(filename)), Path: abs,
			DisplayPath: displayPath, Missing: true, Error: err.Error(),
		}
	}
	return ref
}

func (l *Library) resolvePath(path, action string) (stored, abs string, err error) {
	if !l.hasDir() {
		return "", "", fmt.Errorf("nova_dir 不可用，无法%s文风参考", action)
	}
	if stored = NormalizeStoragePath(path); stored == "" {
		return "", "", fmt.Errorf("文风参考路径不能为空")
	}
	return stored, l.AbsPath(stored), nil
}

func (l *Library) Write(req WriteRequest) (Reference, error) { return l.write(req, "") }

// Create writes a new style reference and fails if the normalized target
// already exists. Write retains the UI's intentional replace semantics.
func (l *Library) Create(req WriteRequest) (Reference, error) {
	return l.write(req, revisionfile.MissingRevision)
}

func (l *Library) write(req WriteRequest, expected string) (Reference, error) {
	if !l.hasDir() {
		return Reference{}, fmt.Errorf("nova_dir 不可用，无法写入文风参考")
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		return Reference{}, fmt.Errorf("文风参考内容不能为空")
	}
	if utf8.RuneCountInString(oneLine(req.Description)) > MaxDescriptionSize {
		return Reference{}, fmt.Errorf("description 超过 %d 个字符 / exceeds %d characters", MaxDescriptionSize, MaxDescriptionSize)
	}
	if content = ensureReferenceHeader(content, req.Name, req.Description); len(content) > MaxContentBytes {
		return Reference{}, fmt.Errorf("content 超过 %d 字节 / exceeds %d bytes", MaxContentBytes, MaxContentBytes)
	}
	if err := os.MkdirAll(l.dir(), 0o755); err != nil {
		return Reference{}, err
	}
	path := filepath.Join(l.dir(), filenameForWrite(req.Filename, req.Name))
	if _, err := revisionfile.ReplaceIfRevision(context.Background(), path, expected, []byte(strings.TrimSuffix(content, "\n")+"\n"), revisionfile.Options{FileMode: 0o644, DirectoryMode: 0o755}); err != nil {
		return Reference{}, err
	}
	ref, _, err := l.readReferenceSnapshot(path)
	if err != nil {
		return Reference{}, err
	}
	if name := strings.TrimSpace(req.Name); name != "" {
		ref.Name = name
	}
	if desc := strings.TrimSpace(req.Description); desc != "" {
		ref.Description = truncateRunes(desc, MaxDescriptionSize)
	}
	return ref, nil
}

func (l *Library) Read(path string) (FileDocument, error) {
	_, abs, err := l.resolvePath(path, "读取")
	if err != nil {
		return FileDocument{}, err
	}
	ref, snapshot, err := l.readReferenceSnapshot(abs)
	if err != nil {
		return FileDocument{}, err
	}
	ref.Size = int64(len(snapshot.Content))
	return FileDocument{Reference: ref, Content: string(snapshot.Content), Revision: snapshot.Revision}, nil
}

func (l *Library) Update(req UpdateRequest) (FileDocument, error) {
	stored, abs, err := l.resolvePath(req.Path, "写入")
	if err != nil {
		return FileDocument{}, err
	}
	if strings.TrimSpace(req.Content) == "" {
		return FileDocument{}, fmt.Errorf("文风参考内容不能为空")
	}
	if len(req.Content) > MaxContentBytes {
		return FileDocument{}, fmt.Errorf("content 超过 %d 字节 / exceeds %d bytes", MaxContentBytes, MaxContentBytes)
	}
	_, err = revisionfile.Mutate(context.Background(), abs, revisionfile.Options{}, func(current revisionfile.Snapshot) ([]byte, error) {
		if !current.Exists {
			return nil, os.ErrNotExist
		}
		if req.BaseRevision != "" && req.BaseRevision != current.Revision {
			return nil, ErrReferenceRevisionConflict
		}
		return []byte(strings.TrimSuffix(req.Content, "\n") + "\n"), nil
	})
	if err != nil {
		return FileDocument{}, err
	}
	return l.Read(stored)
}

func (l *Library) Delete(path string) error {
	_, abs, err := l.resolvePath(path, "删除")
	if err != nil {
		return err
	}
	return revisionfile.WithFiles(context.Background(), []string{abs}, func(files *revisionfile.LockedFiles) error {
		return files.Replace(abs, nil, false)
	})
}

func (l *Library) readReferenceSnapshot(path string) (Reference, revisionfile.Snapshot, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Reference{}, revisionfile.Snapshot{}, err
	}
	snapshot, err := revisionfile.Read(context.Background(), path)
	if err != nil {
		return Reference{}, revisionfile.Snapshot{}, err
	}
	if !snapshot.Exists {
		return Reference{}, revisionfile.Snapshot{}, os.ErrNotExist
	}
	base := filepath.Base(path)
	name, desc := summarizeMarkdown(base, string(snapshot.Content))
	return Reference{
		Name: name, Description: desc, Path: path, DisplayPath: StoragePath(base),
		Size: info.Size(), UpdatedAt: info.ModTime().UTC().Format(time.RFC3339Nano),
	}, snapshot, nil
}

func NormalizeStoragePath(path string) string {
	if path = strings.TrimSpace(filepath.ToSlash(path)); path == "" {
		return ""
	}
	return StoragePath(filepath.Base(path))
}

func StoragePath(filename string) string {
	filename = sanitizeFilename(filepath.Base(strings.TrimSpace(filename)))
	if filename == "" {
		return ""
	}
	if !isStyleFile(filename) {
		filename += ".md"
	}
	return filepath.ToSlash(filepath.Join(DisplayDir, filename))
}

func isStyleFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	return ext == ".md" || ext == ".markdown" || ext == ".txt"
}

func filenameForWrite(filename, name string) string {
	filename = cmp.Or(sanitizeFilename(filepath.Base(strings.TrimSpace(filename))), slugFilename(name))
	if filename == "" {
		filename = fmt.Sprintf("style-%d.md", time.Now().UnixNano())
	}
	if ext := filepath.Ext(filename); strings.ToLower(ext) != ".md" {
		if isStyleFile(filename) {
			filename = strings.TrimSuffix(filename, ext)
		}
		filename += ".md"
	}
	return filename
}

func sanitizeFilename(filename string) string {
	filename = strings.Trim(filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/")), ". ")
	if filename == "" || filename == "." || filename == ".." {
		return ""
	}
	var out strings.Builder
	for _, r := range filename {
		switch {
		case unicode.IsLetter(r), unicode.IsNumber(r), r == '.', r == '-', r == '_':
			out.WriteRune(r)
		case unicode.IsSpace(r):
			out.WriteByte('-')
		}
	}
	return strings.Trim(out.String(), ".- _")
}

func slugFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	var out strings.Builder
	lastDash := false
	for _, r := range name {
		switch {
		case unicode.IsLetter(r), unicode.IsNumber(r):
			out.WriteRune(r)
			lastDash = false
		case unicode.IsSpace(r), r == '-', r == '_':
			if !lastDash && out.Len() > 0 {
				out.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(out.String(), "-") + ".md"
}

func summarizeMarkdown(filename, content string) (string, string) {
	defaultName := strings.TrimSuffix(filename, filepath.Ext(filename))
	name, desc, inFence := defaultName, "", false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if inFence || trimmed == "" || trimmed == "---" {
			continue
		}
		if strings.HasPrefix(trimmed, "# ") && name == defaultName {
			name = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, ">")); trimmed != "" {
			desc = truncateRunes(trimmed, MaxDescriptionSize)
			break
		}
	}
	return cmp.Or(strings.TrimSpace(name), defaultName), desc
}

func ensureReferenceHeader(content, name, description string) string {
	content = strings.TrimSpace(content)
	inFence := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
		} else if !inFence && strings.HasPrefix(trimmed, "# ") {
			return content
		}
	}
	name = oneLine(name)
	description = truncateRunes(oneLine(description), MaxDescriptionSize)
	if name == "" && description == "" {
		return content
	}
	var sb strings.Builder
	if name != "" {
		fmt.Fprintf(&sb, "# %s\n\n", name)
	}
	if description != "" {
		fmt.Fprintf(&sb, "> %s\n\n", description)
	}
	sb.WriteString(content)
	return sb.String()
}

func oneLine(value string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}
