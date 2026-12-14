package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"denova/internal/localfs"
	"denova/internal/revisionfile"
	"gopkg.in/yaml.v3"
)

const (
	librarySettingsFile        = ".denova-library.json"
	defaultSkillReferenceLines = 2000
)

type LibrarySettings struct {
	SharedEnabled bool            `json:"shared_enabled"`
	Disabled      map[string]bool `json:"disabled,omitempty"`
}

type Backend struct {
	dirs         []Directory
	agentKind    string
	overrides    map[string]bool
	explicitOnly bool
}

type record struct {
	skill     Skill
	summary   SkillSummary
	directory Directory
}

func NewBackend(dirs []Directory) *Backend { return &Backend{dirs: dedupeDirectories(dirs)} }

func NewAgentBackend(dirs []Directory, agentKind string, overrides map[string]bool) *Backend {
	return NewAgentBackendWithPolicy(dirs, agentKind, overrides, false)
}

func NewAgentBackendWithPolicy(dirs []Directory, agentKind string, overrides map[string]bool, explicitOnly bool) *Backend {
	var norm map[string]bool
	for k, v := range overrides {
		if k = strings.TrimSpace(k); k != "" {
			if norm == nil {
				norm = make(map[string]bool, len(overrides))
			}
			norm[k] = v
		}
	}
	return &Backend{dedupeDirectories(dirs), strings.TrimSpace(agentKind), norm, explicitOnly}
}

func (b *Backend) List(ctx context.Context) ([]FrontMatter, error) {
	recs := b.activeRecords(ctx)
	out := make([]FrontMatter, len(recs))
	for i, r := range recs {
		out[i] = r.skill.FrontMatter
	}
	return out, nil
}

func (b *Backend) Get(ctx context.Context, name string) (Skill, error) {
	for _, r := range b.activeRecords(ctx) {
		if r.skill.Name == name {
			return r.skill, nil
		}
	}
	return Skill{}, fmt.Errorf("skill not found: %s", name)
}

// ReadReference resolves skill://<name>/references/<path> against this Backend.
func (b *Backend) ReadReference(ctx context.Context, rawURI string, offset, limit int) (ReferenceRead, error) {
	if b == nil {
		return ReferenceRead{}, errors.New("skill reference backend is nil")
	}
	if err := ctx.Err(); err != nil {
		return ReferenceRead{}, err
	}
	name, refPath, canonicalURI, err := parseReferenceURI(rawURI)
	if err != nil {
		return ReferenceRead{}, err
	}
	var rec record
	found := false
	for _, r := range b.activeRecords(ctx) {
		if r.skill.Name == name {
			rec, found = r, true
			break
		}
	}
	if !found {
		return ReferenceRead{}, fmt.Errorf("skill is not available to this Agent: %s", name)
	}
	rel, err := safeSkillFilePath(refPath)
	if err != nil {
		return ReferenceRead{}, err
	}
	if rel == "references" || !strings.HasPrefix(rel, "references/") {
		return ReferenceRead{}, fmt.Errorf("skill reference must identify a file under references/: %s", rawURI)
	}
	root, err := openScopedSkillRoot(rec.directory, name)
	if err != nil {
		return ReferenceRead{}, err
	}
	defer root.Close()
	data, _, err := readUTF8SkillFile(root, rel, canonicalURI)
	if err != nil {
		return ReferenceRead{}, err
	}
	if offset <= 0 {
		offset = 1
	}
	if limit <= 0 {
		limit = defaultSkillReferenceLines
	}
	content, total := selectReferenceLines(string(data), offset, limit)
	return ReferenceRead{canonicalURI, content, offset, limit, total}, nil
}

func parseReferenceURI(rawURI string) (name, refPath, canonical string, err error) {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil {
		return "", "", "", fmt.Errorf("parse skill reference URI: %w", err)
	}
	if u.Scheme != "skill" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", "", errors.New("skill reference must use skill://<name>/references/<path>")
	}
	if err := ValidateName(u.Host); err != nil {
		return "", "", "", fmt.Errorf("invalid skill reference name: %w", err)
	}
	if strings.Contains(u.Path, "\\") {
		return "", "", "", errors.New("invalid skill reference path")
	}
	refPath = strings.TrimPrefix(u.Path, "/")
	cleaned := path.Clean(refPath)
	if cleaned == "." || cleaned == "references" || !strings.HasPrefix(cleaned, "references/") {
		return "", "", "", fmt.Errorf("skill reference must identify a file under references/: %s", rawURI)
	}
	if cleaned != refPath {
		return "", "", "", fmt.Errorf("skill reference path must be canonical: %s", rawURI)
	}
	return u.Host, cleaned, (&url.URL{Scheme: "skill", Host: u.Host, Path: "/" + cleaned}).String(), nil
}

func selectReferenceLines(content string, offset, limit int) (string, int) {
	if content == "" {
		return "", 0
	}
	lines := strings.SplitAfter(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	total, start := len(lines), max(0, offset-1)
	if start >= total {
		return "", total
	}
	end := total
	if limit > 0 {
		end = min(total, start+limit)
	}
	return strings.Join(lines[start:end], ""), total
}

// NewDirectories returns the canonical skill search path for Denova.
func NewDirectories(builtinDir, novaDir, workspace string) []Directory {
	dirs, settingsRoot := make([]Directory, 0, 4), ""
	if novaDir != "" {
		settingsRoot = filepath.Join(novaDir, "skills")
		if home, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, Directory{Scope: ScopeShared, Path: filepath.Join(home, ".agents", "skills"), settingsRoot: settingsRoot})
		}
	}
	if p := normalizePath(builtinDir); p != "" {
		dirs = append(dirs, Directory{Scope: ScopeBuiltin, Path: p, settingsRoot: settingsRoot})
	}
	if p := normalizePath(filepath.Join(novaDir, "skills")); novaDir != "" && p != "" {
		dirs = append(dirs, Directory{Scope: ScopeUser, Path: p, Writable: true, settingsRoot: settingsRoot})
	}
	if workspace != "" {
		if err := MigrateWorkspaceSkills(workspace); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[skills] migrate legacy workspace Skills failed workspace=%s err=%v", workspace, err))
		}
		if p := normalizePath(filepath.Join(workspace, "skills")); p != "" {
			dirs = append(dirs, Directory{Scope: ScopeWorkspace, Path: p, Writable: true, settingsRoot: p})
		}
	}
	return dirs
}

func SnapshotFor(ctx context.Context, dirs []Directory) (Snapshot, error) {
	dirs = dedupeDirectories(dirs)
	recs := loadRecords(ctx, dirs)
	active, summaries := activeRecordKeys(recs), make([]SkillSummary, len(recs))
	for i, r := range recs {
		r.summary.Active = active[recordKey(r)]
		summaries[i] = r.summary
	}
	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].Active != summaries[j].Active {
			return summaries[i].Active
		}
		if summaries[i].Name != summaries[j].Name {
			return summaries[i].Name < summaries[j].Name
		}
		return scopeRank(summaries[i].Scope) > scopeRank(summaries[j].Scope)
	})
	scopes, sharedEnabled := make([]ScopeInfo, len(dirs)), false
	for i, d := range dirs {
		scopes[i] = ScopeInfo{d.Scope, d.Path, d.Writable}
		if d.Scope == ScopeShared {
			sharedEnabled = !configureDirectory(ctx, d).disabled
		}
	}
	return Snapshot{scopes, summaries, sharedEnabled}, nil
}

func SetLibraryEnabled(ctx context.Context, dirs []Directory, scope Scope, name string, enabled bool) error {
	if _, dir, err := skillDirectory(dirs, scope, name); err != nil {
		return err
	} else {
		return editLibrarySettings(ctx, dir.settingsRoot, func(s *LibrarySettings) {
			if s.Disabled == nil {
				s.Disabled = map[string]bool{}
			}
			if key := string(scope) + ":" + name; enabled {
				delete(s.Disabled, key)
			} else {
				s.Disabled[key] = true
			}
		})
	}
}

func SetSharedEnabled(ctx context.Context, dirs []Directory, enabled bool) error {
	dir, err := directoryForScope(dirs, ScopeUser)
	if err != nil {
		return err
	}
	return editLibrarySettings(ctx, dir.Path, func(s *LibrarySettings) { s.SharedEnabled = enabled })
}

func readLibrarySettings(root string) (LibrarySettings, error) {
	var s LibrarySettings
	if root == "" {
		return s, nil
	}
	data, err := os.ReadFile(filepath.Join(root, librarySettingsFile))
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

func editLibrarySettings(ctx context.Context, root string, edit func(*LibrarySettings)) (err error) {
	if root == "" {
		return errors.New("Skill library settings directory is not configured")
	}
	release, err := localfs.AcquireLease(ctx, filepath.Join(root, ".denova-locks", "library.lock"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	s, err := readLibrarySettings(root)
	if err != nil {
		return err
	}
	edit(&s)
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return atomicPublishSkillFile(dir, librarySettingsFile, data, 0o600, false)
}

func configureDirectory(ctx context.Context, dir Directory) Directory {
	s, err := readLibrarySettings(dir.settingsRoot)
	if err != nil {
		slog.ErrorContext(ctx, "Read Skill library settings failed", "scope", dir.Scope, "error", err)
		dir.disabled = true
		return dir
	}
	dir.disabled, dir.disabledSkills = dir.Scope == ScopeShared && !s.SharedEnabled, s.Disabled
	return dir
}

func (b *Backend) activeRecords(ctx context.Context) []record {
	var enabled []Directory
	for _, d := range b.dirs {
		if !configureDirectory(ctx, d).disabled {
			enabled = append(enabled, d)
		}
	}
	byName := map[string]record{}
	for _, r := range loadRecords(ctx, enabled) {
		byName[r.skill.Name] = r
	}
	out := make([]record, 0, len(byName))
	for _, r := range byName {
		if r.summary.Enabled && skillAllowedForAgent(r, b.agentKind, b.overrides, b.explicitOnly) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].skill.Name < out[j].skill.Name })
	return out
}

func skillAllowedForAgent(rec record, agentKind string, overrides map[string]bool, explicitOnly bool) bool {
	if agentKind == "" {
		return true
	}
	if enabled, ok := overrides[rec.skill.Name]; ok {
		return enabled
	}
	if explicitOnly {
		return false
	}
	field := strings.TrimSpace(rec.skill.Agent)
	if field == "" {
		return true
	}
	for _, part := range strings.FieldsFunc(field, func(r rune) bool { return strings.ContainsRune(",; \n\t", r) }) {
		if part == "*" || strings.EqualFold(part, "all") || part == agentKind {
			return true
		}
	}
	return false
}

func loadRecords(ctx context.Context, dirs []Directory) []record {
	var recs []record
	for _, dir := range dedupeDirectories(dirs) {
		dir = configureDirectory(ctx, dir)
		entries, err := os.ReadDir(dir.Path)
		if err != nil {
			if !os.IsNotExist(err) {
				slog.ErrorContext(ctx, fmt.Sprintf("[skills] scan skill directory failed scope=%s path=%s err=%v", dir.Scope, dir.Path, err))
			}
			continue
		}
		for _, e := range entries {
			if ctx.Err() != nil {
				return recs
			}
			if strings.HasPrefix(e.Name(), ".") || (!e.IsDir() && !(dir.Scope == ScopeShared && e.Type()&os.ModeSymlink != 0)) {
				continue
			}
			p := filepath.Join(dir.Path, e.Name(), SkillFileName)
			snap, err := revisionfile.Read(ctx, p)
			if err != nil || !snap.Exists {
				if err != nil && !os.IsNotExist(err) {
					slog.ErrorContext(ctx, fmt.Sprintf("[skills] read skill failed scope=%s path=%s err=%v", dir.Scope, p, err))
				}
				continue
			}
			if rec, err := parseRecord(ctx, dir, p, string(snap.Content)); err != nil {
				slog.ErrorContext(ctx, fmt.Sprintf("[skills] parse skill failed scope=%s path=%s err=%v", dir.Scope, p, err))
			} else {
				recs = append(recs, rec)
			}
		}
	}
	return recs
}

func parseRecord(ctx context.Context, dir Directory, filePath, data string) (record, error) {
	if err := ctx.Err(); err != nil {
		return record{}, err
	}
	fmRaw, body, err := parseFrontmatter(data)
	if err != nil {
		return record{}, err
	}
	var fm FrontMatter
	if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
		return record{}, err
	}
	fm.Name, fm.Description = strings.TrimSpace(fm.Name), strings.TrimSpace(fm.Description)
	fm.Category, fm.Capabilities = normalizeCategory(fm.Category), uniqueTrimmed(fm.Capabilities)
	if dir.Scope == ScopeShared {
		fm.Agent = ""
	}
	if err := ValidateName(fm.Name); err != nil {
		return record{}, err
	}
	if fm.Description == "" {
		return record{}, errors.New("skill description is required")
	}
	updatedAt := ""
	if info, err := os.Stat(filePath); err == nil {
		updatedAt = info.ModTime().UTC().Format(time.RFC3339)
	}
	return record{
		skill:     Skill{fm, strings.TrimSpace(body), filepath.Dir(filePath)},
		directory: dir,
		summary: SkillSummary{
			Name: fm.Name, Description: fm.Description, Category: fm.Category,
			Capabilities: append([]string(nil), fm.Capabilities...), Context: string(fm.Context),
			Agent: fm.Agent, Model: fm.Model, Scope: dir.Scope, Path: filePath, Editable: dir.Writable,
			Enabled: !dir.disabled && !dir.disabledSkills[string(dir.Scope)+":"+fm.Name], UpdatedAt: updatedAt,
		},
	}, nil
}

func activeRecordKeys(recs []record) map[string]bool {
	byName := map[string]record{}
	for _, r := range recs {
		if !r.directory.disabled {
			byName[r.skill.Name] = r
		}
	}
	keys := make(map[string]bool, len(byName))
	for _, r := range byName {
		keys[recordKey(r)] = true
	}
	return keys
}

func recordKey(r record) string { return string(r.summary.Scope) + "\x00" + r.summary.Path }

func directoryForScope(dirs []Directory, scope Scope) (Directory, error) {
	for _, d := range dedupeDirectories(dirs) {
		if d.Scope == scope {
			return d, nil
		}
	}
	return Directory{}, fmt.Errorf("skill scope not configured: %s", scope)
}

func dedupeDirectories(dirs []Directory) []Directory {
	seen, out := map[string]bool{}, make([]Directory, 0, len(dirs))
	for _, d := range dirs {
		if p := normalizePath(d.Path); p != "" {
			if key := string(d.Scope) + "\x00" + p; !seen[key] {
				seen[key], d.Path = true, p
				out = append(out, d)
			}
		}
	}
	return out
}

func normalizePath(p string) string {
	if p = strings.TrimSpace(p); p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

func scopeRank(scope Scope) int {
	return map[Scope]int{ScopeWorkspace: 3, ScopeUser: 2, ScopeBuiltin: 1}[scope]
}
