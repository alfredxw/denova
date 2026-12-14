package book

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"denova/internal/revisionfile"
	workspacelayout "denova/internal/workspace"
)

const (
	IdeasFileName              = "ideas.md"
	LegacyBrainstormFileName   = "brainstorm.md"
	CharacterStatesFileName    = "character-states.md"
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

type State struct {
	workspace              string
	chapterPathMu          sync.Mutex
	chapterPathDirty       bool
	chapterPathEntries     []chapterPathEntry
	chapterPathDirectories map[string][]chapterDirectoryEntry
}

func NewState(workspace string) *State { return &State{workspace: workspace, chapterPathDirty: true} }

func (s *State) Workspace() string       { return s.workspace }
func (s *State) NovaDir() string         { return workspacelayout.Dir(s.workspace) }
func (s *State) SessionDir() string      { return workspacelayout.Path(s.workspace, "sessions") }
func (s *State) BackupDir() string       { return workspacelayout.Path(s.workspace, "backups") }
func (s *State) SettingDir() string      { return filepath.Join(s.workspace, "setting") }
func (s *State) LoreDir() string         { return filepath.Join(s.SettingDir(), "lore") }
func (s *State) ChapterGroupDir() string { return filepath.Join(s.SettingDir(), "chapter-groups") }
func (s *State) IdeasPath() string       { return filepath.Join(s.workspace, IdeasFileName) }

func (s *State) InitWorkspace() error {
	for _, dir := range []string{s.NovaDir(), s.LoreDir(), s.SettingDir(), s.ChapterGroupDir(), filepath.Join(s.workspace, "chapters")} {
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
		if _, err := os.Stat(filepath.Join(s.SettingDir(), name)); err == nil {
			return true
		}
	}
	items, err := lore.NewStore(s.workspace).List()
	return err == nil && len(items) > 0
}

func (s *State) ensureIdeasFile() error {
	ideasPath := s.IdeasPath()
	if _, err := os.Stat(ideasPath); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查 %s 失败: %w", IdeasFileName, err)
	}
	legacyPath := filepath.Join(s.workspace, LegacyBrainstormFileName)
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
		canonical := bytes.ReplaceAll(current.Content, []byte("\r\n"), []byte("\n"))
		if revisionfile.Revision(canonical) != "sha256:f7751f17a30b5819fc0ed2d88345dddb4e3af53ce808ef70617041666f3eaf04" {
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

type BookMeta struct {
	Title       string `json:"title"`
	Author      string `json:"author"`
	Description string `json:"description"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

func (s *State) ReadBookMeta() BookMeta { return ReadBookMetaFromDir(s.workspace) }

func (s *State) WriteBookMeta(meta BookMeta) error {
	now := time.Now().Format(time.RFC3339)
	if meta.CreatedAt == "" {
		meta.CreatedAt = now
	}
	meta.UpdatedAt = now
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 book.json 失败: %w", err)
	}
	if err := os.WriteFile(filepath.Join(s.workspace, "book.json"), data, 0o644); err != nil {
		return fmt.Errorf("写入 book.json 失败: %w", err)
	}
	return nil
}

func ReadBookMetaFromDir(dir string) BookMeta {
	data, err := os.ReadFile(filepath.Join(dir, "book.json"))
	if err != nil {
		return BookMeta{Title: filepath.Base(dir)}
	}
	var meta BookMeta
	if json.Unmarshal(data, &meta) != nil {
		return BookMeta{Title: filepath.Base(dir)}
	}
	return meta
}

type WorkspaceContext struct {
	Stable  string
	Dynamic string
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
		fmt.Fprintf(&sb, "## %s\n\n", title)
		sb.WriteString("Source: current book workspace snapshot. Entries are workspace-relative discovery paths only; file contents are intentionally omitted. Use `read` for known files, `glob` to discover additional paths, and `grep` for targeted searches. Read only the sources required by the current request and writing workflow. A path's presence does not prove that its file is non-empty or finalized.\n")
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
		out := make([]ctxPath, 0, len(paths))
		for _, p := range paths {
			out = append(out, ctxPath{purpose, p})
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
	if structure, err := ReadChapterStructure(s.workspace); err == nil && (dynamic != "" || structureErr == nil) {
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
	info, err := os.Stat(s.IdeasPath())
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	tmpl := []byte(IdeasTemplate)
	if info.Size() != int64(len(tmpl)) {
		return true
	}
	data, err := os.ReadFile(s.IdeasPath())
	if err != nil {
		return false
	}
	content := bytes.TrimSpace(data)
	return len(content) > 0 && !bytes.Equal(content, bytes.TrimSpace(tmpl))
}

func (s *State) hasNonEmptyFile(rel string) bool {
	info, err := os.Stat(filepath.Join(s.workspace, filepath.FromSlash(rel)))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func (s *State) recentChapterGroupPaths(limit int) []string {
	entries, err := os.ReadDir(s.ChapterGroupDir())
	if err != nil {
		return nil
	}
	var paths []string
	for _, e := range entries {
		if name := e.Name(); !e.IsDir() && !strings.HasPrefix(name, ".") && isChapterTextFile(name) {
			paths = append(paths, filepath.ToSlash(filepath.Join("setting", "chapter-groups", name)))
		}
	}
	sort.Strings(paths)
	if limit > 0 && len(paths) > limit {
		return paths[len(paths)-limit:]
	}
	return paths
}

func (s *State) recentChapterPaths(limit int) []string {
	entries := s.chapterPaths()
	paths := make([]string, 0, len(entries))
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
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
