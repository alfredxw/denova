package book

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	workspacelayout "denova/internal/workspace"
)

const (
	DisplayTimeFormat     = "2006-01-02 15:04"
	chapterStatusFileName = "chapter_statuses.json"
)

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

type chapterFileStamp struct{ Size, ModifiedNS int64 }
type cachedChapterSummary struct {
	Stamp   chapterFileStamp
	Summary ChapterSummary
}
type chapterStatusStore struct {
	Version  int             `json:"version"`
	Chapters map[string]bool `json:"chapters"`
}
type chapterPathEntry struct{ Path string }
type chapterDirectoryEntry struct {
	Name      string
	Directory bool
}

func (s *Service) Summary() (WorkspaceSummary, error) {
	s.summaryMu.Lock()
	defer s.summaryMu.Unlock()

	meta := ReadBookMetaFromDir(s.workspace)
	summary := WorkspaceSummary{Title: meta.Title, Author: meta.Author, ChapterPlans: []DocumentPreview{}}
	var err error
	if summary.Structure, err = ReadChapterStructure(s.workspace); err != nil {
		return summary, err
	}
	if summary.Manuscript, err = s.ManuscriptTree(); err != nil {
		return summary, err
	}
	summary.Ideas = s.documentPreview(IdeasFileName, "灵感")
	summary.Outline = s.documentPreview("setting/outline.md", "长期大纲")
	summary.ChapterPlans = s.chapterPlanPreviews()

	chapterRoot := filepath.Join(s.workspace, "chapters")
	if _, err := os.Stat(chapterRoot); os.IsNotExist(err) {
		s.chapters, s.invalidatedChapters = make(map[string]cachedChapterSummary), make(map[string]struct{})
		return summary, nil
	} else if err != nil {
		return summary, err
	}
	confirmedChapters := s.chapterConfirmedMap()
	nextCache := make(map[string]cachedChapterSummary, len(s.chapters))

	err = filepath.WalkDir(chapterRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			summary.Incomplete = true
			return nil
		}
		name := entry.Name()
		if name != "." && strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !isChapterTextFile(name) {
			return nil
		}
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
			chapter = newChapterSummary(relPath, name, info, countWritingWords(string(data)))
		}
		chapter.Confirmed = chapter.Words > 0 && confirmedChapters[relPath]
		chapter.Status = chapterStatus(chapter.Words, chapter.Confirmed)
		nextCache[relPath] = cachedChapterSummary{Stamp: stamp, Summary: chapter}
		summary.Chapters = append(summary.Chapters, chapter)
		summary.TotalWords += chapter.Words
		return nil
	})
	if err != nil {
		return summary, err
	}
	s.chapters, s.invalidatedChapters = nextCache, make(map[string]struct{})
	sort.Slice(summary.Chapters, func(i, j int) bool {
		return CompareManuscriptPaths(summary.Chapters[i].Path, summary.Chapters[j].Path) < 0
	})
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
	ch.Volume, ch.VolumePath = chapterVolume(relPath)
	parts := strings.Split(relPath, "/")
	for i := 1; i < len(parts)-1; i++ {
		ch.Ancestors = append(ch.Ancestors, ManuscriptNode{
			Path: strings.Join(parts[:i+1], "/"), Title: manuscriptDisplayTitle(parts[i]), Directory: true,
		})
	}
	return ch
}

func (s *Service) documentPreview(relPath, fallbackTitle string) *DocumentPreview {
	absPath := filepath.Join(s.workspace, filepath.FromSlash(relPath))
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return nil
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil
	}
	content := string(data)
	return &DocumentPreview{
		Path: relPath, Title: documentTitle(content, fallbackTitle, relPath),
		Excerpt: documentExcerpt(content), Words: countWritingWords(content),
		UpdatedAt: info.ModTime().UTC().Format(time.RFC3339),
	}
}

func (s *Service) chapterPlanPreviews() []DocumentPreview {
	root := filepath.Join(s.workspace, "setting", "chapter-groups")
	if _, err := os.Stat(root); err != nil {
		return []DocumentPreview{}
	}
	previews := []DocumentPreview{}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := entry.Name()
		if name != "." && strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !isChapterTextFile(name) {
			return nil
		}
		if rel, relErr := filepath.Rel(s.workspace, path); relErr == nil {
			if p := s.documentPreview(filepath.ToSlash(rel), groupDisplayTitle(name)); p != nil {
				previews = append(previews, *p)
			}
		}
		return nil
	})
	sort.Slice(previews, func(i, j int) bool {
		l, r := chapterPlanIndex(previews[i].Path), chapterPlanIndex(previews[j].Path)
		if l > 0 && r > 0 && l != r {
			return l < r
		}
		return previews[i].Path < previews[j].Path
	})
	return previews
}

func isChapterTextFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".md" || ext == ".txt"
}

func groupDisplayTitle(name string) string {
	base := visibleNameBase(strings.TrimSuffix(name, filepath.Ext(name)))
	m := groupNamePattern.FindStringSubmatch(base)
	if len(m) == 0 {
		return displayNameFromFilenameBase(base)
	}
	if title := strings.Trim(m[2], "-_ "); title != "" {
		return m[1] + " " + title
	}
	return "第" + m[1] + "组细纲"
}

func chapterPlanIndex(path string) int {
	name := filepath.Base(path)
	if m := groupNamePattern.FindStringSubmatch(strings.TrimSuffix(name, filepath.Ext(name))); len(m) > 0 {
		return parsePositiveInt(m[1])
	}
	return 0
}

func chapterVolume(relPath string) (string, string) {
	parts := strings.Split(strings.TrimPrefix(relPath, "chapters/"), "/")
	if len(parts) <= 1 || strings.TrimSpace(parts[0]) == "" {
		return "未分卷", "chapters"
	}
	vol := strings.TrimSpace(parts[0])
	return displayNameFromFilenameBase(visibleNameBase(vol)), filepath.ToSlash(filepath.Join("chapters", filepath.FromSlash(vol)))
}

func documentTitle(content, fallbackTitle, relPath string) string {
	for _, line := range strings.Split(content, "\n") {
		if text := strings.TrimSpace(line); strings.HasPrefix(text, "#") {
			if title := strings.TrimSpace(strings.TrimLeft(text, "#")); title != "" {
				return title
			}
		}
	}
	return firstNonEmptyText(fallbackTitle, strings.TrimSuffix(filepath.Base(relPath), filepath.Ext(relPath)))
}

func documentExcerpt(content string) string {
	var lines []string
	for _, line := range strings.Split(content, "\n") {
		text := strings.TrimSpace(line)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if text = strings.TrimSpace(strings.TrimLeft(text, "-*+> \t")); text != "" {
			lines = append(lines, text)
			if len(lines) >= 2 {
				break
			}
		}
	}
	text := strings.Join(lines, " / ")
	if runes := []rune(text); len(runes) > 120 {
		return string(runes[:120]) + "…"
	}
	return text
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
	if strings.TrimSpace(relPath) == "" {
		return errors.New("章节路径不能为空")
	}
	absPath, err := SafePath(s.workspace, relPath)
	if err != nil {
		return err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.New("章节路径不能是目录")
	}
	if !isChapterTextFile(info.Name()) {
		return errors.New("仅支持 md/txt 章节文件")
	}
	rel, err := filepath.Rel(s.workspace, absPath)
	if err != nil {
		return err
	}
	normalized := filepath.ToSlash(rel)
	if normalized == "chapters" || !strings.HasPrefix(normalized, "chapters/") {
		return errors.New("只能确认 chapters/ 下的章节")
	}
	store, err := s.readChapterStatusStore()
	if err != nil {
		return err
	}
	if confirmed {
		store.Chapters[normalized] = true
	} else {
		delete(store.Chapters, normalized)
	}
	if err := s.writeChapterStatusStore(store); err != nil {
		return err
	}
	s.InvalidateSummary([]string{normalized}, false)
	return nil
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
	if store.Version == 0 {
		store.Version = 1
	}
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

func chapterStatus(words int, confirmed bool) string {
	if words == 0 {
		return "空章"
	}
	if confirmed {
		return "成章"
	}
	return "初稿"
}

func (s *State) InvalidateChapterPaths(_ []string, resync bool) {
	if s == nil || !resync {
		return
	}
	s.chapterPathMu.Lock()
	s.chapterPathDirty = true
	s.chapterPathMu.Unlock()
}

func (s *State) chapterPaths() []chapterPathEntry {
	if s == nil {
		return nil
	}
	s.chapterPathMu.Lock()
	defer s.chapterPathMu.Unlock()
	unchanged := !s.chapterPathDirty && len(s.chapterPathDirectories) > 0
	if unchanged {
		for path, expected := range s.chapterPathDirectories {
			if cur, err := readChapterDirectory(path); err != nil || !slices.Equal(cur, expected) {
				unchanged = false
				break
			}
		}
	}
	if unchanged {
		return append([]chapterPathEntry(nil), s.chapterPathEntries...)
	}
	var entries []chapterPathEntry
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
				entries = append(entries, chapterPathEntry{Path: filepath.ToSlash(rel)})
			}
		}
	}
	scan(filepath.Join(s.workspace, "chapters"))
	sort.Slice(entries, func(i, j int) bool { return CompareManuscriptPaths(entries[i].Path, entries[j].Path) < 0 })
	s.chapterPathEntries, s.chapterPathDirectories, s.chapterPathDirty = entries, dirs, false
	return append([]chapterPathEntry(nil), entries...)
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
