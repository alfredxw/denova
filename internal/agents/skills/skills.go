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
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"denova/config"
	"denova/internal/localfs"
	"denova/internal/portablepath"
	"denova/internal/revisionfile"

	"gopkg.in/yaml.v3"
)

const (
	SkillFileName                   = "SKILL.md"
	ScopeBuiltin              Scope = "builtin"
	ScopeUser                 Scope = "user"
	ScopeWorkspace            Scope = "workspace"
	ScopeShared               Scope = "shared"
	CategoryGeneral                 = "general"
	CategoryWriting                 = "writing"
	CategoryGame                    = "game"
	CategoryImage                   = "image"
	CategoryResearch                = "research"
	CategoryConfiguration           = "configuration"
	CapabilityWritingWorkflow       = "writing-workflow"

	ContextModeFork            ContextMode = "fork"
	ContextModeForkWithContext ContextMode = "fork_with_context"

	librarySettingsFile        = ".denova-library.json"
	defaultSkillReferenceLines = 2000
)

type Scope string
type ContextMode string

type FrontMatter struct {
	Name         string      `yaml:"name"`
	Description  string      `yaml:"description"`
	Category     string      `yaml:"category"`
	Capabilities []string    `yaml:"capabilities"`
	Context      ContextMode `yaml:"context"`
	Agent        string      `yaml:"agent"`
	Model        string      `yaml:"model"`
}

func (f FrontMatter) HasCapability(capability string) bool {
	capability = strings.TrimSpace(capability)
	for _, c := range f.Capabilities {
		if strings.TrimSpace(c) == capability {
			return true
		}
	}
	return false
}

type CreateMetadata struct {
	Description, Category string
	Agents, Capabilities  []string
}

type Skill struct {
	FrontMatter
	Content, BaseDirectory string
}

type ReferenceRead struct {
	URI, Content         string
	Offset, Limit, Total int
}

type Directory struct {
	Scope          Scope  `json:"scope"`
	Path           string `json:"path"`
	Writable       bool   `json:"writable"`
	settingsRoot   string
	disabled       bool
	disabledSkills map[string]bool
}

type ScopeInfo struct {
	Scope    Scope  `json:"scope"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

type SkillSummary struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Category     string   `json:"category"`
	Capabilities []string `json:"capabilities,omitempty"`
	Context      string   `json:"context,omitempty"`
	Agent        string   `json:"agent,omitempty"`
	Model        string   `json:"model,omitempty"`
	Scope        Scope    `json:"scope"`
	Path         string   `json:"path"`
	Editable     bool     `json:"editable"`
	Active       bool     `json:"active"`
	Enabled      bool     `json:"enabled"`
	UpdatedAt    string   `json:"updated_at,omitempty"`
}

type SkillFile struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Entry     bool   `json:"entry"`
	Editable  bool   `json:"editable"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type Snapshot struct {
	Scopes        []ScopeInfo    `json:"scopes"`
	Skills        []SkillSummary `json:"skills"`
	SharedEnabled bool           `json:"shared_enabled"`
}

type Document struct {
	SkillSummary
	Content  string      `json:"content"`
	Revision string      `json:"revision"`
	Files    []SkillFile `json:"files,omitempty"`
}

type FileDocument struct {
	Skill    SkillSummary `json:"skill"`
	File     SkillFile    `json:"file"`
	Content  string       `json:"content"`
	Revision string       `json:"revision"`
}

type DeletedFile struct {
	Skill    SkillSummary `json:"skill"`
	Path     string       `json:"path"`
	Revision string       `json:"revision"`
}

type LibrarySettings struct {
	SharedEnabled bool            `json:"shared_enabled"`
	Disabled      map[string]bool `json:"disabled,omitempty"`
}

type Invocation struct {
	Name, Instructions, BaseDirectory string
}

type ExplicitResolver interface {
	ResolveExplicitSkills(context.Context, string) ([]Invocation, error)
}

func (inv Invocation) ModelContent() string {
	return runtimeNotice(strings.TrimSpace(inv.Name)) + "\n\n" + strings.TrimSpace(inv.Instructions)
}

func runtimeNotice(name string) string {
	return "[Denova runtime] The user explicitly selected /" + name + ", so the runtime loaded this Skill before the first model request. Do not call the `skill` tool only to load the same Skill again; follow the instructions below and continue."
}

var skillNamePattern = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}\p{M}\x{200C}\x{200D}_-]{0,63}$`)

func ValidateName(name string) error {
	name = strings.TrimSpace(name)
	if !skillNamePattern.MatchString(name) || len(name) > portablepath.MaxComponentBytes {
		return fmt.Errorf("skill name must contain 1-64 Unicode letters, numbers, combining marks, joiners, underscores or hyphens, start with a letter or number, and fit within %d UTF-8 bytes", portablepath.MaxComponentBytes)
	}
	return nil
}

func ResolveWritingSkillName(cfg *config.Config, selected string) string {
	if name := strings.TrimSpace(selected); name != "" {
		return name
	}
	if cfg != nil && strings.TrimSpace(cfg.WritingSkillDefault) != "" {
		return strings.TrimSpace(cfg.WritingSkillDefault)
	}
	return config.DefaultWritingSkillName
}

func DefaultContent(name, description string, agents ...string) string {
	return DefaultContentWithMetadata(name, CreateMetadata{Description: description, Agents: agents})
}

func DefaultContentWithMetadata(name string, meta CreateMetadata) string {
	desc := strings.TrimSpace(meta.Description)
	if desc == "" {
		desc = fmt.Sprintf("Use this skill when the user asks for %s-specific guidance.", name)
	}
	cat := strings.TrimSpace(meta.Category)
	if cat == "" {
		cat = CategoryGeneral
	}
	raw, _ := yaml.Marshal(struct {
		Name         string   `yaml:"name"`
		Description  string   `yaml:"description"`
		Category     string   `yaml:"category,omitempty"`
		Capabilities []string `yaml:"capabilities,omitempty"`
		Agent        string   `yaml:"agent,omitempty"`
	}{name, desc, cat, uniqueTrimmed(meta.Capabilities), strings.Join(uniqueTrimmed(meta.Agents), ",")})
	return fmt.Sprintf("---\n%s---\n\n# %s\n\nDescribe when to use this skill, what context to gather, and the concrete workflow the agent should follow.\n", string(raw), name)
}

func RenameDocument(content, name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	fm, body, err := parseFrontmatter(content)
	if err != nil {
		return "", err
	}
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(fm), &node); err != nil {
		return "", err
	}
	if len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return "", errors.New("Skill frontmatter must be a mapping")
	}
	mapping, found := node.Content[0], false
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == "name" {
			mapping.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
			found = true
			break
		}
	}
	if !found {
		return "", errors.New("Skill frontmatter name is required")
	}
	raw, err := yaml.Marshal(&node)
	if err != nil {
		return "", err
	}
	return "---\n" + string(raw) + "---\n" + body, nil
}

func parseFrontmatter(data string) (string, string, error) {
	data = strings.TrimSpace(data)
	if !strings.HasPrefix(data, "---") {
		return "", "", errors.New("file does not start with frontmatter delimiter")
	}
	end := strings.Index(data[3:], "\n---")
	if end == -1 {
		return "", "", errors.New("frontmatter closing delimiter not found")
	}
	return strings.TrimSpace(data[3 : 3+end]), strings.TrimPrefix(data[7+end:], "\n"), nil
}

func uniqueTrimmed(values []string) []string {
	seen, out := make(map[string]bool, len(values)), make([]string, 0, len(values))
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v], out = true, append(out, v)
		}
	}
	return out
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
	ranks := map[Scope]int{ScopeWorkspace: 3, ScopeUser: 2, ScopeBuiltin: 1}
	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].Active != summaries[j].Active {
			return summaries[i].Active
		}
		if summaries[i].Name != summaries[j].Name {
			return summaries[i].Name < summaries[j].Name
		}
		return ranks[summaries[i].Scope] > ranks[summaries[j].Scope]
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
	_, dir, err := skillDirectory(dirs, scope, name)
	if err != nil {
		return err
	}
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
	fm.Name, fm.Description, fm.Capabilities = strings.TrimSpace(fm.Name), strings.TrimSpace(fm.Description), uniqueTrimmed(fm.Capabilities)
	if fm.Category = strings.TrimSpace(fm.Category); fm.Category == "" {
		fm.Category = CategoryGeneral
	}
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
		skill: Skill{fm, strings.TrimSpace(body), filepath.Dir(filePath)}, directory: dir,
		summary: SkillSummary{
			Name: fm.Name, Description: fm.Description, Category: fm.Category, Capabilities: append([]string(nil), fm.Capabilities...),
			Context: string(fm.Context), Agent: fm.Agent, Model: fm.Model, Scope: dir.Scope, Path: filePath, Editable: dir.Writable,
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

func ResolveConfiguredInvocations(ctx context.Context, cfg *config.Config, agentKind, message string) ([]Invocation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg == nil || !config.ResolveAgentTools(cfg, agentKind).Allows(config.AgentToolSkills) {
		return nil, nil
	}
	mode, overrides, _ := config.ResolveActiveAgentSkillPolicy(cfg, agentKind)
	backend := NewAgentBackendWithPolicy(NewDirectories(cfg.SkillsDir, cfg.DataDir(), cfg.Workspace), agentKind, overrides, mode == config.AgentSkillPolicyExplicit)
	maxBytes := config.ResolveAgentContext(cfg, agentKind).MaxFragmentBytes
	resolved := backend.ResolveExplicitInvocations(ctx, message)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]Invocation, 0, len(resolved))
	for _, skill := range resolved {
		limit := maxBytes - len(runtimeNotice(skill.Name)) - 2
		instr := FormatForModel(skill, limit)
		if limit <= 0 || !strings.HasPrefix(instr, "# Skill: "+skill.Name) {
			return nil, fmt.Errorf("explicit Skill %q cannot fit the configured context fragment limit", skill.Name)
		}
		out = append(out, Invocation{skill.Name, instr, skill.BaseDirectory})
	}
	return out, nil
}

func (b *Backend) ResolveExplicitInvocations(ctx context.Context, message string) []Skill {
	if b == nil || strings.TrimSpace(message) == "" {
		return nil
	}
	available := map[string]Skill{}
	for _, r := range b.activeRecords(ctx) {
		available[r.skill.Name] = r.skill
	}
	if len(available) == 0 {
		return nil
	}
	isBoundary := func(c byte) bool {
		return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '/' || c == '\\')
	}
	seen := map[string]bool{}
	var resolved []Skill
	for i := 0; i < len(message); i++ {
		if message[i] != '/' || (i > 0 && !isBoundary(message[i-1])) {
			continue
		}
		start, end := i+1, i+1
		for end < len(message) {
			r, sz := utf8.DecodeRuneInString(message[end:])
			if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && r != '\u200c' && r != '\u200d' && r != '_' && r != '-' {
				break
			}
			end += sz
		}
		if end == start || (end < len(message) && !isBoundary(message[end])) {
			continue
		}
		if skill, ok := available[message[start:end]]; ok && !seen[skill.Name] {
			seen[skill.Name], resolved = true, append(resolved, skill)
		}
		i = end - 1
	}
	return resolved
}

func FormatForModel(skill Skill, maxBytes int) string {
	content := strings.TrimSpace(skill.Content)
	prefix := fmt.Sprintf("# Skill: %s\n\nDescription: %s\nContext mode: %s\nReference root: skill://%s/references/\n\n", skill.Name, skill.Description, skill.Context, skill.Name)
	full := prefix + content
	if maxBytes <= 0 || len(full) <= maxBytes {
		return full
	}
	const marker = "\n\n[Skill instructions truncated at configured context fragment limit]"
	bodyLimit := maxBytes - len(prefix) - len(marker)
	if bodyLimit <= 0 {
		return truncateUTF8(full, maxBytes)
	}
	return prefix + strings.TrimSpace(truncateUTF8(content, bodyLimit)) + marker
}

func truncateUTF8(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	for s = s[:limit]; len(s) > 0 && !utf8.ValidString(s); s = s[:len(s)-1] {
	}
	return s
}
