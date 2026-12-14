package book

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"denova/internal/portablepath"
	workspacefs "denova/internal/workspace/fs"
)

const (
	AgentInstructionsFileName  = "AGENTS.md"
	CreatorFileName            = "CREATOR.md"
	CreatorInstructionsHeading = "# Creative instructions"
)

// ProjectInstructionsContent is the shared instruction envelope used for context
// injection and import capacity checks. It never truncates user instructions.
func ProjectInstructionsContent(heading, raw string) string {
	return heading + "\n\n" + strings.TrimSpace(raw) + "\n\nA later explicit user request takes precedence."
}

var ErrFileRevisionConflict = errors.New("文件已被其他来源更新，请重新加载后再保存")

type FileNode struct {
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Children []*FileNode `json:"children,omitempty"`
}

type Service struct {
	workspace           string
	summaryMu           sync.Mutex
	chapters            map[string]cachedChapterSummary
	invalidatedChapters map[string]struct{}
}

func NewService(workspace string) *Service {
	return &Service{
		workspace:           workspace,
		chapters:            make(map[string]cachedChapterSummary),
		invalidatedChapters: make(map[string]struct{}),
	}
}

func (s *Service) Workspace() string             { return s.workspace }
func (s *Service) Tree() ([]*FileNode, error)    { return BuildFileTree(s.workspace) }
func (s *Service) ReadFile(relPath string) (string, error) {
	c, _, err := s.ReadFileWithRevision(relPath)
	return c, err
}

func (s *Service) ReadFileWithRevision(relPath string) (string, string, error) {
	absPath, err := SafePath(s.workspace, relPath)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return "", "", err
	}
	if info.IsDir() {
		return "", "", errors.New("路径是目录而非文件")
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return "", "", err
	}
	return string(data), workspacefs.Revision(data), nil
}

func (s *Service) FileRevision(relPath string) (string, error) {
	_, rev, err := s.ReadFileWithRevision(relPath)
	return rev, err
}

func (s *Service) WriteFile(relPath, content string) error {
	_, err := s.WriteFileIfRevision(relPath, content, "")
	return err
}

func (s *Service) WriteBinaryFile(relPath string, data []byte) error {
	absPath, err := SafePath(s.workspace, relPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(absPath, data, 0o644); err != nil {
		return err
	}
	s.InvalidateSummary([]string{relPath}, false)
	return nil
}

func (s *Service) WriteFileIfRevision(relPath, content, expectedRevision string) (string, error) {
	absPath, err := SafePath(s.workspace, relPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return "", err
	}
	if expectedRevision != "" {
		data, err := os.ReadFile(absPath)
		if err != nil {
			return "", err
		}
		if workspacefs.Revision(data) != expectedRevision {
			return "", ErrFileRevisionConflict
		}
	}
	raw := []byte(content)
	if err := os.WriteFile(absPath, raw, 0o644); err != nil {
		return "", err
	}
	s.InvalidateSummary([]string{relPath}, false)
	return workspacefs.Revision(raw), nil
}

func (s *Service) Create(relPath, itemType, content string) error {
	if itemType != "file" && itemType != "dir" {
		return errors.New("type 只能是 file 或 dir")
	}
	absPath, err := SafePath(s.workspace, relPath)
	if err != nil {
		return err
	}
	if err := ensureNotExists(absPath); err != nil {
		return err
	}
	if itemType == "dir" {
		if err := os.MkdirAll(absPath, 0o755); err != nil {
			return err
		}
		if strings.HasPrefix(filepath.ToSlash(relPath), "chapters/") {
			if err := os.WriteFile(filepath.Join(absPath, ".keep"), nil, 0o644); err != nil {
				return err
			}
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(absPath, []byte(content), 0o644); err != nil {
			return err
		}
	}
	s.InvalidateSummary([]string{relPath}, false)
	return nil
}

func (s *Service) Delete(relPath string) error {
	absPath, err := SafePath(s.workspace, relPath)
	if err != nil {
		return err
	}
	absPath, err = filepath.Abs(absPath)
	if err != nil {
		return err
	}
	info, err := os.Lstat(absPath)
	if err != nil {
		return err
	}
	if info.IsDir() {
		err = os.RemoveAll(absPath)
	} else {
		err = os.Remove(absPath)
	}
	if err != nil {
		return err
	}
	s.InvalidateSummary([]string{relPath}, false)
	return nil
}

func (s *Service) Rename(relPath, newName string) (string, error) {
	if err := ValidateNewName(newName); err != nil {
		return "", err
	}
	from, err := SafePath(s.workspace, relPath)
	if err != nil {
		return "", err
	}
	toRel := filepath.ToSlash(filepath.Join(filepath.Dir(relPath), newName))
	to, err := SafePath(s.workspace, toRel)
	if err != nil {
		return "", err
	}
	if err := ensureNotExists(to); err != nil {
		return "", err
	}
	if err := os.Rename(from, to); err != nil {
		return "", err
	}
	s.InvalidateSummary([]string{relPath, toRel}, false)
	return toRel, nil
}

func (s *Service) Copy(fromRel, toRel string) error {
	from, err := SafePath(s.workspace, fromRel)
	if err != nil {
		return err
	}
	to, err := SafePath(s.workspace, toRel)
	if err != nil {
		return err
	}
	if err := ensureNotExists(to); err != nil {
		return err
	}
	if err := CopyPath(from, to); err != nil {
		return err
	}
	s.InvalidateSummary([]string{toRel}, false)
	return nil
}

func (s *Service) Move(fromRel, toRel string) error {
	from, err := SafePath(s.workspace, fromRel)
	if err != nil {
		return err
	}
	to, err := SafePath(s.workspace, toRel)
	if err != nil {
		return err
	}
	if err := ensureNotExists(to); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return err
	}
	s.InvalidateSummary([]string{fromRel, toRel}, false)
	return nil
}

func ensureNotExists(absPath string) error {
	if _, err := os.Stat(absPath); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Service) InvalidateSummary(paths []string, resync bool) {
	if s == nil {
		return
	}
	s.summaryMu.Lock()
	defer s.summaryMu.Unlock()
	if resync {
		s.chapters = make(map[string]cachedChapterSummary)
		s.invalidatedChapters = make(map[string]struct{})
		return
	}
	for _, p := range paths {
		p = filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
		if p == "chapters" || strings.HasPrefix(p, "chapters/") {
			s.invalidatedChapters[p] = struct{}{}
		}
	}
}

func SafePath(workspace, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", errors.New("路径不能为空")
	}
	if filepath.IsAbs(relPath) {
		return "", errors.New("不允许使用绝对路径")
	}
	if strings.Contains(relPath, `\`) {
		return "", errors.New("project paths must use forward slashes")
	}
	cleanRel := filepath.Clean(filepath.FromSlash(relPath))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", errors.New("路径不在 workspace 范围内")
	}
	for _, part := range strings.Split(cleanRel, string(filepath.Separator)) {
		if part == "" || strings.HasPrefix(part, ".") {
			return "", errors.New("不允许操作隐藏文件或隐藏目录")
		}
	}
	portableRel := filepath.ToSlash(cleanRel)
	if err := portablepath.Validate(portableRel); err != nil {
		return "", err
	}
	if err := portablepath.CheckNoCollision(workspace, portableRel); err != nil {
		return "", err
	}
	cleanWS := filepath.Clean(workspace)
	absPath := filepath.Clean(filepath.Join(cleanWS, cleanRel))
	if absPath != cleanWS && !strings.HasPrefix(absPath, cleanWS+string(filepath.Separator)) {
		return "", errors.New("路径不在 workspace 范围内")
	}
	return absPath, nil
}

func ValidateNewName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("新名称不能为空")
	}
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return errors.New("新名称不能包含路径分隔符")
	}
	if strings.HasPrefix(name, ".") {
		return errors.New("不允许使用隐藏文件名")
	}
	return portablepath.ValidateComponent(name)
}

func BuildFileTree(dir string) ([]*FileNode, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var nodes []*FileNode
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		node := &FileNode{Name: name, Type: "file"}
		if entry.IsDir() {
			node.Type = "dir"
			if children, err := BuildFileTree(filepath.Join(dir, name)); err == nil {
				node.Children = children
			}
		}
		nodes = append(nodes, node)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Type != nodes[j].Type {
			return nodes[i].Type == "dir"
		}
		return CompareFileNodeNames(nodes[i].Name, nodes[j].Name) < 0
	})
	return nodes, nil
}

func CompareFileNodeNames(left, right string) int {
	if cmp := compareChapterLikeNames(left, right); cmp != 0 {
		return cmp
	}
	if cmp := strings.Compare(strings.ToLower(left), strings.ToLower(right)); cmp != 0 {
		return cmp
	}
	return strings.Compare(left, right)
}

func CopyPath(from, to string) error {
	info, err := os.Stat(from)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		src, err := os.Open(from)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode())
		if err != nil {
			return err
		}
		defer dst.Close()
		_, err = io.Copy(dst, src)
		return err
	}
	if err := os.MkdirAll(to, info.Mode()); err != nil {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if err := CopyPath(filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())); err != nil {
			return fmt.Errorf("%s: %w", entry.Name(), err)
		}
	}
	return nil
}
