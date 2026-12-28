package book

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"denova/internal/book/lore"
	"denova/internal/book/versions"
	"denova/internal/portablepath"
	"denova/internal/revisionfile"
	workspacelayout "denova/internal/workspace"
	workspacefs "denova/internal/workspace/fs"
)

const (
	AgentInstructionsFileName         = "AGENTS.md"
	CreatorFileName                   = "CREATOR.md"
	CreatorInstructionsHeading        = "# Creative instructions"
	IdeasFileName                     = "ideas.md"
	LegacyBrainstormFileName          = "brainstorm.md"
	CharacterStatesFileName           = "character-states.md"
	workspaceContextChapterGroupLimit = 2
	workspaceContextChapterLimit      = 12

	DefaultTimedVersionIntervalMinutes = versions.DefaultTimedVersionIntervalMinutes
	DefaultAutoVersionRetention        = versions.DefaultAutoVersionRetention
	DefaultTurnSnapshotRetention       = versions.DefaultTurnSnapshotRetention
	MaxVersionFileBytes                = versions.MaxVersionFileBytes
	VersionSourceManual                = versions.VersionSourceManual
	VersionSourceTimer                 = versions.VersionSourceTimer
	VersionSourceAgent                 = versions.VersionSourceAgent
	VersionSourceRollbackBackup        = versions.VersionSourceRollbackBackup
	VersionSourceTurn                  = versions.VersionSourceTurn
	VersionRestoreScopeWorkspace       = versions.VersionRestoreScopeWorkspace
	VersionRestoreScopePaths           = versions.VersionRestoreScopePaths
	VersionDiffComparisonWorkspace     = versions.VersionDiffComparisonWorkspace
	VersionDiffComparisonParent        = versions.VersionDiffComparisonParent
	VersionDiffComparisonRange         = versions.VersionDiffComparisonRange
)

var (
	ErrVersionNotFound = versions.ErrVersionNotFound
	ErrVersionClean    = versions.ErrVersionClean
	ErrVersionClosed   = versions.ErrVersionClosed
)

type (
	SnapshotFileStat      = versions.SnapshotFileStat
	SnapshotFilter        = versions.SnapshotFilter
	TurnCheckpointHandle  = versions.TurnCheckpointHandle
	VersionEntry          = versions.VersionEntry
	VersionStatus         = versions.VersionStatus
	VersionAutoInfo       = versions.VersionAutoInfo
	VersionChange         = versions.VersionChange
	VersionCommandResult  = versions.VersionCommandResult
	VersionRestorePlan    = versions.VersionRestorePlan
	VersionRestoreResult  = versions.VersionRestoreResult
	VersionRestoreChange  = versions.VersionRestoreChange
	VersionDiffComparison = versions.VersionDiffComparison
	VersionDiff           = versions.VersionDiff
	VersionFileDiff       = versions.VersionFileDiff
	VersionDiffOptions    = versions.VersionDiffOptions
	VersionAutoSettings   = versions.VersionAutoSettings
	VersionAutoResult     = versions.VersionAutoResult
	VersionService        = versions.Service
)

func NewVersionService(workspace, repository string) *VersionService {
	return versions.NewService(workspace, repository)
}
func DefaultVersionAutoSettings() VersionAutoSettings { return versions.DefaultAutoSettings() }

// ProjectInstructionsContent is the shared instruction envelope used for context
// injection and import capacity checks. It never truncates user instructions.
func ProjectInstructionsContent(heading, raw string) string {
	return heading + "\n\n" + strings.TrimSpace(raw) + "\n\nA later explicit user request takes precedence."
}

const IdeasTemplate = `# 灵感

<!--
  这是作品的创作灵感与方向指引文件。
  你和 Denova 讨论新书设定时，阶段性结论、待确认问题、取舍理由和核心方向会整理到这里，方便统一查看。
  后续生成大纲、调整方向或进行重大设定变更时，Denova 会优先参考本文件；普通续写不会无界注入全文。
-->

## 当前方向
（一句话说明这本书想写成什么）

## 核心卖点
（这本书最吸引人的地方）

## 作品信息
- 类型：（如：都市悬疑 / 玄幻仙侠 / 科幻硬核 / 言情甜文）
- 目标读者：（如：男频 / 女频 / 通用）
- 整体基调：（如：暗黑压抑 / 热血燃向 / 温馨治愈）

## 金手指 / 独特设定
（区别于同类作品的钩子，可以去掉）

## 其他要求
（阶段性结论、待确认问题、重要取舍理由）

## 参考作品
（"类似 XX + YY 的感觉"，用来对齐风格期待）
`

const CreatorTemplate = `# 创作者指令
## 创作约束

- 正确体现角色，不得反复出现角色沉默不语等低互动情况。
- 旁白中用你指代玩家角色。
- 角色设定中的{{user}}指代主角或玩家角色名称，正文中需要用主角名称或对手角色习惯的称呼替换。
- 角色设定中的{{char}}指代角色设定对应的角色名称，正文中需要用角色名称或对手角色习惯的称呼替换。

## 禁止内容 必须遵守
- 所有NPC不存在全知视角，不能凭空知道除亲眼所见、亲耳所闻、逻辑推理之外的信息，只能通过自己的感官、经历与逻辑判断了解信息
- 不要出现说教性质的旁白；避免使用任何小标题、列表格式、表格和尽管面临诸多挑战这类套路句式。
- 采用紧凑、自然的高质量小说写作表达，避免多余的修饰词，解释，咨询腔和鸡汤腔

## 写作风格
- 参考比较优秀的小说作品，保持一致的风格和质量。
- 第三人称视角

## 其他要求
- （自定义）
`

// --- Book metadata & MetaStore ---

type BookMeta struct {
	Title       string `json:"title"`
	Author      string `json:"author"`
	Description string `json:"description"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type StoredMeta struct {
	Path string `json:"path"`
	BookMeta
}

type MetaStore struct{ dataRoot, legacyDir string }

func NewMetaStore(denovaDir string) *MetaStore {
	return &MetaStore{dataRoot: denovaDir, legacyDir: filepath.Join(denovaDir, "book_meta")}
}

func readBookMetaFromDir(dir string) BookMeta {
	var meta BookMeta
	if data, err := os.ReadFile(filepath.Join(dir, "book.json")); err == nil && json.Unmarshal(data, &meta) == nil {
		return meta
	}
	return BookMeta{Title: filepath.Base(dir)}
}

type cachedBookMeta struct {
	raw  []byte
	meta BookMeta
}

var (
	bookMetaCacheMu sync.RWMutex
	bookMetaCache   = map[string]cachedBookMeta{}
)

func (s *MetaStore) Read(contentRoot, stateRoot string) (BookMeta, error) {
	metaPath := filepath.Join(stateRoot, "meta.json")
	if data, err := os.ReadFile(metaPath); err == nil {
		bookMetaCacheMu.RLock()
		cached, hit := bookMetaCache[metaPath]
		bookMetaCacheMu.RUnlock()
		if hit && bytes.Equal(data, cached.raw) {
			return cached.meta, nil
		}
		var meta BookMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			return BookMeta{}, fmt.Errorf("decode Book metadata: %w", err)
		}
		bookMetaCacheMu.Lock()
		if len(bookMetaCache) >= 256 {
			clear(bookMetaCache)
		}
		bookMetaCache[metaPath] = cachedBookMeta{raw: data, meta: meta}
		bookMetaCacheMu.Unlock()
		return meta, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return BookMeta{}, fmt.Errorf("read Book metadata: %w", err)
	}
	if err := s.MigrateLegacy(contentRoot, stateRoot); err != nil {
		return BookMeta{}, err
	}
	data, err := os.ReadFile(metaPath)
	if errors.Is(err, os.ErrNotExist) {
		return readBookMetaFromDir(contentRoot), nil
	}
	if err != nil {
		return BookMeta{}, fmt.Errorf("read Book metadata: %w", err)
	}
	var meta BookMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return BookMeta{}, fmt.Errorf("decode Book metadata: %w", err)
	}
	bookMetaCacheMu.Lock()
	if len(bookMetaCache) >= 256 {
		clear(bookMetaCache)
	}
	bookMetaCache[metaPath] = cachedBookMeta{raw: data, meta: meta}
	bookMetaCacheMu.Unlock()
	return meta, nil
}

func (s *MetaStore) Write(contentRoot, stateRoot string, meta BookMeta) (BookMeta, error) {
	now := time.Now().Format(time.RFC3339)
	if meta.CreatedAt == "" {
		if existing, err := s.Read(contentRoot, stateRoot); err == nil && existing.CreatedAt != "" {
			meta.CreatedAt = existing.CreatedAt
		} else {
			meta.CreatedAt = now
		}
	}
	meta.UpdatedAt = now
	if meta.Title == "" {
		meta.Title = filepath.Base(contentRoot)
	}
	return meta, s.write(stateRoot, meta)
}

func (s *MetaStore) MigrateLegacy(contentRoot, stateRoot string) error {
	if err := portablepath.CheckPath(stateRoot, "meta.json"); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "meta.json")); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	meta, found, err := s.findLegacy(contentRoot)
	if err != nil {
		return err
	}
	if !found {
		if err := portablepath.CheckPath(contentRoot, "book.json"); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(contentRoot, "book.json")); err == nil {
			meta, found = readBookMetaFromDir(contentRoot), true
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if !found {
		return nil
	}
	return s.write(stateRoot, meta)
}

func (s *MetaStore) findLegacy(contentRoot string) (BookMeta, bool, error) {
	abs, err := filepath.Abs(contentRoot)
	if err != nil {
		return BookMeta{}, false, err
	}
	digest := sha256.Sum256([]byte(abs))
	legacyPath := filepath.Join(s.legacyDir, hex.EncodeToString(digest[:])+".json")
	rel, err := filepath.Rel(s.dataRoot, legacyPath)
	if err != nil {
		return BookMeta{}, false, err
	}
	if err := portablepath.CheckPath(s.dataRoot, filepath.ToSlash(rel)); err != nil {
		return BookMeta{}, false, err
	}
	if data, err := os.ReadFile(legacyPath); err == nil {
		var stored StoredMeta
		if err := json.Unmarshal(data, &stored); err != nil {
			return BookMeta{}, false, fmt.Errorf("decode v0.3.3 Book metadata: %w", err)
		}
		return stored.BookMeta, true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return BookMeta{}, false, err
	}
	entries, err := os.ReadDir(s.legacyDir)
	if errors.Is(err, os.ErrNotExist) {
		return BookMeta{}, false, nil
	}
	if err != nil {
		return BookMeta{}, false, err
	}
	var matched *BookMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		if err := portablepath.CheckPath(s.legacyDir, e.Name()); err != nil {
			return BookMeta{}, false, err
		}
		data, err := os.ReadFile(filepath.Join(s.legacyDir, e.Name()))
		if err != nil {
			return BookMeta{}, false, err
		}
		var stored StoredMeta
		if json.Unmarshal(data, &stored) != nil || !s.legacyOwnerMatches(stored.Path, abs) {
			continue
		}
		if matched != nil {
			return BookMeta{}, false, fmt.Errorf("multiple v0.3.3 metadata records match Book %s", contentRoot)
		}
		v := stored.BookMeta
		matched = &v
	}
	if matched == nil {
		return BookMeta{}, false, nil
	}
	return *matched, true, nil
}

func (s *MetaStore) legacyOwnerMatches(legacyPath, contentRoot string) bool {
	if legacyPath = strings.TrimSpace(legacyPath); legacyPath == "" {
		return false
	}
	if filepath.IsAbs(legacyPath) && strings.EqualFold(filepath.Clean(legacyPath), filepath.Clean(contentRoot)) {
		return true
	}
	rel, err := filepath.Rel(s.dataRoot, contentRoot)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
		strings.HasSuffix(strings.ToLower(strings.ReplaceAll(legacyPath, `\`, "/")), strings.ToLower("/"+filepath.ToSlash(rel)))
}

func (s *MetaStore) write(stateRoot string, meta BookMeta) error {
	if err := portablepath.CheckPath(stateRoot, "meta.json"); err != nil {
		return err
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("encode Book metadata: %w", err)
	}
	_, err = revisionfile.ReplaceIfRevision(context.Background(), filepath.Join(stateRoot, "meta.json"), "", append(data, '\n'), revisionfile.Options{FileMode: 0o600})
	return err
}

// --- Book workspace State & context projection ---

type State struct {
	workspace              string
	chapterPathMu          sync.Mutex
	chapterPathDirty       bool
	chapterPathEntries     []string
	chapterPathDirectories map[string][]chapterDirectoryEntry
}

type WorkspaceContext struct{ Stable, Dynamic string }

func NewState(workspace string) *State { return &State{workspace: workspace, chapterPathDirty: true} }
func (s *State) Workspace() string     { return s.workspace }
func (s *State) SessionDir() string    { return workspacelayout.Path(s.workspace, "sessions") }

func (s *State) InitWorkspace() error {
	settingDir := filepath.Join(s.workspace, "setting")
	for _, dir := range []string{
		workspacelayout.Dir(s.workspace), filepath.Join(settingDir, "lore"),
		settingDir, filepath.Join(settingDir, "chapter-groups"), filepath.Join(s.workspace, "chapters"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建目录 %s 失败: %w", dir, err)
		}
	}
	if err := s.ensureIdeasFile(); err != nil {
		return err
	}
	if err := ensureCreatorTemplate(s.workspace); err != nil {
		return err
	}
	if err := lore.NewStore(s.workspace).Ensure(); err != nil {
		return fmt.Errorf("初始化资料库失败: %w", err)
	}
	return nil
}

func (s *State) HasState() bool {
	if s == nil {
		return false
	}
	for _, name := range []string{"outline.md", "progress.md", CharacterStatesFileName} {
		if _, err := os.Stat(filepath.Join(s.workspace, "setting", name)); err == nil {
			return true
		}
	}
	has, err := lore.NewStore(s.workspace).HasItems()
	return err == nil && has
}

func (s *State) ensureIdeasFile() error {
	ideasPath, legacyPath := filepath.Join(s.workspace, IdeasFileName), filepath.Join(s.workspace, LegacyBrainstormFileName)
	if _, err := os.Stat(ideasPath); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查 %s 失败: %w", IdeasFileName, err)
	}
	if _, err := os.Stat(legacyPath); err == nil {
		if err := os.Rename(legacyPath, ideasPath); err != nil {
			return fmt.Errorf("迁移 %s 到 %s 失败: %w", LegacyBrainstormFileName, IdeasFileName, err)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查 %s 失败: %w", LegacyBrainstormFileName, err)
	}
	if err := os.WriteFile(ideasPath, []byte(IdeasTemplate), 0o644); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", IdeasFileName, err)
	}
	return nil
}

func ensureCreatorTemplate(workspace string) error {
	path := filepath.Join(workspace, CreatorFileName)
	backupPath, migrated := path+".v0.4.4.bak", false
	_, err := revisionfile.Mutate(context.Background(), path, revisionfile.Options{}, func(current revisionfile.Snapshot) ([]byte, error) {
		if !current.Exists {
			return []byte(CreatorTemplate), nil
		}
		if revisionfile.Revision(bytes.ReplaceAll(current.Content, []byte("\r\n"), []byte("\n"))) != "sha256:f7751f17a30b5819fc0ed2d88345dddb4e3af53ce808ef70617041666f3eaf04" {
			return current.Content, nil
		}
		if _, err := revisionfile.Mutate(context.Background(), backupPath, revisionfile.Options{FileMode: 0o600}, func(backup revisionfile.Snapshot) ([]byte, error) {
			if backup.Exists && !bytes.Equal(backup.Content, current.Content) {
				return nil, fmt.Errorf("creator migration backup differs from the original: %s", backupPath)
			}
			return current.Content, nil
		}); err != nil {
			return nil, fmt.Errorf("preserve released creator instructions: %w", err)
		}
		migrated = true
		return []byte(CreatorTemplate), nil
	})
	if err != nil {
		return fmt.Errorf("initialize creator instructions: %w", err)
	}
	if migrated {
		slog.Info("Replaced released default creator instructions after preserving the original", "path", path, "backup", backupPath)
	}
	return nil
}

func (c WorkspaceContext) Markdown() string {
	return strings.TrimSpace(strings.Join(nonEmptyContextValues(c.Stable, c.Dynamic), "\n\n"))
}

func (s *State) WorkspaceContext() WorkspaceContext {
	if s == nil {
		return WorkspaceContext{}
	}
	type ctxPath struct{ purpose, path string }
	type ctxSection struct {
		title string
		paths []ctxPath
	}
	render := func(title string, sections []ctxSection) string {
		count := 0
		for _, sec := range sections {
			count += len(sec.paths)
		}
		if count == 0 {
			return ""
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "## %s\n\nSource: current book workspace snapshot. Entries are workspace-relative discovery paths only; file contents are intentionally omitted. Use `read` for known files, `glob` to discover additional paths, and `grep` for targeted searches. Read only the sources required by the current request and writing workflow. A path's presence does not prove that its file is non-empty or finalized.\n", title)
		for _, sec := range sections {
			if len(sec.paths) == 0 {
				continue
			}
			fmt.Fprintf(&sb, "\n### %s\n\n", sec.title)
			for _, p := range sec.paths {
				fmt.Fprintf(&sb, "- %s: %s\n", p.purpose, strconv.Quote(filepath.ToSlash(p.path)))
			}
		}
		return strings.TrimSpace(sb.String())
	}
	wrap := func(purpose string, paths []string) []ctxPath {
		out := make([]ctxPath, len(paths))
		for i, p := range paths {
			out[i] = ctxPath{purpose, p}
		}
		return out
	}

	var stableFiles, dynamicFiles []ctxPath
	if s.hasMeaningfulIdeas() {
		stableFiles = append(stableFiles, ctxPath{"Creative ideas and current direction", IdeasFileName})
	}
	if s.hasNonEmptyFile("setting/outline.md") {
		stableFiles = append(stableFiles, ctxPath{"Long-term outline", "setting/outline.md"})
	}
	if s.hasNonEmptyFile("setting/progress.md") {
		dynamicFiles = append(dynamicFiles, ctxPath{"Established writing progress", "setting/progress.md"})
	}
	if s.hasNonEmptyFile("setting/" + CharacterStatesFileName) {
		dynamicFiles = append(dynamicFiles, ctxPath{"Current character continuity state", "setting/" + CharacterStatesFileName})
	}

	stable := render("Workspace Source Index", []ctxSection{{"Canonical writing files", stableFiles}})
	loreCtx, err := lore.NewStore(s.workspace).ProgressiveContextMarkdown()
	if err != nil {
		slog.Error("[lore] workspace index context unavailable", "error", err)
		loreCtx = "## Lore Index unavailable\n\nDo not assume setting coverage. Read needed canon with Lore tools before proceeding."
	}
	if loreCtx = strings.TrimSpace(loreCtx); loreCtx != "" {
		stable = strings.TrimSpace(strings.Join(nonEmptyContextValues(stable, loreCtx), "\n\n"))
	}

	dynamic := render("Current Writing Source Index", []ctxSection{
		{"Current writing state", dynamicFiles},
		{"Recent chapter-group plans", wrap("Chapter-group plan", s.recentChapterGroupPaths(workspaceContextChapterGroupLimit))},
		{"Recent chapter paths", wrap("Chapter path", s.recentChapterPaths(workspaceContextChapterLimit))},
	})
	_, structureErr := os.Stat(filepath.Join(s.workspace, structureFile))
	if structure, err := readChapterStructure(s.workspace); err == nil && (dynamic != "" || structureErr == nil) {
		layout := "chapters/ch00001-Title.md"
		if structure == StructureVolumes {
			layout = "chapters/v00001-Volume/ch00001-Title.md"
		} else if structure == StructureSections {
			layout = "chapters/v00001-Volume/ch00001-Chapter/s00001-Section.md"
		}
		dynamic += "\n\nManuscript structure: " + string(structure) + ". Write prose only at the deepest level. Example path: " + layout + ". Preserve numeric filename prefixes for reading order. Use the chapter-structure controls for structure changes; do not rewrite chapters/.structure.json to reorganize existing prose."
	}
	return WorkspaceContext{Stable: stable, Dynamic: dynamic}
}

func (s *State) hasMeaningfulIdeas() bool {
	p := filepath.Join(s.workspace, IdeasFileName)
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	if info.Size() != int64(len(IdeasTemplate)) {
		return true
	}
	data, err := os.ReadFile(p)
	return err == nil && len(bytes.TrimSpace(data)) > 0 && !bytes.Equal(bytes.TrimSpace(data), bytes.TrimSpace([]byte(IdeasTemplate)))
}

func (s *State) hasNonEmptyFile(rel string) bool {
	info, err := os.Stat(filepath.Join(s.workspace, filepath.FromSlash(rel)))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func (s *State) recentChapterGroupPaths(limit int) []string {
	entries, err := os.ReadDir(filepath.Join(s.workspace, "setting", "chapter-groups"))
	if err != nil {
		return nil
	}
	var paths []string
	for _, e := range entries {
		if name := e.Name(); !e.IsDir() && !strings.HasPrefix(name, ".") && isChapterTextFile(name) {
			paths = append(paths, "setting/chapter-groups/"+name)
		}
	}
	sort.Strings(paths)
	if limit > 0 && len(paths) > limit {
		return paths[len(paths)-limit:]
	}
	return paths
}

func (s *State) recentChapterPaths(limit int) []string {
	paths := s.chapterPaths()
	if limit > 0 && len(paths) > limit {
		return paths[len(paths)-limit:]
	}
	return paths
}

func nonEmptyContextValues(values ...string) []string {
	var out []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// --- Book file Service ---

type FileNode struct {
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Children []*FileNode `json:"children,omitempty"`
}

type cachedDocumentPreview struct {
	Stamp         chapterFileStamp
	FallbackTitle string
	Preview       DocumentPreview
}

type Service struct {
	workspace           string
	summaryMu           sync.Mutex
	chapters            map[string]cachedChapterSummary
	previews            map[string]cachedDocumentPreview
	invalidatedChapters map[string]struct{}
}

func NewService(workspace string) *Service {
	return &Service{
		workspace:           workspace,
		chapters:            map[string]cachedChapterSummary{},
		previews:            map[string]cachedDocumentPreview{},
		invalidatedChapters: map[string]struct{}{},
	}
}

func (s *Service) Workspace() string          { return s.workspace }
func (s *Service) Tree() ([]*FileNode, error) { return buildFileTree(s.workspace) }

func (s *Service) readBytes(relPath string) ([]byte, error) {
	absPath, err := SafePath(s.workspace, relPath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, errors.New("路径是目录而非文件")
	}
	return os.ReadFile(absPath)
}

func (s *Service) ReadFile(relPath string) (string, error) {
	data, err := s.readBytes(relPath)
	return string(data), err
}

func (s *Service) FileRevision(relPath string) (string, error) {
	data, err := s.readBytes(relPath)
	if err != nil {
		return "", err
	}
	return workspacefs.Revision(data), nil
}

func (s *Service) WriteFile(relPath, content string) error {
	return s.WriteBinaryFile(relPath, []byte(content))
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
	if absPath, err = filepath.Abs(absPath); err != nil {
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
	toRel := filepath.ToSlash(filepath.Join(filepath.Dir(relPath), newName))
	from, to, err := s.safePair(relPath, toRel)
	if err != nil {
		return "", err
	}
	if err := os.Rename(from, to); err != nil {
		return "", err
	}
	s.InvalidateSummary([]string{relPath, toRel}, false)
	return toRel, nil
}

func (s *Service) Copy(fromRel, toRel string) error {
	from, to, err := s.safePair(fromRel, toRel)
	if err != nil {
		return err
	}
	if err := copyPath(from, to); err != nil {
		return err
	}
	s.InvalidateSummary([]string{toRel}, false)
	return nil
}

func (s *Service) Move(fromRel, toRel string) error {
	from, to, err := s.safePair(fromRel, toRel)
	if err != nil {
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

func (s *Service) safePair(fromRel, toRel string) (string, string, error) {
	from, err := SafePath(s.workspace, fromRel)
	if err != nil {
		return "", "", err
	}
	to, err := SafePath(s.workspace, toRel)
	if err != nil {
		return "", "", err
	}
	return from, to, ensureNotExists(to)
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
		s.chapters, s.previews, s.invalidatedChapters = map[string]cachedChapterSummary{}, map[string]cachedDocumentPreview{}, map[string]struct{}{}
		return
	}
	for _, p := range paths {
		p = filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
		if p == "chapters" || strings.HasPrefix(p, "chapters/") {
			s.invalidatedChapters[p] = struct{}{}
		}
		delete(s.previews, p)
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

func buildFileTree(dir string) ([]*FileNode, error) {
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
			if children, err := buildFileTree(filepath.Join(dir, name)); err == nil {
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

func copyPath(from, to string) error {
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
		_, cerr := io.Copy(dst, src)
		return errors.Join(cerr, dst.Close())
	}
	if err := os.MkdirAll(to, info.Mode()); err != nil {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".") {
			if err := copyPath(filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())); err != nil {
				return fmt.Errorf("%s: %w", entry.Name(), err)
			}
		}
	}
	return nil
}
