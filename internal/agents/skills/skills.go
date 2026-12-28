package skills

import (
	"cmp"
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
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"denova/config"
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
	CapabilityWritingWorkflow       = "writing-workflow"

	categoryGeneral            = "general"
	librarySettingsFile        = ".denova-library.json"
	defaultSkillReferenceLines = 2000
)

type (
	Scope       string
	FrontMatter struct {
		Name         string   `yaml:"name"`
		Description  string   `yaml:"description"`
		Category     string   `yaml:"category"`
		Capabilities []string `yaml:"capabilities"`
		Context      string   `yaml:"context"`
		Agent        string   `yaml:"agent"`
		Model        string   `yaml:"model"`
	}
	CreateMetadata struct {
		Description, Category string
		Agents, Capabilities  []string
	}
	Skill struct {
		FrontMatter
		Content, BaseDirectory string
	}
	ReferenceRead struct {
		URI, Content         string
		Offset, Limit, Total int
	}
	Directory struct {
		Scope          Scope  `json:"scope"`
		Path           string `json:"path"`
		Writable       bool   `json:"writable"`
		settingsRoot   string
		disabled       bool
		disabledSkills map[string]bool
	}
	ScopeInfo struct {
		Scope    Scope  `json:"scope"`
		Path     string `json:"path"`
		Writable bool   `json:"writable"`
	}
	SkillSummary struct {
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
	SkillFile struct {
		Path      string `json:"path"`
		Size      int64  `json:"size"`
		Entry     bool   `json:"entry"`
		Editable  bool   `json:"editable"`
		UpdatedAt string `json:"updated_at,omitempty"`
	}
	Snapshot struct {
		Scopes        []ScopeInfo    `json:"scopes"`
		Skills        []SkillSummary `json:"skills"`
		SharedEnabled bool           `json:"shared_enabled"`
	}
	Document struct {
		SkillSummary
		Content  string      `json:"content"`
		Revision string      `json:"revision"`
		Files    []SkillFile `json:"files,omitempty"`
	}
	FileDocument struct {
		Skill    SkillSummary `json:"skill"`
		File     SkillFile    `json:"file"`
		Content  string       `json:"content"`
		Revision string       `json:"revision"`
	}
	DeletedFile struct {
		Skill    SkillSummary `json:"skill"`
		Path     string       `json:"path"`
		Revision string       `json:"revision"`
	}
	librarySettings struct {
		SharedEnabled bool            `json:"shared_enabled"`
		Disabled      map[string]bool `json:"disabled,omitempty"`
	}
	Invocation struct {
		Name, Instructions, BaseDirectory string
	}
	ExplicitResolver interface {
		ResolveExplicitSkills(context.Context, string) ([]Invocation, error)
	}
	Backend struct {
		dirs         []Directory
		agentKind    string
		overrides    map[string]bool
		explicitOnly bool
	}
	record struct {
		skill     Skill
		summary   SkillSummary
		directory Directory
	}
)

var (
	skillNamePattern          = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}\p{M}\x{200C}\x{200D}_-]{0,63}$`)
	explicitSkillTokenPattern = regexp.MustCompile(`/([\p{L}\p{N}\p{M}\x{200C}\x{200D}_-]+)`)
)

func (f FrontMatter) HasCapability(capability string) bool {
	capability = strings.TrimSpace(capability)
	return slices.ContainsFunc(f.Capabilities, func(c string) bool { return strings.TrimSpace(c) == capability })
}

func (inv Invocation) ModelContent() string {
	return runtimeNotice(strings.TrimSpace(inv.Name)) + "\n\n" + strings.TrimSpace(inv.Instructions)
}

func runtimeNotice(name string) string {
	return "[Denova runtime] The user explicitly selected /" + name + ", so the runtime loaded this Skill before the first model request. Do not call the `skill` tool only to load the same Skill again; follow the instructions below and continue."
}

func ValidateName(name string) error {
	if name = strings.TrimSpace(name); !skillNamePattern.MatchString(name) || len(name) > portablepath.MaxComponentBytes {
		return fmt.Errorf("skill name must contain 1-64 Unicode letters, numbers, combining marks, joiners, underscores or hyphens, start with a letter or number, and fit within %d UTF-8 bytes", portablepath.MaxComponentBytes)
	}
	return nil
}

func ResolveWritingSkillName(cfg *config.Config, selected string) string {
	if name := strings.TrimSpace(selected); name != "" {
		return name
	}
	if cfg != nil {
		return cmp.Or(strings.TrimSpace(cfg.WritingSkillDefault), config.DefaultWritingSkillName)
	}
	return config.DefaultWritingSkillName
}

func DefaultContent(name, description string, agents ...string) string {
	return defaultContentWithMetadata(name, CreateMetadata{Description: description, Agents: agents})
}

func defaultContentWithMetadata(name string, meta CreateMetadata) string {
	raw, _ := yaml.Marshal(struct {
		Name         string   `yaml:"name"`
		Description  string   `yaml:"description"`
		Category     string   `yaml:"category,omitempty"`
		Capabilities []string `yaml:"capabilities,omitempty"`
		Agent        string   `yaml:"agent,omitempty"`
	}{
		name,
		cmp.Or(strings.TrimSpace(meta.Description), fmt.Sprintf("Use this skill when the user asks for %s-specific guidance.", name)),
		cmp.Or(strings.TrimSpace(meta.Category), categoryGeneral),
		uniqueTrimmed(meta.Capabilities),
		strings.Join(uniqueTrimmed(meta.Agents), ","),
	})
	return fmt.Sprintf("---\n%s---\n\n# %s\n\nDescribe when to use this skill, what context to gather, and the concrete workflow the agent should follow.\n", raw, name)
}

func RenameDocument(content, name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	fm, body, err := parseFrontmatter(content)
	var node yaml.Node
	if err = cmp.Or(err, yaml.Unmarshal([]byte(fm), &node)); err != nil {
		return "", err
	}
	if len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return "", errors.New("Skill frontmatter must be a mapping")
	}
	for m, i := node.Content[0], 0; i < len(m.Content); i += 2 {
		if m.Content[i].Value == "name" {
			m.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
			raw, err := yaml.Marshal(&node)
			return "---\n" + string(raw) + "---\n" + body, err
		}
	}
	return "", errors.New("Skill frontmatter name is required")
}

func parseFrontmatter(data string) (string, string, error) {
	if data = strings.TrimSpace(data); !strings.HasPrefix(data, "---") {
		return "", "", errors.New("file does not start with frontmatter delimiter")
	}
	fm, rest, ok := strings.Cut(data[3:], "\n---")
	if !ok {
		return "", "", errors.New("frontmatter closing delimiter not found")
	}
	return strings.TrimSpace(fm), strings.TrimPrefix(rest, "\n"), nil
}

func uniqueTrimmed(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func boolDesc(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return -1
	}
	return 1
}

func NewBackend(dirs []Directory) *Backend { return &Backend{dirs: dedupeDirectories(dirs)} }

func NewAgentBackend(dirs []Directory, agentKind string, overrides map[string]bool) *Backend {
	return NewAgentBackendWithPolicy(dirs, agentKind, overrides, false)
}

func NewAgentBackendWithPolicy(dirs []Directory, agentKind string, overrides map[string]bool, explicitOnly bool) *Backend {
	norm := make(map[string]bool, len(overrides))
	for k, v := range overrides {
		if k = strings.TrimSpace(k); k != "" {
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

func (b *Backend) findActive(ctx context.Context, name string) (record, bool) {
	recs := b.activeRecords(ctx)
	if i := slices.IndexFunc(recs, func(r record) bool { return r.skill.Name == name }); i >= 0 {
		return recs[i], true
	}
	return record{}, false
}

func (b *Backend) Get(ctx context.Context, name string) (Skill, error) {
	if r, ok := b.findActive(ctx, name); ok {
		return r.skill, nil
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
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil {
		return ReferenceRead{}, fmt.Errorf("parse skill reference URI: %w", err)
	}
	refPath := strings.TrimPrefix(u.Path, "/")
	cleaned := path.Clean(refPath)
	nameErr := ValidateName(u.Host)
	switch {
	case u.Scheme != "skill" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return ReferenceRead{}, errors.New("skill reference must use skill://<name>/references/<path>")
	case nameErr != nil:
		return ReferenceRead{}, fmt.Errorf("invalid skill reference name: %w", nameErr)
	case strings.Contains(u.Path, "\\"):
		return ReferenceRead{}, errors.New("invalid skill reference path")
	case !strings.HasPrefix(cleaned, "references/"):
		return ReferenceRead{}, fmt.Errorf("skill reference must identify a file under references/: %s", rawURI)
	case cleaned != refPath:
		return ReferenceRead{}, fmt.Errorf("skill reference path must be canonical: %s", rawURI)
	}
	canonical := (&url.URL{Scheme: "skill", Host: u.Host, Path: "/" + cleaned}).String()
	rec, ok := b.findActive(ctx, u.Host)
	if !ok {
		return ReferenceRead{}, fmt.Errorf("skill is not available to this Agent: %s", u.Host)
	}
	data, err := withSkillRoot(rec.directory, u.Host, func(root *os.Root) ([]byte, error) {
		b, _, err := readUTF8SkillFile(root, cleaned, canonical)
		return b, err
	})
	if err != nil {
		return ReferenceRead{}, err
	}
	offset, limit = max(offset, 1), cmp.Or(max(limit, 0), defaultSkillReferenceLines)
	if len(data) == 0 {
		return ReferenceRead{canonical, "", offset, limit, 0}, nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	content := ""
	if start := offset - 1; start < len(lines) {
		content = strings.Join(lines[start:min(len(lines), start+limit)], "")
	}
	return ReferenceRead{canonical, content, offset, limit, len(lines)}, nil
}

var migratedSkillWorkspaces sync.Map

func NewDirectories(builtinDir, novaDir, workspace string) []Directory {
	dirs, settingsRoot := make([]Directory, 0, 4), ""
	add := func(scope Scope, raw, sr string, writable bool) {
		if p := normalizePath(raw); p != "" {
			dirs = append(dirs, Directory{Scope: scope, Path: p, Writable: writable, settingsRoot: sr})
		}
	}
	if novaDir != "" {
		settingsRoot = filepath.Join(novaDir, "skills")
		if home, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, Directory{Scope: ScopeShared, Path: filepath.Join(home, ".agents", "skills"), settingsRoot: settingsRoot})
		}
	}
	add(ScopeBuiltin, builtinDir, settingsRoot, false)
	if novaDir != "" {
		add(ScopeUser, settingsRoot, settingsRoot, true)
	}
	if workspace != "" {
		normWS := normalizePath(workspace)
		if _, done := migratedSkillWorkspaces.Load(normWS); !done {
			if err := migrateWorkspaceSkills(workspace); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[skills] migrate legacy workspace Skills failed workspace=%s err=%v", workspace, err))
			} else if normWS != "" {
				migratedSkillWorkspaces.Store(normWS, struct{}{})
			}
		}
		p := normalizePath(filepath.Join(workspace, "skills"))
		add(ScopeWorkspace, p, p, true)
	}
	return dirs
}

func SnapshotFor(ctx context.Context, dirs []Directory) (Snapshot, error) {
	dirs = dedupeDirectories(dirs)
	recs := loadRecords(ctx, dirs, true)
	active, summaries := activeByName(recs), make([]SkillSummary, len(recs))
	for i, r := range recs {
		r.summary.Active = recordKey(active[r.skill.Name]) == recordKey(r)
		summaries[i] = r.summary
	}
	ranks := map[Scope]int{ScopeWorkspace: 3, ScopeUser: 2, ScopeBuiltin: 1}
	slices.SortFunc(summaries, func(a, b SkillSummary) int {
		return cmp.Or(boolDesc(a.Active, b.Active), cmp.Compare(a.Name, b.Name), cmp.Compare(ranks[b.Scope], ranks[a.Scope]))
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
	dir, err := directoryForScope(dirs, scope)
	if err != nil {
		return err
	}
	if _, err := withSkillRoot(dir, name, func(*os.Root) (struct{}, error) { return struct{}{}, nil }); err != nil {
		return err
	}
	return editLibrarySettings(ctx, dir.settingsRoot, func(s *librarySettings) {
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
	return editLibrarySettings(ctx, dir.Path, func(s *librarySettings) { s.SharedEnabled = enabled })
}

func readLibrarySettings(root string) (s librarySettings, err error) {
	if root == "" {
		return s, nil
	}
	data, err := os.ReadFile(filepath.Join(root, librarySettingsFile))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

func editLibrarySettings(ctx context.Context, root string, edit func(*librarySettings)) error {
	if root == "" {
		return errors.New("Skill library settings directory is not configured")
	}
	_, err := withLeasePaths(ctx, []string{filepath.Join(root, ".denova-locks", "library.lock")}, func() (struct{}, error) {
		s, err := readLibrarySettings(root)
		if err != nil {
			return struct{}{}, err
		}
		edit(&s)
		data, err := json.MarshalIndent(s, "", "  ")
		if err := errors.Join(err, os.MkdirAll(root, 0o755)); err != nil {
			return struct{}{}, err
		}
		dir, err := os.OpenRoot(root)
		if err != nil {
			return struct{}{}, err
		}
		defer dir.Close()
		return struct{}{}, atomicPublishSkillFile(dir, librarySettingsFile, data, 0o600, false)
	})
	return err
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

func activeByName(recs []record) map[string]record {
	byName := make(map[string]record, len(recs))
	for _, r := range recs {
		if !r.directory.disabled {
			byName[r.skill.Name] = r
		}
	}
	return byName
}

func recordKey(r record) string { return string(r.summary.Scope) + "\x00" + r.summary.Path }

func (b *Backend) activeRecords(ctx context.Context) []record {
	byName := activeByName(loadRecords(ctx, b.dirs, false))
	out := make([]record, 0, len(byName))
	for _, r := range byName {
		if r.summary.Enabled && skillAllowedForAgent(r, b.agentKind, b.overrides, b.explicitOnly) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b record) int { return cmp.Compare(a.skill.Name, b.skill.Name) })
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
	return field == "" || slices.ContainsFunc(strings.FieldsFunc(field, func(r rune) bool { return strings.ContainsRune(",; \n\t", r) }),
		func(part string) bool { return part == "*" || strings.EqualFold(part, "all") || part == agentKind })
}

func loadRecords(ctx context.Context, dirs []Directory, includeDisabled bool) []record {
	var recs []record
	for _, dir := range dedupeDirectories(dirs) {
		if dir = configureDirectory(ctx, dir); !includeDisabled && dir.disabled {
			continue
		}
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
			if rec, exists, err := loadParsedSkillFile(ctx, dir, p); err != nil {
				slog.ErrorContext(ctx, fmt.Sprintf("[skills] load skill failed scope=%s path=%s err=%v", dir.Scope, p, err))
			} else if exists {
				recs = append(recs, rec)
			}
		}
	}
	return recs
}

type cachedParsedSkill struct {
	size        int64
	modTimeNano int64
	skill       Skill
	updatedAt   string
}

var parsedSkillFileCache struct {
	mu      sync.RWMutex
	entries map[string]cachedParsedSkill
}

func loadParsedSkillFile(ctx context.Context, dir Directory, filePath string) (record, bool, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return record{}, false, nil
		}
		return record{}, false, err
	}
	if info.IsDir() {
		return record{}, false, nil
	}
	cacheKey := string(dir.Scope) + "\x00" + filePath
	size, modNano := info.Size(), info.ModTime().UnixNano()
	parsedSkillFileCache.mu.RLock()
	cached, ok := parsedSkillFileCache.entries[cacheKey]
	parsedSkillFileCache.mu.RUnlock()
	if ok && cached.size == size && cached.modTimeNano == modNano {
		sk := cached.skill
		sk.Capabilities = slices.Clone(sk.Capabilities)
		return record{
			skill: sk, directory: dir,
			summary: SkillSummary{
				Name: sk.Name, Description: sk.Description, Category: sk.Category, Capabilities: slices.Clone(sk.Capabilities),
				Context: sk.Context, Agent: sk.Agent, Model: sk.Model, Scope: dir.Scope, Path: filePath, Editable: dir.Writable,
				Enabled: !dir.disabled && !dir.disabledSkills[string(dir.Scope)+":"+sk.Name], UpdatedAt: cached.updatedAt,
			},
		}, true, nil
	}
	snap, err := revisionfile.Read(ctx, filePath)
	if err != nil || !snap.Exists {
		return record{}, false, err
	}
	rec, err := parseRecord(ctx, dir, filePath, string(snap.Content))
	if err != nil {
		return record{}, false, err
	}
	parsedSkillFileCache.mu.Lock()
	if parsedSkillFileCache.entries == nil {
		parsedSkillFileCache.entries = make(map[string]cachedParsedSkill, 64)
	} else if len(parsedSkillFileCache.entries) >= 512 {
		clear(parsedSkillFileCache.entries)
	}
	stored := rec.skill
	stored.Capabilities = slices.Clone(stored.Capabilities)
	parsedSkillFileCache.entries[cacheKey] = cachedParsedSkill{
		size: size, modTimeNano: modNano, skill: stored, updatedAt: rec.summary.UpdatedAt,
	}
	parsedSkillFileCache.mu.Unlock()
	return rec, true, nil
}

func parseRecord(ctx context.Context, dir Directory, filePath, data string) (record, error) {
	if err := ctx.Err(); err != nil {
		return record{}, err
	}
	fmRaw, body, err := parseFrontmatter(data)
	var fm FrontMatter
	if err = cmp.Or(err, yaml.Unmarshal([]byte(fmRaw), &fm)); err != nil {
		return record{}, err
	}
	fm.Name, fm.Description, fm.Capabilities = strings.TrimSpace(fm.Name), strings.TrimSpace(fm.Description), uniqueTrimmed(fm.Capabilities)
	fm.Category = cmp.Or(strings.TrimSpace(fm.Category), categoryGeneral)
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
			Name: fm.Name, Description: fm.Description, Category: fm.Category, Capabilities: slices.Clone(fm.Capabilities),
			Context: fm.Context, Agent: fm.Agent, Model: fm.Model, Scope: dir.Scope, Path: filePath, Editable: dir.Writable,
			Enabled: !dir.disabled && !dir.disabledSkills[string(dir.Scope)+":"+fm.Name], UpdatedAt: updatedAt,
		},
	}, nil
}

func directoryForScope(dirs []Directory, scope Scope) (Directory, error) {
	deduped := dedupeDirectories(dirs)
	if i := slices.IndexFunc(deduped, func(d Directory) bool { return d.Scope == scope }); i >= 0 {
		return deduped[i], nil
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
	if err := ctx.Err(); err != nil || cfg == nil || !config.ResolveAgentTools(cfg, agentKind).Allows(config.AgentToolSkills) {
		return nil, err
	}
	mode, overrides, _ := config.ResolveActiveAgentSkillPolicy(cfg, agentKind)
	backend := NewAgentBackendWithPolicy(NewDirectories(cfg.SkillsDir, cfg.DataDir(), cfg.Workspace), agentKind, overrides, mode == config.AgentSkillPolicyExplicit)
	maxBytes, resolved := config.ResolveAgentContext(cfg, agentKind).MaxFragmentBytes, backend.resolveExplicitInvocations(ctx, message)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]Invocation, 0, len(resolved))
	for _, sk := range resolved {
		limit := maxBytes - len(runtimeNotice(sk.Name)) - 2
		instr := FormatForModel(sk, limit)
		if limit <= 0 || !strings.HasPrefix(instr, "# Skill: "+sk.Name) {
			return nil, fmt.Errorf("explicit Skill %q cannot fit the configured context fragment limit", sk.Name)
		}
		out = append(out, Invocation{sk.Name, instr, sk.BaseDirectory})
	}
	return out, nil
}

func (b *Backend) resolveExplicitInvocations(ctx context.Context, message string) []Skill {
	if b == nil || strings.TrimSpace(message) == "" || !strings.Contains(message, "/") {
		return nil
	}
	matches := explicitSkillTokenPattern.FindAllStringSubmatchIndex(message, -1)
	if len(matches) == 0 {
		return nil
	}
	isBoundary := func(c byte) bool {
		return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '/' || c == '\\')
	}
	var candidateNames []string
	for _, m := range matches {
		if (m[0] > 0 && !isBoundary(message[m[0]-1])) || (m[1] < len(message) && !isBoundary(message[m[1]])) {
			continue
		}
		candidateNames = append(candidateNames, message[m[2]:m[3]])
	}
	if len(candidateNames) == 0 {
		return nil
	}
	available, seen := map[string]Skill{}, map[string]bool{}
	for _, r := range b.activeRecords(ctx) {
		available[r.skill.Name] = r.skill
	}
	var resolved []Skill
	for _, name := range candidateNames {
		if sk, ok := available[name]; ok && !seen[sk.Name] {
			seen[sk.Name], resolved = true, append(resolved, sk)
		}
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
	if bodyLimit := maxBytes - len(prefix) - len(marker); bodyLimit <= 0 {
		return truncateUTF8(full, maxBytes)
	}
	return prefix + strings.TrimSpace(truncateUTF8(content, maxBytes-len(prefix)-len(marker))) + marker
}

func truncateUTF8(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	for s = s[:limit]; len(s) > 0 && !utf8.ValidString(s); s = s[:len(s)-1] {
	}
	return s
}
