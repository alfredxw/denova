package book

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	workspacelayout "denova/internal/workspace"
)

// ChapterStructure is a book-wide manuscript preset. Only the deepest level
// contains prose; ordering remains encoded in portable directory/file names.
type ChapterStructure string

const (
	StructureChapters ChapterStructure = "chapters"
	StructureVolumes  ChapterStructure = "volumes"
	StructureSections ChapterStructure = "sections"
	structureFile                      = "chapters/.structure.json"
)

var (
	ErrInvalidStructure     = errors.New("invalid chapter structure")
	ErrStructureConflict    = errors.New("manuscript changed since preview")
	ErrUnsupportedStructure = errors.New("manuscript contains unsupported files or nesting")
)

func (s ChapterStructure) Valid() bool {
	return s == StructureChapters || s == StructureVolumes || s == StructureSections
}

// ReadChapterStructure leaves released books untouched and infers their layout
// until the author explicitly chooses a preset.
func ReadChapterStructure(workspace string) (ChapterStructure, error) {
	data, err := os.ReadFile(filepath.Join(workspace, structureFile))
	if err == nil {
		var cfg struct {
			Structure ChapterStructure `json:"structure"`
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			return "", err
		}
		if !cfg.Structure.Valid() {
			return "", ErrInvalidStructure
		}
		return cfg.Structure, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	structure, root := StructureChapters, filepath.Join(workspace, "chapters")
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if errors.Is(walkErr, os.ErrNotExist) && path == root {
			return nil
		}
		if walkErr != nil || path == root {
			return walkErr
		}
		if strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			rel, _ := filepath.Rel(root, path)
			if strings.Contains(filepath.ToSlash(rel), "/") {
				structure = StructureSections
			} else if structure == StructureChapters {
				structure = StructureVolumes
			}
		}
		return nil
	})
	return structure, err
}

// InitializeChapterStructure is only for empty/new workspaces.
func InitializeChapterStructure(workspace string, structure ChapterStructure) error {
	if !structure.Valid() {
		return ErrInvalidStructure
	}
	if err := os.MkdirAll(filepath.Join(workspace, "chapters"), 0o755); err != nil {
		return err
	}
	data, _ := json.Marshal(struct {
		Structure ChapterStructure `json:"structure"`
	}{structure})
	return os.WriteFile(filepath.Join(workspace, structureFile), append(data, '\n'), 0o644)
}

// CompareManuscriptPaths compares ancestors before their children, preserving
// reading order when each volume or chapter restarts its local numbering.
func CompareManuscriptPaths(left, right string) int {
	l, r := strings.Split(filepath.ToSlash(left), "/"), strings.Split(filepath.ToSlash(right), "/")
	for i := 0; i < len(l) && i < len(r); i++ {
		if l[i] == r[i] {
			continue
		}
		if cmp := compareChapterLikeNames(l[i], r[i]); cmp != 0 {
			return cmp
		}
		return strings.Compare(l[i], r[i])
	}
	return len(l) - len(r)
}

// ManuscriptNode is a derived tree, including empty containers.
type ManuscriptNode struct {
	Index     int              `json:"index,omitempty"`
	Path      string           `json:"path"`
	Title     string           `json:"title"`
	Children  []ManuscriptNode `json:"children,omitempty"`
	Directory bool             `json:"directory"`
}

func (s *Service) ManuscriptTree() ([]ManuscriptNode, error) {
	return readManuscriptTree(s.workspace, "chapters")
}

func readManuscriptTree(workspace, parent string) ([]ManuscriptNode, error) {
	entries, err := os.ReadDir(filepath.Join(workspace, filepath.FromSlash(parent)))
	if errors.Is(err, os.ErrNotExist) {
		return []ManuscriptNode{}, nil
	}
	if err != nil {
		return nil, err
	}
	nodes := make([]ManuscriptNode, 0, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, entry.Name())
		}
		if !entry.IsDir() && !isChapterTextFile(entry.Name()) {
			continue
		}
		node := ManuscriptNode{Index: chapterIndex(entry.Name()), Path: parent + "/" + entry.Name(), Title: chapterDisplayTitle(entry.Name()), Directory: entry.IsDir()}
		if node.Directory {
			node.Title = manuscriptDisplayTitle(entry.Name())
			if node.Children, err = readManuscriptTree(workspace, node.Path); err != nil {
				return nil, err
			}
		}
		nodes = append(nodes, node)
	}
	sort.Slice(nodes, func(i, j int) bool { return CompareManuscriptPaths(nodes[i].Path, nodes[j].Path) < 0 })
	return nodes, nil
}

// StructureTitles supplies localized names only for containers absent in the original manuscript.
type StructureTitles struct{ Volume, Section string }

type StructurePreview struct {
	From           ChapterStructure `json:"from"`
	To             ChapterStructure `json:"to"`
	Revision       string           `json:"revision"`
	Before         []ManuscriptNode `json:"before"`
	After          []ManuscriptNode `json:"after"`
	MergedChapters int              `json:"merged_chapters"`
	FilesBefore    int              `json:"files_before"`
	FilesAfter     int              `json:"files_after"`
	files          map[string][]byte
	confirmed      map[string]bool
}

type manuscriptVolume struct {
	title    string
	chapters []manuscriptChapter
}
type manuscriptChapter struct {
	title     string
	parts     []manuscriptPart
	container bool
}
type manuscriptPart struct {
	title, content string
	confirmed      bool
}

func (s *Service) PreviewStructure(target ChapterStructure, titles StructureTitles) (StructurePreview, error) {
	if !target.Valid() {
		return StructurePreview{}, ErrInvalidStructure
	}
	from, err := ReadChapterStructure(s.workspace)
	if err != nil {
		return StructurePreview{}, err
	}
	nodes, err := s.ManuscriptTree()
	if err != nil {
		return StructurePreview{}, err
	}
	revision, status, err := s.hashManuscript(true)
	if err != nil {
		return StructurePreview{}, err
	}
	readChapter := func(node ManuscriptNode) (manuscriptChapter, error) {
		ch := manuscriptChapter{title: node.Title, container: node.Directory}
		parts := []ManuscriptNode{node}
		if node.Directory {
			parts = node.Children
		}
		for _, part := range parts {
			if part.Directory {
				return ch, fmt.Errorf("%w: %s", ErrUnsupportedStructure, part.Path)
			}
			body, err := s.ReadFile(part.Path)
			if err != nil {
				return ch, err
			}
			ch.parts = append(ch.parts, manuscriptPart{title: part.Title, content: body, confirmed: status.Chapters[part.Path]})
		}
		return ch, nil
	}
	var volumes []manuscriptVolume
	for _, node := range nodes {
		if node.Directory {
			vol := manuscriptVolume{title: node.Title}
			for _, child := range node.Children {
				ch, err := readChapter(child)
				if err != nil {
					return StructurePreview{}, err
				}
				vol.chapters = append(vol.chapters, ch)
			}
			volumes = append(volumes, vol)
			continue
		}
		ch, err := readChapter(node)
		if err != nil {
			return StructurePreview{}, err
		}
		if len(volumes) == 0 || volumes[len(volumes)-1].title != "" {
			volumes = append(volumes, manuscriptVolume{})
		}
		volumes[len(volumes)-1].chapters = append(volumes[len(volumes)-1].chapters, ch)
	}
	plan := buildStructure(volumes, target, titles)
	plan.From, plan.Before, plan.Revision = from, nodes, revision
	return plan, nil
}

func buildStructure(volumes []manuscriptVolume, target ChapterStructure, titles StructureTitles) StructurePreview {
	plan := StructurePreview{To: target, After: []ManuscriptNode{}, files: map[string][]byte{}, confirmed: map[string]bool{}}
	chapterOrder := 0
	for vi, vol := range volumes {
		parent, volTitle := "chapters", firstNonEmptyText(vol.title, titles.Volume)
		var volumeNode ManuscriptNode
		if target != StructureChapters {
			parent = prefixedVolumePath(vi+1, volTitle)
			volumeNode = ManuscriptNode{Path: parent, Title: volTitle, Directory: true}
			plan.files[parent+"/.keep"] = []byte{}
		} else if len(vol.chapters) == 0 {
			vol.chapters = []manuscriptChapter{{title: volTitle}}
		}
		for _, ch := range vol.chapters {
			chapterOrder++
			chapterPath := parent + "/" + chapterFilename(chapterOrder, ch.title, "")
			plan.FilesBefore += len(ch.parts)
			node := ManuscriptNode{Path: chapterPath, Title: ch.title}
			if target == StructureSections {
				node.Path, node.Directory = strings.TrimSuffix(chapterPath, ".md"), true
				plan.files[node.Path+"/.keep"] = []byte{}
				for pi, part := range ch.parts {
					title := part.title
					if !ch.container {
						title = titles.Section
					}
					path := fmt.Sprintf("%s/s%05d-%s.md", node.Path, pi+1, firstNonEmptyText(safeFilenamePart(title), "section"))
					node.Children = append(node.Children, ManuscriptNode{Path: path, Title: title})
					plan.files[path] = []byte(part.content)
					if part.confirmed {
						plan.confirmed[path] = true
					}
					plan.FilesAfter++
				}
			} else {
				content, confirmed := "", len(ch.parts) > 0
				if ch.container {
					plan.MergedChapters++
					if len(ch.parts) > 0 {
						content = "# " + ch.title + "\n\n"
					}
					for _, part := range ch.parts {
						line, _, _ := strings.Cut(strings.TrimSpace(part.content), "\n")
						if sameExportTitle(line, part.title) {
							content += part.content + "\n\n"
						} else {
							content += "## " + part.title + "\n\n" + part.content + "\n\n"
						}
					}
				} else if len(ch.parts) > 0 {
					content = ch.parts[0].content
				}
				for _, part := range ch.parts {
					confirmed = confirmed && part.confirmed
				}
				plan.files[node.Path] = []byte(content)
				if confirmed {
					plan.confirmed[node.Path] = true
				}
				plan.FilesAfter++
			}
			if target == StructureChapters {
				plan.After = append(plan.After, node)
			} else {
				volumeNode.Children = append(volumeNode.Children, node)
			}
		}
		if target != StructureChapters {
			plan.After = append(plan.After, volumeNode)
		}
	}
	return plan
}

// PreserveEmptyManuscriptDirectories makes filesystem-created empty containers
// visible to file-based version snapshots before a conversion.
func (s *Service) PreserveEmptyManuscriptDirectories(nodes []ManuscriptNode) error {
	for _, node := range nodes {
		if !node.Directory {
			continue
		}
		if len(node.Children) > 0 {
			if err := s.PreserveEmptyManuscriptDirectories(node.Children); err != nil {
				return err
			}
			continue
		}
		marker := filepath.Join(s.workspace, filepath.FromSlash(node.Path), ".keep")
		file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	return nil
}

// ApplyStructure stages on the same filesystem and rolls back both directory and confirmation state on error.
func (s *Service) ApplyStructure(plan StructurePreview) (err error) {
	if !plan.To.Valid() || plan.files == nil {
		return ErrInvalidStructure
	}
	stageRoot := workspacelayout.Path(s.workspace, "changes")
	if err = os.MkdirAll(stageRoot, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(stageRoot, "structure-")
	if err != nil {
		return err
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stage)
		}
	}()
	if err = InitializeChapterStructure(stage, plan.To); err != nil {
		return err
	}
	for path, data := range plan.files {
		abs := filepath.Join(stage, filepath.FromSlash(path))
		if err = os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err
		}
		if err = os.WriteFile(abs, data, 0o644); err != nil {
			return err
		}
	}
	oldStatus, err := s.readChapterStatusStore()
	if err != nil {
		return err
	}
	root := filepath.Join(s.workspace, "chapters")
	if err = os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	backup := filepath.Join(stage, "original")
	if err = os.Rename(root, backup); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			removeErr := os.RemoveAll(root)
			restoreErr := os.Rename(backup, root)
			if restoreErr != nil {
				cleanupStage = false
			}
			err = errors.Join(err, removeErr, restoreErr, s.writeChapterStatusStore(oldStatus))
		}
		s.InvalidateSummary(nil, true)
	}()
	if err = os.Rename(filepath.Join(stage, "chapters"), root); err != nil {
		return err
	}
	return s.writeChapterStatusStore(chapterStatusStore{Chapters: plan.confirmed})
}
