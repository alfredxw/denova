package book

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	workspacelayout "denova/internal/workspace"
)

const (
	DisplayTimeFormat     = "2006-01-02 15:04"
	chapterStatusFileName = "chapter_statuses.json"
	structureFile         = "chapters/.structure.json"
)

// ChapterStructure is a book-wide manuscript preset. Only the deepest level
// contains prose; ordering remains encoded in portable directory/file names.
type ChapterStructure string

const (
	StructureChapters ChapterStructure = "chapters"
	StructureVolumes  ChapterStructure = "volumes"
	StructureSections ChapterStructure = "sections"
)

var (
	ErrNoExportableChapters = errors.New("no non-empty chapters to export")
	ErrInvalidExportScope   = errors.New("invalid export scope")
	ErrExportScopeNotFound  = errors.New("export scope target not found")
	ErrInvalidStructure     = errors.New("invalid chapter structure")
	ErrStructureConflict    = errors.New("manuscript changed since preview")
	ErrUnsupportedStructure = errors.New("manuscript contains unsupported files or nesting")
)

func (s ChapterStructure) Valid() bool {
	return s == StructureChapters || s == StructureVolumes || s == StructureSections
}

type WorkspaceSummary struct {
	Structure    ChapterStructure  `json:"structure"`
	Manuscript   []ManuscriptNode  `json:"manuscript"`
	Incomplete   bool              `json:"incomplete,omitempty"`
	Title        string            `json:"title"`
	Author       string            `json:"author"`
	ChapterCount int               `json:"chapter_count"`
	TotalWords   int               `json:"total_words"`
	Chapters     []ChapterSummary  `json:"chapters"`
	Ideas        *DocumentPreview  `json:"ideas,omitempty"`
	Outline      *DocumentPreview  `json:"outline,omitempty"`
	ChapterPlans []DocumentPreview `json:"chapter_plans"`
}

type ChapterSummary struct {
	Ancestors    []ManuscriptNode `json:"ancestors,omitempty"`
	Path         string           `json:"path"`
	FileName     string           `json:"file_name"`
	DisplayTitle string           `json:"display_title"`
	Index        int              `json:"index"`
	Words        int              `json:"words"`
	Status       string           `json:"status"`
	Confirmed    bool             `json:"confirmed"`
	UpdatedAt    string           `json:"updated_at"`
	Volume       string           `json:"volume"`
	VolumePath   string           `json:"volume_path"`
}

type DocumentPreview struct {
	Path      string `json:"path"`
	Title     string `json:"title"`
	Excerpt   string `json:"excerpt"`
	Words     int    `json:"words"`
	UpdatedAt string `json:"updated_at"`
}

type ManuscriptNode struct {
	Index     int              `json:"index,omitempty"`
	Path      string           `json:"path"`
	Title     string           `json:"title"`
	Children  []ManuscriptNode `json:"children,omitempty"`
	Directory bool             `json:"directory"`
}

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

type TextExportScope struct{ Target, From, To string }

func (scope TextExportScope) IsScoped() bool {
	if t := strings.TrimSpace(scope.Target); t != "" && filepath.ToSlash(filepath.Clean(filepath.FromSlash(t))) != "chapters" {
		return true
	}
	return strings.TrimSpace(scope.From) != "" || strings.TrimSpace(scope.To) != ""
}

type TextExport struct {
	Content      string
	ChapterCount int
	ScopeTitles  []string
}

type chapterFileStamp struct{ Size, ModifiedNS int64 }
type cachedChapterSummary struct {
	Stamp   chapterFileStamp
	Summary ChapterSummary
}
type chapterStatusStore struct {
	Version  int             `json:"version"`
	Chapters map[string]bool `json:"chapters"`
}
type chapterDirectoryEntry struct {
	Name      string
	Directory bool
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

// --- Summary & chapter confirmation ---

func walkChapterFiles(root string, onWalkErr func(), fn func(path string, entry os.DirEntry) error) error {
	return filepath.WalkDir(root, func(p string, entry os.DirEntry, err error) error {
		if err != nil {
			if onWalkErr != nil {
				onWalkErr()
			}
			return nil
		}
		if name := entry.Name(); name != "." && strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !isChapterTextFile(entry.Name()) {
			return nil
		}
		return fn(p, entry)
	})
}

func (s *Service) Summary() (WorkspaceSummary, error) {
	s.summaryMu.Lock()
	defer s.summaryMu.Unlock()

	meta := readBookMetaFromDir(s.workspace)
	summary := WorkspaceSummary{Title: meta.Title, Author: meta.Author, ChapterPlans: []DocumentPreview{}}
	var err error
	if summary.Structure, err = readChapterStructure(s.workspace); err != nil {
		return summary, err
	}
	if summary.Manuscript, err = s.manuscriptTree(); err != nil {
		return summary, err
	}
	summary.Ideas = s.documentPreview(IdeasFileName, "灵感")
	summary.Outline = s.documentPreview("setting/outline.md", "长期大纲")
	summary.ChapterPlans = s.chapterPlanPreviews()

	chapterRoot := filepath.Join(s.workspace, "chapters")
	if _, err := os.Stat(chapterRoot); os.IsNotExist(err) {
		s.chapters, s.invalidatedChapters = map[string]cachedChapterSummary{}, map[string]struct{}{}
		return summary, nil
	} else if err != nil {
		return summary, err
	}
	confirmedChapters := s.chapterConfirmedMap()
	nextCache := make(map[string]cachedChapterSummary, len(s.chapters))

	err = walkChapterFiles(chapterRoot, func() { summary.Incomplete = true }, func(path string, entry os.DirEntry) error {
		info, statErr := entry.Info()
		rel, relErr := filepath.Rel(s.workspace, path)
		if statErr != nil || relErr != nil {
			summary.Incomplete = true
			return nil
		}
		relPath := filepath.ToSlash(rel)
		stamp := chapterFileStamp{info.Size(), info.ModTime().UnixNano()}
		cached, reusable := s.chapters[relPath]
		chapter := cached.Summary
		if !reusable || cached.Stamp != stamp || s.chapterSummaryInvalidated(relPath) {
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				summary.Incomplete = true
				return nil
			}
			chapter = newChapterSummary(relPath, entry.Name(), info, countWritingWords(string(data)))
		}
		chapter.Confirmed = chapter.Words > 0 && confirmedChapters[relPath]
		chapter.Status = "初稿"
		if chapter.Words == 0 {
			chapter.Status = "空章"
		} else if chapter.Confirmed {
			chapter.Status = "成章"
		}
		nextCache[relPath] = cachedChapterSummary{Stamp: stamp, Summary: chapter}
		summary.Chapters = append(summary.Chapters, chapter)
		summary.TotalWords += chapter.Words
		return nil
	})
	if err != nil {
		return summary, err
	}
	s.chapters, s.invalidatedChapters = nextCache, map[string]struct{}{}
	slices.SortFunc(summary.Chapters, func(a, b ChapterSummary) int { return compareManuscriptPaths(a.Path, b.Path) })
	summary.ChapterCount = len(summary.Chapters)
	return summary, nil
}

func (s *Service) chapterSummaryInvalidated(path string) bool {
	for {
		if _, ok := s.invalidatedChapters[path]; ok {
			return true
		}
		sep := strings.LastIndexByte(path, '/')
		if sep < 0 {
			return false
		}
		path = path[:sep]
	}
}

func newChapterSummary(relPath, name string, info os.FileInfo, words int) ChapterSummary {
	ch := ChapterSummary{
		Path: relPath, FileName: name, DisplayTitle: chapterDisplayTitle(name),
		Index: chapterIndex(name), Words: words, UpdatedAt: info.ModTime().UTC().Format(time.RFC3339),
	}
	parts := strings.Split(strings.TrimPrefix(relPath, "chapters/"), "/")
	if len(parts) <= 1 || strings.TrimSpace(parts[0]) == "" {
		ch.Volume, ch.VolumePath = "未分卷", "chapters"
	} else {
		vol := strings.TrimSpace(parts[0])
		ch.Volume, ch.VolumePath = displayNameFromFilenameBase(visibleNameBase(vol)), "chapters/"+vol
	}
	allParts := strings.Split(relPath, "/")
	for i := 1; i < len(allParts)-1; i++ {
		ch.Ancestors = append(ch.Ancestors, ManuscriptNode{
			Path: strings.Join(allParts[:i+1], "/"), Title: manuscriptDisplayTitle(allParts[i]), Directory: true,
		})
	}
	return ch
}

func (s *Service) documentPreview(relPath, fallbackTitle string) *DocumentPreview {
	absPath := filepath.Join(s.workspace, filepath.FromSlash(relPath))
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		delete(s.previews, relPath)
		return nil
	}
	stamp := chapterFileStamp{info.Size(), info.ModTime().UnixNano()}
	if cached, ok := s.previews[relPath]; ok && cached.Stamp == stamp && cached.FallbackTitle == fallbackTitle {
		p := cached.Preview
		return &p
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil
	}
	content := string(data)
	title := firstNonEmptyText(fallbackTitle, strings.TrimSuffix(filepath.Base(relPath), filepath.Ext(relPath)))
	var excerptLines []string
	for _, line := range strings.Split(content, "\n") {
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		if strings.HasPrefix(text, "#") {
			if t := strings.TrimSpace(strings.TrimLeft(text, "#")); t != "" && title == firstNonEmptyText(fallbackTitle, strings.TrimSuffix(filepath.Base(relPath), filepath.Ext(relPath))) {
				title = t
			}
			continue
		}
		if len(excerptLines) < 2 {
			if text = strings.TrimSpace(strings.TrimLeft(text, "-*+> \t")); text != "" {
				excerptLines = append(excerptLines, text)
			}
		}
	}
	excerpt := strings.Join(excerptLines, " / ")
	if runes := []rune(excerpt); len(runes) > 120 {
		excerpt = string(runes[:120]) + "…"
	}
	preview := DocumentPreview{
		Path: relPath, Title: title, Excerpt: excerpt, Words: countWritingWords(content),
		UpdatedAt: info.ModTime().UTC().Format(time.RFC3339),
	}
	if s.previews == nil {
		s.previews = map[string]cachedDocumentPreview{}
	}
	s.previews[relPath] = cachedDocumentPreview{Stamp: stamp, FallbackTitle: fallbackTitle, Preview: preview}
	return &preview
}

func (s *Service) chapterPlanPreviews() []DocumentPreview {
	root := filepath.Join(s.workspace, "setting", "chapter-groups")
	if _, err := os.Stat(root); err != nil {
		return []DocumentPreview{}
	}
	previews := []DocumentPreview{}
	_ = walkChapterFiles(root, nil, func(path string, entry os.DirEntry) error {
		if rel, err := filepath.Rel(s.workspace, path); err == nil {
			name := entry.Name()
			base := visibleNameBase(strings.TrimSuffix(name, filepath.Ext(name)))
			fallback := displayNameFromFilenameBase(base)
			if m := groupNamePattern.FindStringSubmatch(base); len(m) > 0 {
				if title := strings.Trim(m[2], "-_ "); title != "" {
					fallback = m[1] + " " + title
				} else {
					fallback = "第" + m[1] + "组细纲"
				}
			}
			if p := s.documentPreview(filepath.ToSlash(rel), fallback); p != nil {
				previews = append(previews, *p)
			}
		}
		return nil
	})
	planIndex := func(p string) int {
		name := filepath.Base(p)
		if m := groupNamePattern.FindStringSubmatch(strings.TrimSuffix(name, filepath.Ext(name))); len(m) > 0 {
			return parsePositiveInt(m[1])
		}
		return 0
	}
	slices.SortFunc(previews, func(a, b DocumentPreview) int {
		if l, r := planIndex(a.Path), planIndex(b.Path); l > 0 && r > 0 && l != r {
			return l - r
		}
		return strings.Compare(a.Path, b.Path)
	})
	return previews
}

func isChapterTextFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".md" || ext == ".txt"
}

func countWritingWords(content string) int {
	count := 0
	for _, ch := range content {
		if !unicode.IsSpace(ch) {
			count++
		}
	}
	return count
}

func (s *Service) SetChapterConfirmed(relPath string, confirmed bool) error {
	_, err := s.SetChaptersConfirmed([]string{relPath}, confirmed)
	return err
}

func normalizeChapterPath(workspace, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", errors.New("章节路径不能为空")
	}
	absPath, err := SafePath(workspace, relPath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("章节路径不能是目录")
	}
	if !isChapterTextFile(info.Name()) {
		return "", errors.New("仅支持 md/txt 章节文件")
	}
	rel, err := filepath.Rel(workspace, absPath)
	if err != nil {
		return "", err
	}
	normalized := filepath.ToSlash(rel)
	if normalized == "chapters" || !strings.HasPrefix(normalized, "chapters/") {
		return "", errors.New("只能确认 chapters/ 下的章节")
	}
	return normalized, nil
}

// SetChaptersConfirmed records confirmation for a batch of chapters with one store write.
func (s *Service) SetChaptersConfirmed(relPaths []string, confirmed bool) ([]string, error) {
	if len(relPaths) == 0 {
		return nil, errors.New("章节路径不能为空")
	}
	normalized := make([]string, 0, len(relPaths))
	seen := make(map[string]struct{}, len(relPaths))
	for _, relPath := range relPaths {
		path, err := normalizeChapterPath(s.workspace, relPath)
		if err != nil {
			return nil, err
		}
		if _, exists := seen[path]; exists {
			continue
		}
		seen[path] = struct{}{}
		normalized = append(normalized, path)
	}
	store, err := s.readChapterStatusStore()
	if err != nil {
		return nil, err
	}
	if store.Chapters == nil {
		store.Chapters = map[string]bool{}
	}
	for _, path := range normalized {
		if confirmed {
			store.Chapters[path] = true
		} else {
			delete(store.Chapters, path)
		}
	}
	if err := s.writeChapterStatusStore(store); err != nil {
		return nil, err
	}
	s.InvalidateSummary(normalized, false)
	return normalized, nil
}

func (s *Service) chapterConfirmedMap() map[string]bool {
	if store, err := s.readChapterStatusStore(); err == nil && store.Chapters != nil {
		return store.Chapters
	}
	return map[string]bool{}
}

func (s *Service) readChapterStatusStore() (chapterStatusStore, error) {
	data, err := os.ReadFile(workspacelayout.Path(s.workspace, chapterStatusFileName))
	if errors.Is(err, os.ErrNotExist) {
		return chapterStatusStore{Version: 1, Chapters: map[string]bool{}}, nil
	}
	if err != nil {
		return chapterStatusStore{}, err
	}
	var store chapterStatusStore
	if err := json.Unmarshal(data, &store); err != nil {
		return chapterStatusStore{}, err
	}
	store.Version = 1
	if store.Chapters == nil {
		store.Chapters = map[string]bool{}
	}
	return store, nil
}

func (s *Service) writeChapterStatusStore(store chapterStatusStore) error {
	store.Version = 1
	if store.Chapters == nil {
		store.Chapters = map[string]bool{}
	}
	path := workspacelayout.Path(s.workspace, chapterStatusFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func (s *State) InvalidateChapterPaths(_ []string, resync bool) {
	if s == nil || !resync {
		return
	}
	s.chapterPathMu.Lock()
	s.chapterPathDirty = true
	s.chapterPathMu.Unlock()
}

func (s *State) chapterPaths() []string {
	if s == nil {
		return nil
	}
	s.chapterPathMu.Lock()
	defer s.chapterPathMu.Unlock()
	unchanged := !s.chapterPathDirty && len(s.chapterPathDirectories) > 0
	for path, expected := range s.chapterPathDirectories {
		if !unchanged {
			break
		}
		if cur, err := readChapterDirectory(path); err != nil || !slices.Equal(cur, expected) {
			unchanged = false
		}
	}
	if unchanged {
		return slices.Clone(s.chapterPathEntries)
	}
	var entries []string
	dirs := map[string][]chapterDirectoryEntry{}
	var scan func(dir string)
	scan = func(dir string) {
		list, err := readChapterDirectory(dir)
		if err != nil {
			return
		}
		dirs[dir] = list
		for _, e := range list {
			child := filepath.Join(dir, e.Name)
			if e.Directory {
				scan(child)
			} else if rel, err := filepath.Rel(s.workspace, child); err == nil {
				entries = append(entries, filepath.ToSlash(rel))
			}
		}
	}
	scan(filepath.Join(s.workspace, "chapters"))
	slices.SortFunc(entries, compareManuscriptPaths)
	s.chapterPathEntries, s.chapterPathDirectories, s.chapterPathDirty = entries, dirs, false
	return slices.Clone(entries)
}

func readChapterDirectory(path string) ([]chapterDirectoryEntry, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	out := make([]chapterDirectoryEntry, 0, len(entries))
	for _, e := range entries {
		if name := e.Name(); !strings.HasPrefix(name, ".") && (e.IsDir() || isChapterTextFile(name)) {
			out = append(out, chapterDirectoryEntry{Name: name, Directory: e.IsDir()})
		}
	}
	return out, nil
}

// --- Manuscript structure ---

func readChapterStructure(workspace string) (ChapterStructure, error) {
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
			if rel, _ := filepath.Rel(root, path); strings.Contains(filepath.ToSlash(rel), "/") {
				structure = StructureSections
			} else if structure == StructureChapters {
				structure = StructureVolumes
			}
		}
		return nil
	})
	return structure, err
}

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

func compareManuscriptPaths(left, right string) int {
	l, r := strings.Split(filepath.ToSlash(left), "/"), strings.Split(filepath.ToSlash(right), "/")
	for i := 0; i < len(l) && i < len(r); i++ {
		if l[i] != r[i] {
			if cmp := compareChapterLikeNames(l[i], r[i]); cmp != 0 {
				return cmp
			}
			return strings.Compare(l[i], r[i])
		}
	}
	return len(l) - len(r)
}

func (s *Service) manuscriptTree() ([]ManuscriptNode, error) {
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
		if entry.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, entry.Name())
		}
		if strings.HasPrefix(entry.Name(), ".") || (!entry.IsDir() && !isChapterTextFile(entry.Name())) {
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
	slices.SortFunc(nodes, func(a, b ManuscriptNode) int { return compareManuscriptPaths(a.Path, b.Path) })
	return nodes, nil
}

func (s *Service) PreviewStructure(target ChapterStructure, titles StructureTitles) (StructurePreview, error) {
	if !target.Valid() {
		return StructurePreview{}, ErrInvalidStructure
	}
	from, err := readChapterStructure(s.workspace)
	if err != nil {
		return StructurePreview{}, err
	}
	nodes, err := s.manuscriptTree()
	if err != nil {
		return StructurePreview{}, err
	}
	revision, status, err := s.hashManuscript(true)
	if err != nil {
		return StructurePreview{}, err
	}
	readChapter := func(node ManuscriptNode) (manuscriptChapter, error) {
		ch, parts := manuscriptChapter{title: node.Title, container: node.Directory}, []ManuscriptNode{node}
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
					p := fmt.Sprintf("%s/s%05d-%s.md", node.Path, pi+1, firstNonEmptyText(safeFilenamePart(title), "section"))
					node.Children = append(node.Children, ManuscriptNode{Path: p, Title: title})
					plan.files[p], plan.FilesAfter = []byte(part.content), plan.FilesAfter+1
					if part.confirmed {
						plan.confirmed[p] = true
					}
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
				plan.files[node.Path], plan.FilesAfter = []byte(content), plan.FilesAfter+1
				if confirmed {
					plan.confirmed[node.Path] = true
				}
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
		f, err := os.OpenFile(filepath.Join(s.workspace, filepath.FromSlash(node.Path), ".keep"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}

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
	for p, data := range plan.files {
		abs := filepath.Join(stage, filepath.FromSlash(p))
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
			removeErr, restoreErr := os.RemoveAll(root), os.Rename(backup, root)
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

// --- Plain text export ---

func (s *Service) ExportTextWithScope(meta BookMeta, scope TextExportScope) (TextExport, error) {
	summary, err := s.Summary()
	if err != nil {
		return TextExport{}, err
	}
	chapters, scopeTitles, err := filterChaptersForExportScope(s.workspace, summary.Manuscript, summary.Chapters, scope)
	if err != nil {
		return TextExport{}, err
	}
	title, author := firstNonEmptyText(meta.Title, summary.Title, filepath.Base(s.workspace)), firstNonEmptyText(meta.Author, summary.Author)
	blocks := make([]string, 0, len(chapters)*2+1)
	var header []string
	if title != "" {
		header = append(header, title)
	}
	if author != "" {
		header = append(header, "作者: "+author)
	}
	if len(header) > 0 {
		blocks = append(blocks, strings.Join(header, "\n"))
	}
	var lastAncestors []ManuscriptNode
	chapterCount := 0
	for _, ch := range chapters {
		if ch.Words == 0 {
			continue
		}
		content, err := s.ReadFile(ch.Path)
		if err != nil {
			return TextExport{}, err
		}
		body := exportChapterBody(content, ch.DisplayTitle)
		if strings.TrimSpace(body) == "" {
			continue
		}
		for i, anc := range ch.Ancestors {
			if i >= len(lastAncestors) || lastAncestors[i].Path != anc.Path {
				blocks = append(blocks, anc.Title)
			}
		}
		lastAncestors = ch.Ancestors
		blocks = append(blocks, ch.DisplayTitle, body)
		chapterCount++
	}
	if chapterCount == 0 {
		return TextExport{}, ErrNoExportableChapters
	}
	return TextExport{Content: strings.TrimSpace(strings.Join(blocks, "\n\n")) + "\n", ChapterCount: chapterCount, ScopeTitles: scopeTitles}, nil
}

func filterChaptersForExportScope(workspace string, manuscript []ManuscriptNode, chapters []ChapterSummary, scope TextExportScope) ([]ChapterSummary, []string, error) {
	target, from, to := strings.TrimSpace(scope.Target), strings.TrimSpace(scope.From), strings.TrimSpace(scope.To)
	if target != "" && (from != "" || to != "") {
		return nil, nil, fmt.Errorf("%w: target cannot be combined with from/to", ErrInvalidExportScope)
	}
	if (from == "") != (to == "") {
		return nil, nil, fmt.Errorf("%w: both from and to are required for range export", ErrInvalidExportScope)
	}
	if target == "" && from == "" {
		return chapters, nil, nil
	}
	type span struct {
		node        ManuscriptNode
		entry, exit int
	}
	spans, seq := map[string]span{}, 0
	var visit func([]ManuscriptNode)
	visit = func(items []ManuscriptNode) {
		for _, item := range items {
			seq++
			entry := seq
			visit(item.Children)
			spans[item.Path] = span{item, entry, seq}
		}
	}
	visit(manuscript)
	lookup := func(raw string, allowRoot bool) (string, span, error) {
		if _, err := SafePath(workspace, raw); err != nil {
			return "", span{}, fmt.Errorf("%w: %v", ErrInvalidExportScope, err)
		}
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
		if clean == "chapters" {
			if allowRoot {
				return clean, span{}, nil
			}
			return "", span{}, fmt.Errorf("%w: range endpoint must be inside chapters/", ErrInvalidExportScope)
		}
		if !strings.HasPrefix(clean, "chapters/") {
			return "", span{}, fmt.Errorf("%w: path must stay inside chapters/", ErrInvalidExportScope)
		}
		sp, ok := spans[clean]
		if !ok {
			return "", span{}, fmt.Errorf("%w: %s", ErrExportScopeNotFound, clean)
		}
		return clean, sp, nil
	}

	var minEntry, maxExit int
	var scopeTitles []string
	if target != "" {
		clean, sp, err := lookup(target, true)
		if err != nil {
			return nil, nil, err
		}
		if clean == "chapters" {
			return chapters, nil, nil
		}
		minEntry, maxExit, scopeTitles = sp.entry, sp.exit, []string{sp.node.Title}
	} else {
		cleanFrom, fromSpan, err := lookup(from, false)
		if err != nil {
			return nil, nil, err
		}
		cleanTo, toSpan, err := lookup(to, false)
		if err != nil {
			return nil, nil, err
		}
		if cleanFrom != cleanTo {
			if (fromSpan.entry <= toSpan.entry && toSpan.exit <= fromSpan.exit) || (toSpan.entry <= fromSpan.entry && fromSpan.exit <= toSpan.exit) {
				return nil, nil, fmt.Errorf("%w: range endpoints cannot overlap hierarchically", ErrInvalidExportScope)
			}
			if fromSpan.entry > toSpan.entry {
				return nil, nil, fmt.Errorf("%w: range start must not follow range end", ErrInvalidExportScope)
			}
			scopeTitles = []string{fromSpan.node.Title, toSpan.node.Title}
		} else {
			scopeTitles = []string{fromSpan.node.Title}
		}
		minEntry, maxExit = fromSpan.entry, toSpan.exit
	}
	selected := make([]ChapterSummary, 0, len(chapters))
	for _, ch := range chapters {
		if sp, ok := spans[ch.Path]; ok && sp.entry >= minEntry && sp.entry <= maxExit {
			selected = append(selected, ch)
		}
	}
	return selected, scopeTitles, nil
}

func exportChapterBody(content, displayTitle string) string {
	lines := strings.Split(strings.TrimPrefix(strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n"), "\ufeff"), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if sameExportTitle(line, displayTitle) {
			lines = append(lines[:i], lines[i+1:]...)
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func sameExportTitle(line, title string) bool {
	norm := func(v string) string {
		var b strings.Builder
		for _, r := range strings.TrimSpace(strings.Trim(strings.TrimSpace(v), "# \t")) {
			if !unicode.IsSpace(r) && !strings.ContainsRune("#*_`~[]()（）【】《》<>:：-—_、，,.．。", r) {
				b.WriteRune(unicode.ToLower(r))
			}
		}
		return b.String()
	}
	l := norm(line)
	return l != "" && l == norm(title)
}

func firstNonEmptyText(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
